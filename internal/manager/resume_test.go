package manager

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine/loop"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
)

// writeResumePackFixture writes a pack whose roles bind graph tools (the
// shared fixture in manager_test.go binds none — its chat test drives norma
// built-ins only) and whose tuning keeps the runs fast: a 1s heartbeat floor
// and a 10ms debounce.
func writeResumePackFixture(t *testing.T, packsDir, name string) {
	t.Helper()
	writePackFixtureAt(t, packsDir, name, `tuning:
  heartbeatSeconds: 1
  debounceMs: 10
  workers: 2
roles:
  - key: planner
    kind: planner
    maxTurns: 8
    tools: [graph_overview, set_goals, add_intent, prove_goal, record_fact, node_detail]
  - key: worker
    kind: worker
    maxTurns: 6
    tools: [record_fact, insert_entities, report_finding, node_detail]
  - key: main
    kind: main
    maxTurns: 6
    tools: [graph_overview, set_goals, add_intent, node_detail]
`)
}

// writePackFixtureAt is writePackFixture with a full override of the roles
// section (the shared fixture appends `extra` after its own roles list, so
// it cannot replace tool bindings).
func writePackFixtureAt(t *testing.T, packsDir, name, body string) {
	t.Helper()
	dir := filepath.Join(packsDir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `apiVersion: artex-anything.dev/v1alpha1
name: ` + name + `
version: 0.0.1
description: resume test pack
domain:
  entities:
    - name: item
      label: Item
      description: one item
      dedupKey: [name]
` + body + `
`
	if err := os.WriteFile(filepath.Join(dir, "pack.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
}

// roleRouter dispatches model calls by the calling session's role tag: the
// chat main agent, the engine planner, and the engine workers each get their
// own script — deterministic without depending on call ORDER between
// concurrent goroutines.
type roleRouter struct {
	main    *scriptProvider
	planner llm.Provider
	worker  *scriptProvider
}

func (r roleRouter) pick(ctx context.Context) llm.Provider {
	switch loop.RoleFromContext(ctx) {
	case "main":
		return r.main
	case "planner":
		return r.planner
	default:
		return r.worker
	}
}

func (r roleRouter) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return r.pick(ctx).Stream(ctx, req)
}

func (r roleRouter) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return r.pick(ctx).Complete(ctx, req)
}

// fnTurnProvider produces its scripted turn AT CALL TIME from live graph
// state (goal/intent ids discovered from the store, never hardcoded).
type fnTurnProvider struct {
	fn func() scriptTurn
}

func (p *fnTurnProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return (&scriptProvider{turns: []scriptTurn{p.fn()}}).Stream(ctx, req)
}

func (p *fnTurnProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return (&scriptProvider{turns: []scriptTurn{p.fn()}}).Complete(ctx, req)
}

// resumePlannerScript drives both runs of the auto-resume tests (taskID is
// read at call time — the tests start the task after building the provider):
//   - run 1 (fresh task): records evidence, proves the origin goal → settles
//     goal_met with no intents in flight;
//   - run 2 (resumed): stands by while the worker lands the chat-created
//     intent, then proves the chat-created goal with the recorded evidence.
//
// Waiting on the open intent before proving keeps prove_goal from racing the
// worker's completion CAS, so the intent settles `done` (never swept).
func resumePlannerScript(st *storetest.Store, taskID *int64) *fnTurnProvider {
	return &fnTurnProvider{fn: func() scriptTurn {
		for _, in := range st.NodesByKind(*taskID, "intent") {
			if in.State == "open" || in.State == "running" {
				return scriptTurn{text: "An intent is in flight; standing by."}
			}
		}
		evidence := int64(0)
		for _, f := range st.NodesByKind(*taskID, "fact") {
			if s, _ := f.Payload["summary"].(string); s == "follow-up evidence" {
				evidence = f.ID
			}
		}
		if evidence == 0 {
			return scriptTurn{tool: "record_fact", input: `{"summary":"follow-up evidence","confidence":"observed","evidence":"worker output confirms completion"}`}
		}
		for _, g := range st.NodesByKind(*taskID, "goal") {
			if g.State != "met" {
				return scriptTurn{tool: "prove_goal", input: fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d,"reason":"the recorded evidence satisfies the criteria"}`, g.ID, evidence)}
			}
		}
		return scriptTurn{text: "Every goal is proven; the task is complete."}
	}}
}

// Auto-resume (ARTEX parity): a chat turn on a SETTLED task whose main agent
// writes goals/intents to the graph restarts the engine — a "task resumed"
// journal row, a live run that settles again, the new intent executed.
func TestAutoResumeAfterChatGraphWrites(t *testing.T) {
	ctx := context.Background()
	packsDir := t.TempDir()
	writeResumePackFixture(t, packsDir, "p")
	st := storetest.New()

	var taskID int64
	main := &scriptProvider{turns: []scriptTurn{
		{tool: "set_goals", input: `{"criteria":"the follow-up request is handled and verifiable"}`},
		{tool: "add_intent", input: `{"summary":"handle the follow-up request"}`},
		{text: "I set a new goal and queued the first intent; the engine resumes on its own."},
	}}
	worker := &scriptProvider{turns: []scriptTurn{
		{text: "Follow-up intent carried to completion; results recorded."},
	}}

	m, done := newTestManager(t, Options{
		PacksDir: packsDir,
		NewProvider: func() (llm.Provider, error) {
			return roleRouter{main: main, planner: resumePlannerScript(st, &taskID), worker: worker}, nil
		},
	}, map[string]store.GraphStore{"p": st})
	defer done()

	id, err := m.StartTask("p", "original outcome", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	taskID = id
	// Run 1 settles on its own (the planner proves the seeded origin goal).
	waitFor(t, 30*time.Second, func() bool { return m.RunOf(id) == nil })
	if got, _, err := m.TaskStatus(id); err != nil || got.Status != "done" {
		t.Fatalf("run 1 status = %q (err %v), want done", got.Status, err)
	}

	// The user asks for new work on the settled task; the main agent's
	// scripted turn writes set_goals + add_intent to the graph.
	if err := m.Chat(id, "please also handle the follow-up request"); err != nil {
		t.Fatal(err)
	}

	// The engine must come back up, then settle again. (The resumed run can
	// finish faster than this goroutine observes liveness — the fake
	// provider settles it in milliseconds — so "was live" is asserted
	// through the second pool-spawn row below.)
	waitFor(t, 60*time.Second, func() bool {
		if m.RunOf(id) != nil {
			return false
		}
		rows, err := st.TailActivity(ctx, id, 0, 0)
		if err != nil {
			return false
		}
		resumed := false
		for _, r := range rows {
			if r.Worker == "engine" && r.Kind == "result" && strings.HasPrefix(r.Summary, "task resumed:") {
				resumed = true
			}
		}
		return resumed
	})

	got, _, err := m.TaskStatus(id)
	if err != nil || got.Status != "done" {
		t.Errorf("resumed task status = %q (err %v), want done", got.Status, err)
	}

	// The resume journal row exists exactly once.
	rows, err := st.TailActivity(ctx, id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	resumes := 0
	spawns := 0
	for _, r := range rows {
		if r.Worker == "engine" && r.Kind == "result" && strings.HasPrefix(r.Summary, "task resumed:") {
			resumes++
		}
		if r.Kind == "result" && strings.Contains(r.Summary, "worker pool started") {
			spawns++
		}
	}
	if resumes != 1 {
		t.Errorf("task-resumed journal rows = %d, want 1", resumes)
	}
	// Two pool spawns total: the original run and the resumed one.
	if spawns != 2 {
		t.Errorf("worker-pool spawn rows = %d, want 2 (original + resumed run)", spawns)
	}

	// The chat-created intent was dispatched and executed to `done`.
	intents := st.NodesByKind(id, "intent")
	if len(intents) != 1 || intents[0].State != "done" {
		t.Errorf("intents after resume = %+v, want exactly 1, done", intents)
	}
	// And every goal — including the chat-created one — is met.
	for _, g := range st.NodesByKind(id, "goal") {
		if g.State != "met" {
			t.Errorf("goal %d state = %q after resumed settle, want met", g.ID, g.State)
		}
	}
}

// Negative: a chat turn WITHOUT graph writes never resumes the engine.
func TestChatWithoutGraphWritesDoesNotResume(t *testing.T) {
	packsDir := t.TempDir()
	writeResumePackFixture(t, packsDir, "p")
	st := storetest.New()

	var taskID int64
	main := &scriptProvider{turns: []scriptTurn{
		{text: "No new work: that request is already covered by the settled goals."},
	}}
	worker := &scriptProvider{turns: []scriptTurn{
		{text: "Follow-up intent carried to completion."},
	}}

	m, done := newTestManager(t, Options{
		PacksDir: packsDir,
		NewProvider: func() (llm.Provider, error) {
			return roleRouter{main: main, planner: resumePlannerScript(st, &taskID), worker: worker}, nil
		},
	}, map[string]store.GraphStore{"p": st})
	defer done()

	id, err := m.StartTask("p", "original outcome", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	taskID = id
	waitFor(t, 30*time.Second, func() bool { return m.RunOf(id) == nil })

	if err := m.Chat(id, "what did the run find?"); err != nil {
		t.Fatal(err)
	}
	// Wait for the assistant reply row (proof the turn settled and the
	// auto-resume check ran), then verify no engine restart ever happened.
	ctx := context.Background()
	waitFor(t, 20*time.Second, func() bool {
		rows, err := st.TailActivity(ctx, id, 0, 0)
		if err != nil {
			return false
		}
		for _, r := range rows {
			if r.Worker == "main" && r.Kind == "result" && strings.Contains(r.Summary, "already covered") {
				return true
			}
		}
		return false
	})
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if m.RunOf(id) != nil {
			t.Fatalf("a graph-write-free chat turn restarted the engine")
		}
		rows, _ := st.TailActivity(ctx, id, 0, 0)
		for _, r := range rows {
			if strings.HasPrefix(r.Summary, "task resumed:") {
				t.Fatalf("a graph-write-free chat turn journalled a resume row: %s", r.Summary)
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// resumeTask guards: live task → error; never-run (open) task → error;
// unknown task → ErrUnknownTask; capacity full → ErrAtCapacity. Also: a
// graph-writing chat turn on a LIVE task is steering — no resume attempt;
// and a refused planner-channel chat journals nothing.
func TestResumeTaskGuards(t *testing.T) {
	ctx := context.Background()
	st := storetest.New()
	prov := &blockingProvider{release: make(chan struct{})}
	m, done := newTestManager(t, Options{
		Concurrency: 1,
		NewProvider: func() (llm.Provider, error) { return prov, nil },
	}, map[string]store.GraphStore{"p": st})
	defer done()

	id1, err := m.StartTask("p", "goal one", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id1) != nil })

	// Live task → refused.
	if err := m.resumeTask(id1); !errors.Is(err, ErrTaskRunning) {
		t.Errorf("resumeTask on live task = %v, want ErrTaskRunning", err)
	}
	// A graph-writing "turn" on the live task is steering: no resume.
	turnStart, err := st.AppendActivity(ctx, id1, 0, "main", loop.EventToolUse, "add_intent", "add_intent({})", "")
	if err != nil {
		t.Fatal(err)
	}
	m.maybeAutoResume(id1, turnStart)
	if m.RunOf(id1) == nil {
		t.Fatalf("auto-resume check restarted the engine for a LIVE task")
	}

	// Never-run task (status open) → refused: that is StartTask's job. The
	// task is created directly in the store, so it needs the pack index a
	// real StartTask would have built.
	t2, err := st.CreateTask(ctx, "p", "never started", "")
	if err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.taskPack[t2.ID] = "p"
	m.mu.Unlock()
	if err := m.resumeTask(t2.ID); !errors.Is(err, ErrTaskRunning) {
		t.Errorf("resumeTask on open task = %v, want ErrTaskRunning", err)
	}

	// Unknown task → ErrUnknownTask.
	if err := m.resumeTask(4242); !errors.Is(err, ErrUnknownTask) {
		t.Errorf("resumeTask on unknown task = %v, want ErrUnknownTask", err)
	}

	// Settle task 1, fill the cap with task 2, then resume 1 → ErrAtCapacity.
	prov.Release()
	if _, err := m.CancelTask(id1); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id1) == nil })

	id2, err := m.StartTask("p", "goal two", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id2) != nil })
	if err := m.resumeTask(id1); !errors.Is(err, ErrAtCapacity) {
		t.Errorf("resumeTask at capacity = %v, want ErrAtCapacity", err)
	}

	// Planner-channel chat on the settled task 1 → ErrNotLive (no live
	// planner to wake; the user row must not be journalled).
	if err := m.PlannerChat(id1, "hello?"); !errors.Is(err, ErrNotLive) {
		t.Errorf("PlannerChat on settled task = %v, want ErrNotLive", err)
	}
	rows, err := st.TailActivity(ctx, id1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		// Task 1's own (settled) run legitimately journals planner round
		// rows; only a USER row would mean the refused chat was journalled.
		if r.Worker == "planner" && r.Kind == "user" {
			t.Errorf("refused planner-channel chat journalled a user row: %+v", r)
		}
	}

	// Cleanup: task 2's blocked session ends through the cancel path.
	if _, err := m.CancelTask(id2); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id2) == nil })
}

// Regression: the worker-pool size must come from the LIVE settings source
// (Options.Workers) on every launch — including resume — not from the
// manager's remembered last-override, which is stale after a server restart
// (observed live: a resume after restart shrank a 5-worker pool to the
// pack's tuning value). The pack fixture pins tuning.workers=2; the live
// setting says 5; the resumed pool row must say 5.
func TestResumeReadsLiveWorkersSetting(t *testing.T) {
	ctx := context.Background()
	packsDir := t.TempDir()
	writeResumePackFixture(t, packsDir, "p")
	st := storetest.New()

	var taskID int64
	main := &scriptProvider{turns: []scriptTurn{
		{tool: "set_goals", input: `{"criteria":"the follow-up request is handled and verifiable"}`},
		{tool: "add_intent", input: `{"summary":"handle the follow-up request"}`},
		{text: "New goal set; engine resumes."},
	}}
	worker := &scriptProvider{turns: []scriptTurn{
		{text: "Follow-up intent carried to completion; results recorded."},
	}}

	m, done := newTestManager(t, Options{
		PacksDir: packsDir,
		Workers:  func() int { return 5 },
		NewProvider: func() (llm.Provider, error) {
			return roleRouter{main: main, planner: resumePlannerScript(st, &taskID), worker: worker}, nil
		},
	}, map[string]store.GraphStore{"p": st})
	defer done()

	id, err := m.StartTask("p", "original outcome", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	taskID = id
	waitFor(t, 30*time.Second, func() bool { return m.RunOf(id) == nil })

	// First launch: pool row carries the live setting (5, not the pack's 2).
	firstPool := ""
	waitFor(t, 10*time.Second, func() bool {
		rows, err := st.TailActivity(ctx, id, 0, 50)
		if err != nil {
			return false
		}
		for _, r := range rows {
			if strings.Contains(r.Summary, "worker pool started") {
				firstPool = r.Summary
				return true
			}
		}
		return false
	})
	if !strings.Contains(firstPool, "5 workers") {
		t.Fatalf("first pool row = %q, want 5 workers (live setting beats pack tuning)", firstPool)
	}

	if err := m.Chat(id, "please also handle the follow-up request"); err != nil {
		t.Fatal(err)
	}
	// Resumed launch: same live setting, even though no StartTask call
	// refreshed any remembered override in between.
	secondPool := ""
	waitFor(t, 60*time.Second, func() bool {
		if m.RunOf(id) == nil {
			rows, err := st.TailActivity(ctx, id, 0, 100)
			if err == nil {
				for _, r := range rows {
					if strings.Contains(r.Summary, "task resumed") {
						if after, err2 := st.TailActivity(ctx, id, r.ID, 50); err2 == nil {
							for _, r2 := range after {
								if strings.Contains(r2.Summary, "worker pool started") {
									secondPool = r2.Summary
									return true
								}
							}
						}
					}
				}
			}
			return false
		}
		return false
	})
	if !strings.Contains(secondPool, "5 workers") {
		t.Fatalf("resumed pool row = %q, want 5 workers (live setting after restart-equivalent state)", secondPool)
	}
}
