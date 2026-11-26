// usage.go: token-usage accounting. WithUsageTracking wraps the run's
// llm.Provider so every model call — planner sessions, worker sessions,
// and the judge prover's direct calls — is journalled as one usage ledger
// row (an activity row of kind "usage") plus the matching usage Event
// carrying the row id. Attribution and the model name are documented on
// WithRole and WithUsageTracking.
package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine/store"
)

// roleKey is the context key carrying the session role for usage
// attribution (unexported: only the loop sets it).
type roleKey struct{}

// WithRole tags ctx with the session role (planner | worker-N | judge).
// The role is what usage rows are attributed to; each Prompt call carries
// its own context and the decorator reads the role off the context it was
// invoked with, so concurrent workers cannot cross-tag each other's rows.
func WithRole(ctx context.Context, role string) context.Context {
	if role == "" {
		return ctx
	}
	return context.WithValue(ctx, roleKey{}, role)
}

// RoleFromContext returns the role WithRole tagged ctx with ("" when
// untagged).
func RoleFromContext(ctx context.Context) string {
	if role, ok := ctx.Value(roleKey{}).(string); ok {
		return role
	}
	return ""
}

// defaultUsageRole is the attribution for a provider call whose context
// carries no role — the defensive fallback for callers outside the loop's
// sessions (there should be none; every entry point tags its context).
const defaultUsageRole = "engine"

// WithUsageTracking wraps p so each completion is journalled through emit
// with the model name and the call's token counts. The context emit
// receives is the call's context (carry the session role with WithRole).
// A call reporting an all-zero Usage (some test fakes) is not journalled.
//
// Model: llm.CompletionRequest carries no model and the Provider
// interface exposes none, so the model is an explicit argument (Config.
// Model; "unknown" when unset) — attribution only.
func WithUsageTracking(p llm.Provider, model string, emit func(ctx context.Context, d UsageDetail)) llm.Provider {
	if p == nil {
		return nil
	}
	return &usageProvider{inner: p, model: model, emit: emit}
}

type usageProvider struct {
	inner llm.Provider
	model string
	emit  func(ctx context.Context, d UsageDetail)
}

func (u *usageProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	msg, stop, usage, err := u.inner.Complete(ctx, req)
	if err == nil {
		u.report(ctx, usage)
	}
	return msg, stop, usage, err
}

// Stream wraps the inner iterator, accumulating the normalized usage
// events and reporting once when the stream ends. The yielded events pass
// through untouched.
//
// Provider event shapes (norma llm):
//   - Anthropic: message_start carries the whole input side (input + cache),
//     message_delta carries ONLY output (norma drops the re-echoed input to
//     keep its own accumulator from double-counting).
//   - OpenAI-format: usage arrives ONLY as one final message_delta carrying
//     BOTH input and output (there is no message_start).
//
// Every counter therefore folds with max() semantics on message_delta:
// output stays cumulative-max (Anthropic deltas never decrease), and input/
// cache take the only non-zero report they ever get. This is the fix for
// input_tokens==0 on OpenAI-format streaming: the old code read output only
// and silently discarded the delta's input side.
func (u *usageProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	inner := u.inner.Stream(ctx, req)
	return func(yield func(llm.StreamEvent, error) bool) {
		var (
			in, out, cache int64
			seen           bool
		)
		defer func() {
			if seen {
				u.report(ctx, llm.Usage{
					InputTokens:     int(in),
					OutputTokens:    int(out),
					CacheReadTokens: int(cache),
				})
			}
		}()
		for ev, err := range inner {
			switch ev.Type {
			case llm.SEMessageStart:
				if ev.Usage.InputTokens > 0 || ev.Usage.CacheReadTokens > 0 {
					in = int64(ev.Usage.InputTokens)
					cache = int64(ev.Usage.CacheReadTokens)
					seen = true
				}
			case llm.SEMessageDelta:
				// Cumulative-max on every side (see the shape note above).
				if tok := int64(ev.Usage.OutputTokens); tok > out {
					out = tok
					seen = true
				}
				if n := int64(ev.Usage.InputTokens); n > in {
					in = n
					seen = true
				}
				if n := int64(ev.Usage.CacheReadTokens); n > cache {
					cache = n
					seen = true
				}
			}
			if !yield(ev, err) {
				return
			}
		}
	}
}

// report forwards one call's usage to emit, skipping all-zero accounting.
func (u *usageProvider) report(ctx context.Context, usage llm.Usage) {
	if u.emit == nil {
		return
	}
	d := UsageDetail{
		Model:           u.model,
		InputTokens:     int64(usage.InputTokens),
		OutputTokens:    int64(usage.OutputTokens),
		CacheReadTokens: int64(usage.CacheReadTokens),
	}
	if d.InputTokens == 0 && d.OutputTokens == 0 && d.CacheReadTokens == 0 {
		return
	}
	u.emit(ctx, d)
}

// withSessionRole returns a provider that tags every call's context with
// role before delegating — used for the judge prover, whose provider calls
// do not flow through a role-tagged loop session.
func withSessionRole(p llm.Provider, role string) llm.Provider {
	return roleProvider{inner: p, role: role}
}

type roleProvider struct {
	inner llm.Provider
	role  string
}

func (r roleProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return r.inner.Complete(WithRole(ctx, r.role), req)
}

func (r roleProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return r.inner.Stream(WithRole(ctx, r.role), req)
}

// usageDetailJSON marshals the structured token counts in the exact shape
// the store's AppendUsage/UsageTotals contract defines — usage rows are
// activity rows of kind "usage" whose detail parses back into the totals.
func usageDetailJSON(d UsageDetail) (string, error) {
	b, err := json.Marshal(map[string]any{
		"model":             d.Model,
		"input_tokens":      d.InputTokens,
		"output_tokens":     d.OutputTokens,
		"cache_read_tokens": d.CacheReadTokens,
	})
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// UsageRecorder journals usage rows for one task — the reusable core behind
// the loop's own accounting (bug 2 helper, for the chat/manager parity path,
// CP3-C): wrap any llm.Provider with WithUsageTracking(p, model, rec.Record)
// and every completion lands as one usage ledger row plus the matching
// usage Event, exactly like the engine loop's rows. Zero-value safe: emit
// and logf may be nil.
type UsageRecorder struct {
	store  store.GraphStore
	taskID int64
	emit   func(Event)
	logf   func(format string, args ...any)
}

// NewUsageRecorder builds a recorder for one task. emit (may be nil)
// receives the usage Event with the persisted row id; logf (may be nil)
// receives write failures.
func NewUsageRecorder(st store.GraphStore, taskID int64, emit func(Event), logf func(format string, args ...any)) *UsageRecorder {
	return &UsageRecorder{store: st, taskID: taskID, emit: emit, logf: logf}
}

func (r *UsageRecorder) log(format string, args ...any) {
	if r.logf != nil {
		r.logf(format, args...)
	}
}

// Record journals one call's usage (the WithUsageTracking emit contract).
// The context's session role (WithRole) attributes the row; an untagged
// context records under the defensive "engine" default.
func (r *UsageRecorder) Record(ctx context.Context, d UsageDetail) {
	role := RoleFromContext(ctx)
	if role == "" {
		role = defaultUsageRole
	}
	detail, err := usageDetailJSON(d)
	if err != nil {
		r.log("usage row: marshalling counts: %v", err)
		return
	}
	summary := fmt.Sprintf("usage: model=%s in=%d out=%d cache_read=%d",
		d.Model, d.InputTokens, d.OutputTokens, d.CacheReadTokens)
	// Usage rows must land even when the calling session's context was
	// cancelled mid-flight (settle grace), hence WithoutCancel.
	id, err := r.store.AppendActivity(context.WithoutCancel(ctx), r.taskID, 0,
		role, EventUsage, "", summary, detail)
	if err != nil {
		r.log("usage row for %s: %v", role, err)
		return
	}
	if r.emit == nil {
		return
	}
	counted := d
	r.emit(Event{
		ID: id, TaskID: r.taskID, TS: time.Now(),
		Kind: EventUsage, Worker: role, Tool: d.Model,
		Summary: summary, Detail: detail, Usage: &counted,
	})
}

// recordUsage appends one usage ledger row and emits the usage Event with
// the row's id (the emit contract: Event.ID == the persisted activity id).
//
// The row is written through AppendActivity — not AppendUsage — because
// AppendUsage returns no row id, and Event.ID must be the persisted id the
// SSE stream replays. It writes the same kind ("usage"), the same
// detail-JSON contract, and the same empty tool/summary columns as
// AppendUsage, so UsageTotals aggregates the two paths identically.
func (s *state) recordUsage(ctx context.Context, d UsageDetail) {
	s.usage.Record(ctx, d)
}
