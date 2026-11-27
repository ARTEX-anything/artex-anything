// event.go: the engine's event surface (Stage A). Config.Events receives
// one Event per activity row the loop writes — Event.ID is the persisted
// activity id, so SSE/event-stream ids never diverge from the ledger —
// plus the shared types for guard "ask" approvals (AskPolicy, ApprovalSink
// and its store-backed adapter).
package loop

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine/guard"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/textutil"
)

// Event kinds (one per activity-ledger row kind, plus forward declarations
// for Stage-A-agent A1's emitters: intent, tool_use, tool_result, usage,
// hint, error, approval).
const (
	EventRound      = "round"
	EventIntent     = "intent"
	EventClaim      = "claim" // a worker claimed an intent off the frontier (claimAndRun)
	EventToolUse    = "tool_use"
	EventToolResult = "tool_result"
	EventUsage      = "usage"
	EventResult     = "result"
	EventSweep      = "sweep"
	EventDigest     = "digest" // cold-graph fold: facts archived into a digest node (loop/digest fold step)
	EventUser       = "user"   // a human chat-message turn on a paused intent (runDetachedIntent)
	EventHint       = "hint"
	EventWarning    = "warning"
	EventError      = "error"
	EventApproval   = "approval"
)

// UsageDetail carries the structured token counts behind a usage Event.
type UsageDetail struct {
	Model           string
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	// InputReported is false when the provider served the call without
	// reporting any input count (some proxies emit usage frames with
	// prompt_tokens=0). Honest cost accounting must distinguish
	// "0 input tokens" (free) from "input unknown" — a false InputReported
	// means the input side is UNKNOWN, and budget accounting counts the
	// call's output only.
	InputReported bool
}

// Event is one engine event. ID equals the appended activity row's id; TS
// is the emission time.
type Event struct {
	ID      int64
	TaskID  int64
	TS      time.Time
	Kind    string // Event* constant
	Worker  string
	NodeID  int64
	Tool    string
	Summary string
	Detail  string
	IsError bool
	Usage   *UsageDetail
}

// AskPolicy decides what a guard "ask" rule does in a headless engine.
type AskPolicy string

const (
	// AskDeny (default) — headless runs never block: ask rules deny.
	AskDeny AskPolicy = "deny"
	// AskQueue — ask rules insert a persisted approval and block the tool
	// call until a human decides or the rule's timeout expires (deny).
	// Requires Config.Approvals; without a sink, queue mode degrades to
	// allow (the caller decided to run headless but wired no ledger).
	AskQueue AskPolicy = "queue"
)

// DefaultAskTimeout is the approval window for ask rules that declare no
// per-rule timeout (docs/design/00-domainpack.md L3: default 300s → deny).
const DefaultAskTimeout = 300 * time.Second

// askPollInterval is how often a queued approval is re-polled.
const askPollInterval = 500 * time.Millisecond

// ApprovalSink persists guard "ask" decisions and reports their outcome.
// The engine loop depends on this narrow interface; serve-side callers use
// StoreApprovalSink (or any future queue implementation).
type ApprovalSink interface {
	// Create inserts a pending approval for the (task, tool, input) call,
	// to be decided within the given window. Returns the approval id.
	Create(ctx context.Context, taskID int64, tool, input string, timeout time.Duration) (int64, error)
	// Result reports one approval's outcome: decided=false while still
	// pending; approved carries the decision once decided.
	Result(ctx context.Context, taskID, id int64) (approved bool, decided bool, reason string, err error)
}

// StoreApprovalSink adapts a store.GraphStore to ApprovalSink: approvals
// are rows in the same store that holds the task (CreateApproval /
// ApprovalResult), so a decided approval survives restarts and is visible
// to the UI's approvals page without a second ledger.
type StoreApprovalSink struct {
	Store store.GraphStore
}

var _ ApprovalSink = StoreApprovalSink{}

// Create inserts a pending approval expiring at now+timeout.
func (s StoreApprovalSink) Create(ctx context.Context, taskID int64, tool, input string, timeout time.Duration) (int64, error) {
	if s.Store == nil {
		return 0, errNoStore
	}
	return s.Store.CreateApproval(ctx, taskID, tool, input, time.Now().Add(timeout))
}

// Result reads one approval's outcome through the store.
func (s StoreApprovalSink) Result(ctx context.Context, taskID, id int64) (bool, bool, string, error) {
	if s.Store == nil {
		return false, false, "", errNoStore
	}
	a, err := s.Store.ApprovalResult(ctx, taskID, id)
	if err != nil {
		return false, false, "", err
	}
	switch a.Status {
	case "approved":
		return true, true, a.Reason, nil
	case "denied":
		return false, true, a.Reason, nil
	}
	return false, false, "", nil // still pending
}

var errNoStore = errors.New("loop: StoreApprovalSink has a nil store")

// emit publishes one Event to Config.Events (nil sink = no-op). The helper
// is the single choke point for every emitter (round/result/sweep in CP1;
// tool_use/tool_result/usage here).
func (s *state) emit(ev Event) {
	if s.cfg.Events != nil {
		s.cfg.Events(ev)
	}
}

// toolEventSummaryMax bounds a tool_use/tool_result Event summary (the
// full input/result still lands on the row's detail, size-bounded there).
const toolEventSummaryMax = 200

// toolTracer journals one agentcore session's harness tool_use /
// tool_result events. Every event becomes an activity row (kind
// tool_use|tool_result — these rows feed the SSE backlog, so they are
// written whether or not a live event sink is configured), and when the
// sink is configured the matching Event is emitted with the row's id.
type toolTracer struct {
	s      *state
	ctx    context.Context // base context for row writes (WithoutCancel per row)
	worker string          // attributing session ("planner", "worker-N")
	nodeID int64           // intent node for worker sessions; 0 for the planner

	mu    sync.Mutex
	names map[string]string // tool_use id → tool name (to name results)
}

func (t *toolTracer) name(toolUseID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.names[toolUseID]
}

// event journals one harness event. Unknown kinds are ignored (the session
// stream also carries text/thinking/usage/result).
func (t *toolTracer) event(ev harness.Event) {
	switch ev.Kind {
	case harness.KindToolUse:
		t.toolUse(ev.ToolUse)
	case harness.KindToolResult:
		t.toolResult(ev.ToolResult)
	}
}

func (t *toolTracer) toolUse(tu *llm.ContentBlock) {
	if tu == nil {
		return
	}
	t.mu.Lock()
	if t.names == nil {
		t.names = map[string]string{}
	}
	t.names[tu.ID] = tu.Name
	t.mu.Unlock()

	input := string(tu.Input)
	summary := textutil.TruncRunes(tu.Name+"("+guard.SerializeInput(tu.Input)+")", toolEventSummaryMax)
	row := t.s.appendActivityRow(t.ctx, t.nodeID, t.worker, EventToolUse, tu.Name, summary, textutil.TruncRunes(input, maxActivityDetail))
	if row == 0 {
		return
	}
	t.s.emit(Event{
		ID: row, TaskID: t.s.cfg.TaskID, TS: time.Now(),
		Kind: EventToolUse, Worker: t.worker, NodeID: t.nodeID,
		Tool: tu.Name, Summary: summary, Detail: input,
	})
}

func (t *toolTracer) toolResult(tr *llm.ContentBlock) {
	if tr == nil {
		return
	}
	var b strings.Builder
	for _, c := range tr.Content {
		if c.Type == llm.BlockText {
			b.WriteString(c.Text)
		}
	}
	text := b.String()
	summary := textutil.TruncRunes(text, toolEventSummaryMax)
	row := t.s.appendActivityRow(t.ctx, t.nodeID, t.worker, EventToolResult, t.name(tr.ToolUseID), summary, textutil.TruncRunes(text, maxActivityDetail))
	if row == 0 {
		return
	}
	t.s.emit(Event{
		ID: row, TaskID: t.s.cfg.TaskID, TS: time.Now(),
		Kind: EventToolResult, Worker: t.worker, NodeID: t.nodeID,
		Tool: t.name(tr.ToolUseID), Summary: summary, Detail: text, IsError: tr.IsError,
	})
}

// appendActivityRow appends one activity row, logging (never failing the
// caller) on a store error; 0 means the row was not persisted and no Event
// may reference it.
func (s *state) appendActivityRow(ctx context.Context, nodeID int64, worker, kind, toolName, summary, detail string) int64 {
	id, err := s.store.AppendActivity(context.WithoutCancel(ctx), s.cfg.TaskID, nodeID, worker, kind, toolName, summary, detail)
	if err != nil {
		s.logf("%s: %s activity row: %v", worker, kind, err)
		return 0
	}
	return id
}

// warnTask journals a persistent task-level warning (bug 11 fix): an
// activity row of kind "warning" plus the matching Event, so warnings —
// skipped provers, phantom role-tool bindings — survive in the ledger and
// reach live event consumers, instead of living only in the log. Safe for
// concurrent use (the store serializes rows; the event sink is the
// caller's).
func (s *state) warnTask(summary string) {
	s.logf("warning: %s", summary)
	id, err := s.store.AppendActivity(context.Background(), s.cfg.TaskID, 0, "engine", EventWarning, "", summary, "")
	if err != nil {
		s.logf("warning activity row: %v", err)
		return
	}
	s.emit(Event{
		ID: id, TaskID: s.cfg.TaskID, TS: time.Now(),
		Kind: EventWarning, Worker: "engine", Summary: summary,
	})
}

// journalError journals an engine-level failure as an activity row of kind
// "error" plus the matching Event (bug 6 fix: a SetTaskStatus failure, or
// any engine-side failure, must be visible in the ledger, not only in the
// transient log). Best-effort: if even the error row cannot be written, the
// original failure is re-logged.
func (s *state) journalError(ctx context.Context, summary string) {
	s.logf("%s", summary)
	id, err := s.store.AppendActivity(context.WithoutCancel(ctx), s.cfg.TaskID, 0, "engine", EventError, "", summary, "")
	if err != nil {
		s.logf("error activity row: %v (original failure: %s)", err, summary)
		return
	}
	s.emit(Event{
		ID: id, TaskID: s.cfg.TaskID, TS: time.Now(),
		Kind: EventError, Worker: "engine", Summary: summary, IsError: true,
	})
}
