package loop

import (
	"context"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/guard"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// event_test.go: CP1 wiring regressions for Config.Events (IDs match the
// persisted activity rows) and Config.Hints (hint text reaches the planner
// wake message). Guard enforcement itself is Stage-A agent A1's; CP1 only
// proves ModeDefault sessions still run end-to-end (the suite above is the
// bar — every existing test runs with Guard nil and Events nil).

// eventCollector records Events delivered to Config.Events.
type eventCollector struct {
	mu  sync.Mutex
	evs []Event
}

func (c *eventCollector) add(ev Event) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.evs = append(c.evs, ev)
}

func (c *eventCollector) snapshot() []Event {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Event, len(c.evs))
	copy(out, c.evs)
	return out
}

// TestEventsIDsMatchActivityRows: the round and result Events the loop
// emits carry the activity-log ids of the very rows they were written with
// (SSE ids never diverge from the ledger), and no event lacks a ledger row.
func TestEventsIDsMatchActivityRows(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "explore the repo", "")
	if err != nil {
		t.Fatal(err)
	}
	prov := &scriptedProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{
			name:  "add_intent",
			input: `{"intents":[{"summary":"Survey the repository layout and record it as a fact"}]}`,
		}}},
		{text: "Intent dispatched."},
		{text: "Work complete: the repository layout is trivial; recorded a fact."},
	}}

	collected := &eventCollector{}
	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Events = collected.add

	if _, err := Run(ctx, cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// Ledger truth: kind → ids of persisted activity rows.
	want := map[string][]int64{}
	for _, a := range st.Activity() {
		want[a.Kind] = append(want[a.Kind], a.ID)
	}

	evs := collected.snapshot()
	if len(evs) == 0 {
		t.Fatal("no events emitted")
	}
	sawRound, sawResult := false, false
	for _, ev := range evs {
		if ev.TS.IsZero() {
			t.Errorf("event kind %s has zero TS", ev.Kind)
		}
		if ev.TaskID != task.ID {
			t.Errorf("event kind %s TaskID = %d, want %d", ev.Kind, ev.TaskID, task.ID)
		}
		ids, ok := want[ev.Kind]
		if !ok {
			t.Fatalf("event kind %s has no matching activity rows", ev.Kind)
		}
		matched := false
		for _, id := range ids {
			if id == ev.ID {
				matched = true
				break
			}
		}
		if !matched {
			t.Errorf("event kind %s id %d does not match any %s activity row (ids %v)",
				ev.Kind, ev.ID, ev.Kind, ids)
		}
		switch ev.Kind {
		case EventRound:
			sawRound = true
			if ev.Worker != "planner" {
				t.Errorf("round event worker = %q, want planner", ev.Worker)
			}
		case EventResult:
			sawResult = true
			// Engine-level result rows (the run-start "worker pool started"
			// journal) have no intent node; worker settle rows must anchor
			// to their intent.
			if ev.Worker == "engine" {
				if ev.NodeID != 0 {
					t.Errorf("engine result event node = %d, want 0", ev.NodeID)
				}
			} else if ev.Worker == "" || ev.NodeID == 0 {
				t.Errorf("result event worker/node = %q/%d, want the settling worker and intent id", ev.Worker, ev.NodeID)
			}
		}
	}
	if !sawRound {
		t.Error("no round event emitted for the seed planner round")
	}
	if !sawResult {
		t.Error("no result event emitted for the completed intent")
	}
}

// TestEventsIncludeSweep: a goal proven while a worker is parked mid-intent
// sweeps the intent running→stopped at settle, and the sweep Event carries
// the sweep activity row's id and the intent's node id.
func TestEventsIncludeSweep(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	gate := make(chan struct{})
	workerInFlight := make(chan struct{}, 1)
	prov := &gatedProvider{
		inner: &scriptedProvider{turns: []scriptTurn{
			{text: "NOOP"},
			{text: "intent work done."},
		}},
		gate:          gate,
		workerStarted: workerInFlight,
	}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "prove me", "")
	if err != nil {
		t.Fatal(err)
	}
	goalID, err := st.AddNode(ctx, task.ID, "goal",
		map[string]any{"criteria": "prove me"}, 0, "open", "origin")
	if err != nil {
		t.Fatal(err)
	}
	intentID, err := st.AddNode(ctx, task.ID, "intent",
		map[string]any{"summary": "long-running survey intent"}, 0, "open", "planner")
	if err != nil {
		t.Fatal(err)
	}

	collected := &eventCollector{}
	cfg := runConfig(st, prov, task.ID, 1) // 1s heartbeat
	cfg.Events = collected.add

	out := make(chan error, 1)
	go func() {
		_, rerr := Run(ctx, cfg)
		out <- rerr
	}()

	<-workerInFlight
	waitFor(t, 5*time.Second, func() bool {
		in, ok := st.Node(intentID)
		return ok && in.State == "running"
	})
	if err := st.SetNodeState(ctx, task.ID, goalID, "met"); err != nil {
		t.Fatal(err)
	}
	if err := <-out; err != nil {
		t.Fatalf("Run: %v", err)
	}

	// The sweep event exists, references the swept intent, and its id is
	// the persisted sweep activity row's id.
	var sweepRowID int64
	for _, a := range st.Activity() {
		if a.Kind == "sweep" {
			sweepRowID = a.ID
		}
	}
	if sweepRowID == 0 {
		t.Fatal("no sweep activity row written")
	}
	found := false
	for _, ev := range collected.snapshot() {
		if ev.Kind == EventSweep {
			found = true
			if ev.ID != sweepRowID {
				t.Errorf("sweep event id = %d, want activity row id %d", ev.ID, sweepRowID)
			}
			if ev.NodeID != intentID {
				t.Errorf("sweep event node = %d, want intent %d", ev.NodeID, intentID)
			}
		}
	}
	if !found {
		t.Error("no sweep event emitted")
	}
	close(gate) // release the parked worker (late settle is a no-op)
}

// capturingProvider records every user message so tests can assert what
// the planner was actually told.
type capturingProvider struct {
	inner *scriptedProvider

	mu    sync.Mutex
	users []string
}

func (p *capturingProvider) record(req llm.CompletionRequest) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, m := range req.Messages {
		var b strings.Builder
		for _, c := range m.Content {
			b.WriteString(c.Text)
		}
		p.users = append(p.users, b.String())
	}
}

func (p *capturingProvider) usersJoined() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.users, "\n---\n")
}

func (p *capturingProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	p.record(req)
	return p.inner.Stream(ctx, req)
}

func (p *capturingProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.record(req)
	return p.inner.Complete(ctx, req)
}

// TestHintWakesPlannerAndReachesMessage: a hint arriving on Config.Hints is
// a wake trigger, and its text lands in the planner's next wake message as
// "HUMAN HINT: <text>".
func TestHintWakesPlannerAndReachesMessage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "watch for hints", "")
	if err != nil {
		t.Fatal(err)
	}
	// Seed round sets a goal (so the loop keeps living past the seed wake),
	// then the hint wake answers NOOP; the run is ended by the ctx timeout.
	prov := &capturingProvider{inner: &scriptedProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{
			name:  "set_goals",
			input: `{"goals":[{"criteria":"the watcher goal is satisfied"}]}`,
		}}},
		{text: "Goal set."},
		{text: "NOOP"},
	}}}

	hints := make(chan engine.HintEvent, 1)
	cfg := runConfig(st, prov, task.ID, 3600) // heartbeat would never fire in-test
	cfg.Hints = hints

	out := make(chan error, 1)
	go func() {
		_, rerr := Run(ctx, cfg)
		out <- rerr
	}()

	// Wait for the seed round to be underway, then inject the hint.
	waitFor(t, 10*time.Second, func() bool {
		prov.mu.Lock()
		defer prov.mu.Unlock()
		return len(prov.users) > 0
	})
	select {
	case hints <- engine.HintEvent{Text: "focus on the docs folder"}:
	case <-time.After(5 * time.Second):
		t.Fatal("hint channel blocked")
	}

	waitFor(t, 10*time.Second, func() bool {
		// Hints are quoted unconditionally (injection defense): header +
		// block-quoted body, never an inline trigger line.
		joined := prov.usersJoined()
		return strings.Contains(joined, "HUMAN HINT:") &&
			strings.Contains(joined, "> focus on the docs folder")
	})
}

// TestModeDefaultSessionsWithGuardRunsEndToEnd: the CP1 guard plumbing
// smoke test — with a configured (allow-all) guard evaluator, sessions run
// under permission.ModeDefault and the intent round-trip still completes
// (deny/ask enforcement behavior tests are Stage-A agent A1's).
func TestModeDefaultSessionsWithGuardRunsEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "explore the repo", "")
	if err != nil {
		t.Fatal(err)
	}
	prov := &scriptedProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{
			name:  "add_intent",
			input: `{"intents":[{"summary":"Survey the repository layout and record it as a fact"}]}`,
		}}},
		{text: "Intent dispatched."},
		{text: "Work complete: the repository layout is trivial; recorded a fact."},
	}}

	ev, err := guard.New(pack.GuardSpec{Rules: []pack.GuardRule{
		{Action: guard.ActionDeny, Match: pack.GuardRuleMatch{Tool: "no_such_tool"}, Reason: "unreachable rule"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Guard = ev

	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalStopped {
		t.Errorf("reason = %q, want %q", res.Reason, engine.TerminalStopped)
	}
	if res.IntentsDone != 1 {
		t.Errorf("IntentsDone = %d, want 1", res.IntentsDone)
	}
}

// TestToolUseAndResultEventsMatchRows: the loop journals every harness
// tool_use / tool_result from a session — always as activity rows (they
// feed the SSE backlog), and when the event sink is configured as Events
// carrying the row ids in emission order.
func TestToolUseAndResultEventsMatchRows(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "call a tool", "")
	if err != nil {
		t.Fatal(err)
	}
	// Planner session: one Bash call (guard nil → allowed → actually runs),
	// then NOOP; the goalless check settles the run after the round.
	prov := &scriptedProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{name: "Bash", input: `{"command":"echo tool-event-check"}`}}},
		{text: "NOOP"},
	}}

	collected := &eventCollector{}
	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Events = collected.add

	if _, err := Run(ctx, cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// Ledger truth via TailActivity (the SSE replay path).
	rows, err := st.TailActivity(ctx, task.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var useRow, resultRow *store.ActivityRow
	for i := range rows {
		switch rows[i].Kind {
		case EventToolUse:
			if useRow == nil {
				useRow = &rows[i]
			}
		case EventToolResult:
			if resultRow == nil {
				resultRow = &rows[i]
			}
		}
	}
	if useRow == nil || resultRow == nil {
		t.Fatalf("tool_use/tool_result activity rows missing (rows: %+v)", rows)
	}
	if useRow.Tool != "Bash" || useRow.Worker != "planner" {
		t.Errorf("tool_use row = tool %q worker %q, want Bash/planner", useRow.Tool, useRow.Worker)
	}
	if !strings.Contains(useRow.Summary, "Bash") || !strings.Contains(useRow.Summary, "tool-event-check") {
		t.Errorf("tool_use summary = %q, want tool name + input", useRow.Summary)
	}
	if useRow.Detail != `{"command":"echo tool-event-check"}` {
		t.Errorf("tool_use detail = %q, want the full input", useRow.Detail)
	}
	if resultRow.ID <= useRow.ID {
		t.Errorf("tool_result row id %d must follow tool_use row id %d", resultRow.ID, useRow.ID)
	}
	if resultRow.IsError {
		t.Errorf("successful echo tool_result row marked IsError: %q", resultRow.Summary)
	}
	if !strings.Contains(resultRow.Summary, "tool-event-check") {
		t.Errorf("tool_result summary = %q, want the command output", resultRow.Summary)
	}

	// Events: both arrived, ids match the rows, tool_use before tool_result.
	order := map[string]int{}
	for i, ev := range collected.snapshot() {
		switch ev.Kind {
		case EventToolUse:
			if _, seen := order[EventToolUse]; !seen {
				order[EventToolUse] = i
				if ev.ID != useRow.ID {
					t.Errorf("tool_use event id = %d, want row id %d", ev.ID, useRow.ID)
				}
			}
		case EventToolResult:
			if _, seen := order[EventToolResult]; !seen {
				order[EventToolResult] = i
				if ev.ID != resultRow.ID {
					t.Errorf("tool_result event id = %d, want row id %d", ev.ID, resultRow.ID)
				}
			}
		}
	}
	if _, ok := order[EventToolUse]; !ok {
		t.Error("no tool_use event emitted")
	}
	if _, ok := order[EventToolResult]; !ok {
		t.Error("no tool_result event emitted")
	}
	if order[EventToolUse] >= order[EventToolResult] {
		t.Errorf("tool_use event (index %d) must precede tool_result event (index %d)",
			order[EventToolUse], order[EventToolResult])
	}
}
