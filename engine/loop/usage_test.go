package loop

import (
	"context"
	"encoding/json"
	"iter"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// usage_test.go: the WithUsageTracking decorator regressions — usage rows +
// events with correct totals, and (the critical race) no cross-tagged rows
// under concurrent workers (run with -count=3).

// usageForRole ties the usage a model call reports to the session role in
// the call's context: each role gets a distinct token signature, so a row
// whose (worker, tokens) pair does not match its attribution is a
// cross-tagged row.
func usageForRole(role string) (in, out int) {
	if strings.HasPrefix(role, "worker-") {
		n, _ := strconv.Atoi(strings.TrimPrefix(role, "worker-"))
		return 2000 + 100*n, 20
	}
	if role == "planner" {
		return 100, 10
	}
	return 300, 30 // judge fallback
}

// workerBarrier holds each worker's first model call until BOTH workers
// have claimed an intent and reached the provider, so the concurrency test
// cannot pass with one worker doing all the work.
type workerBarrier struct {
	mu      sync.Mutex
	seen    map[string]bool
	release chan struct{}
	once    sync.Once
}

func newWorkerBarrier() *workerBarrier {
	return &workerBarrier{seen: map[string]bool{}, release: make(chan struct{})}
}

func (b *workerBarrier) wait(ctx context.Context, role string) {
	b.mu.Lock()
	b.seen[role] = true
	both := b.seen["worker-0"] && b.seen["worker-1"]
	b.mu.Unlock()
	if both {
		b.once.Do(func() { close(b.release) })
	}
	select {
	case <-b.release:
	case <-ctx.Done():
	}
}

// roleUsageProvider serves the scripted turns, stamping each stream with
// the calling role's usage signature (message_start carries input/cache,
// message_delta the output — the normalized shapes the decorator reads).
// When barrier is non-nil, worker-role calls first wait for both workers.
type roleUsageProvider struct {
	inner   *scriptedProvider
	barrier *workerBarrier
}

func (p *roleUsageProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	role := RoleFromContext(ctx)
	if p.barrier != nil && strings.HasPrefix(role, "worker-") {
		p.barrier.wait(ctx, role)
	}
	in, out := usageForRole(role)
	inner := p.inner.Stream(ctx, req)
	return func(yield func(llm.StreamEvent, error) bool) {
		for ev, err := range inner {
			switch ev.Type {
			case llm.SEMessageStart:
				ev.Usage = llm.Usage{InputTokens: in, CacheReadTokens: 3}
			case llm.SEMessageDelta:
				ev.Usage = llm.Usage{OutputTokens: out}
			}
			if !yield(ev, err) {
				return
			}
		}
	}
}

func (p *roleUsageProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	in, out := usageForRole(RoleFromContext(ctx))
	msg, stop, _, err := p.inner.Complete(ctx, req)
	return msg, stop, llm.Usage{InputTokens: in, OutputTokens: out, CacheReadTokens: 3}, err
}

// usageRow is one usage ledger row with its parsed detail counts.
type usageRow struct {
	row   store.ActivityRow
	model string
	in    int64
	out   int64
	cache int64
}

// usageRowsOf parses every usage row of a task's activity log.
func usageRowsOf(t *testing.T, ctx context.Context, st *storetest.Store, taskID int64) []usageRow {
	t.Helper()
	rows, err := st.TailActivity(ctx, taskID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []usageRow
	for _, r := range rows {
		if r.Kind != EventUsage {
			continue
		}
		var d struct {
			Model string `json:"model"`
			In    int64  `json:"input_tokens"`
			Out   int64  `json:"output_tokens"`
			Cache int64  `json:"cache_read_tokens"`
		}
		if err := json.Unmarshal([]byte(r.Detail), &d); err != nil {
			t.Fatalf("usage row %d detail: %v", r.ID, err)
		}
		out = append(out, usageRow{row: r, model: d.Model, in: d.In, out: d.Out, cache: d.Cache})
	}
	return out
}

// TestUsageRowsAndEventsTotals: every model call journalls one usage row
// (attributed to the calling session's role, model from Config.Model) and,
// with a sink configured, one usage Event whose id is the row's id and
// whose counts are the row's counts; the store's UsageTotals aggregates the
// rows exactly.
func TestUsageRowsAndEventsTotals(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "spend tokens", "")
	if err != nil {
		t.Fatal(err)
	}
	prov := &roleUsageProvider{inner: &scriptedProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{name: "add_intent",
			input: `{"intents":[{"summary":"Survey the repository layout and record it as a fact"}]}`}}},
		{text: "Intent dispatched."},
		{text: "Work complete."},
	}}}

	collected := &eventCollector{}
	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Model = "usage-test-model"
	cfg.Events = collected.add

	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalStopped {
		t.Errorf("reason = %q, want %q", res.Reason, engine.TerminalStopped)
	}

	usage := usageRowsOf(t, ctx, st, task.ID)
	if len(usage) == 0 {
		t.Fatal("no usage activity rows")
	}
	var sumIn, sumOut, sumCache int64
	byID := map[int64]usageRow{}
	for _, u := range usage {
		byID[u.row.ID] = u
		if u.model != "usage-test-model" {
			t.Errorf("usage row %d model = %q, want usage-test-model", u.row.ID, u.model)
		}
		if u.row.Worker == "" {
			t.Errorf("usage row %d has empty role attribution", u.row.ID)
		}
		switch {
		case u.row.Worker == "planner":
			if u.in != 100 || u.out != 10 || u.cache != 3 {
				t.Errorf("planner usage row %d = in=%d out=%d cache=%d, want 100/10/3", u.row.ID, u.in, u.out, u.cache)
			}
		case strings.HasPrefix(u.row.Worker, "worker-"):
			if u.in != 2000 || u.out != 20 || u.cache != 3 {
				t.Errorf("worker usage row %d = in=%d out=%d cache=%d, want 2000/20/3", u.row.ID, u.in, u.out, u.cache)
			}
		case u.row.Worker == defaultUsageRole:
			// engine-driven call outside a tagged session (the compaction
			// summarizer runs on its own context): attribution only.
		default:
			t.Errorf("usage row %d attributed to %q; want planner, worker-N or engine", u.row.ID, u.row.Worker)
		}
		sumIn, sumOut, sumCache = sumIn+u.in, sumOut+u.out, sumCache+u.cache
	}

	// Events: one per row, id == row id, counts == row counts.
	events := 0
	for _, ev := range collected.snapshot() {
		if ev.Kind != EventUsage {
			continue
		}
		u, ok := byID[ev.ID]
		if !ok {
			t.Errorf("usage event id %d has no matching activity row", ev.ID)
			continue
		}
		events++
		if ev.Usage == nil || ev.Usage.InputTokens != u.in || ev.Usage.OutputTokens != u.out || ev.Usage.CacheReadTokens != u.cache {
			t.Errorf("usage event %d counts %+v do not match row (in=%d out=%d cache=%d)",
				ev.ID, ev.Usage, u.in, u.out, u.cache)
		}
		if ev.Worker != u.row.Worker {
			t.Errorf("usage event %d worker = %q, want %q", ev.ID, ev.Worker, u.row.Worker)
		}
	}
	if events != len(usage) {
		t.Errorf("usage events = %d, want %d (one per row)", events, len(usage))
	}

	totals, err := st.UsageTotals(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if totals.InputTokens != sumIn || totals.OutputTokens != sumOut || totals.CacheReadTokens != sumCache {
		t.Errorf("UsageTotals = in=%d out=%d cache=%d, want in=%d out=%d cache=%d",
			totals.InputTokens, totals.OutputTokens, totals.CacheReadTokens, sumIn, sumOut, sumCache)
	}
}

// TestConcurrentWorkerUsageNotCrossTagged: two workers running intents
// concurrently each attribute their usage rows to their own role — a row's
// (worker, tokens) pair must match that role's signature. Run with
// -count=3 (the race is the point).
func TestConcurrentWorkerUsageNotCrossTagged(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "two workers spend tokens", "")
	if err != nil {
		t.Fatal(err)
	}
	seedIntent(t, ctx, st, task.ID, "worker zero works")
	seedIntent(t, ctx, st, task.ID, "worker one works")

	barrier := newWorkerBarrier()
	prov := &roleUsageProvider{
		inner:   &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}, {text: "NOOP"}}},
		barrier: barrier,
	}

	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Model = "race-test-model"
	cfg.Tuning = pack.TuningSpec{Workers: 2, HeartbeatSeconds: 3600}

	if _, err := Run(ctx, cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}

	usage := usageRowsOf(t, ctx, st, task.ID)
	if len(usage) == 0 {
		t.Fatal("no usage rows")
	}
	sawWorker := map[string]bool{}
	for _, u := range usage {
		wantIn, wantOut := usageForRole(u.row.Worker)
		switch {
		case u.row.Worker == "planner":
		case strings.HasPrefix(u.row.Worker, "worker-"):
			sawWorker[u.row.Worker] = true
		case u.row.Worker == defaultUsageRole:
			// see the totals test: engine-driven, no role signature.
			continue
		default:
			t.Errorf("usage row %d attributed to %q; want planner, worker-N or engine", u.row.ID, u.row.Worker)
		}
		if u.in != int64(wantIn) || u.out != int64(wantOut) || u.cache != 3 {
			t.Errorf("usage row %d (worker %q) = in=%d out=%d cache=%d; want in=%d out=%d cache=3 — cross-tagged",
				u.row.ID, u.row.Worker, u.in, u.out, u.cache, wantIn, wantOut)
		}
	}
	if !sawWorker["worker-0"] || !sawWorker["worker-1"] {
		t.Fatalf("both workers must record usage; saw %v (rows: %d)", sawWorker, len(usage))
	}
}
