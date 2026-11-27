package loop

import (
	"context"
	"fmt"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// fnTurnProvider plays one scripted turn per model call, with the turn
// produced by fn AT CALL TIME — the dynamic-turn analogue of scriptedProvider
// for scripts that depend on live graph state (goal/intent ids discovered
// from the store rather than hardcoded).
type fnTurnProvider struct {
	fn func() scriptTurn
}

// play wraps the dynamic turn in a one-turn scriptedProvider so the stream
// encoding matches the rest of the suite.
func (p *fnTurnProvider) play(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return (&scriptedProvider{turns: []scriptTurn{p.fn()}}).Complete(ctx, req)
}

func (p *fnTurnProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return (&scriptedProvider{turns: []scriptTurn{p.fn()}}).Stream(ctx, req)
}

func (p *fnTurnProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return p.play(ctx, req)
}

// roleRouted routes model calls by the calling session's role tag (WithRole):
// the planner script feeds planner sessions, everything else (worker-0,
// worker-1, …) feeds the worker script. Deterministic without depending on
// call ORDER between the concurrent planner and worker goroutines.
type roleRouted struct {
	planner llm.Provider
	worker  llm.Provider
}

func (r *roleRouted) pick(ctx context.Context) llm.Provider {
	if RoleFromContext(ctx) == "planner" {
		return r.planner
	}
	return r.worker
}

func (r *roleRouted) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return r.pick(ctx).Stream(ctx, req)
}

func (r *roleRouted) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return r.pick(ctx).Complete(ctx, req)
}

// Resume parity (ARTEX add_intent → resumeTask): Run must support re-running
// a SETTLED task whose graph gained new open work — a second worker-pool
// spawn row, the planner dispatches the new intent, a worker executes it,
// and the task settles again. The origin-goal seed must not double-seed a
// graph that already carries goals (the seed is conditional on absence, so
// no new Config flag is needed).
func TestRunResumesSettledTask(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	trace := func(tag string) func(string, ...any) {
		return func(f string, a ...any) { fmt.Printf("["+tag+"] "+f+"\n", a...) }
	}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "", "") // goalless: run 1 settles on the goalless branch
	if err != nil {
		t.Fatal(err)
	}

	// Run 1: settles goalless with one forced planner round, task done.
	res1, err := Run(ctx, Config{
		Pack: testPack(), Store: st, TaskID: task.ID,
		Provider: &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}},
		WorkDir:  ".",
		Tuning:   pack.TuningSpec{Workers: 1, HeartbeatSeconds: 3600},
		// Task goal empty → the seed is a no-op here too.
		SeedOriginGoal: true,
		Logf:           trace("run1"),
	})
	if err != nil {
		t.Fatalf("run 1: %v", err)
	}
	if res1.Reason != engine.TerminalStopped {
		t.Errorf("run 1 reason = %q, want %q (goalless stop)", res1.Reason, engine.TerminalStopped)
	}
	if ts, err := st.GetTask(ctx, task.ID); err != nil || ts.Status != "done" {
		t.Errorf("run 1 task status = %q (err %v), want done", ts.Status, err)
	}

	// The main agent brings new work to the graph on the SETTLED task
	// (the chat.go resume contract): a new open goal + a first intent.
	if _, err := st.AddNode(ctx, task.ID, "goal",
		map[string]any{"criteria": "the follow-up outcome is verifiably met"}, 0, "open", "main"); err != nil {
		t.Fatal(err)
	}
	intentID, err := st.AddNode(ctx, task.ID, "intent",
		map[string]any{"summary": "carry out the follow-up request"}, 5, "open", "main")
	if err != nil {
		t.Fatal(err)
	}

	// Run 2's planner proves the new goal once the worker has landed the
	// intent. The wait makes the prove step deterministic: prove_goal can
	// never race the worker's completion CAS, so the intent must settle
	// `done` (not swept `stopped`).
	prove := &fnTurnProvider{fn: func() scriptTurn {
		deadline := time.Now().Add(20 * time.Second)
		for time.Now().Before(deadline) {
			settled := false
			for _, in := range st.NodesByKind(task.ID, "intent") {
				if in.State == "done" {
					settled = true
				}
			}
			if settled {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		for _, g := range st.NodesByKind(task.ID, "goal") {
			if g.State == "met" {
				continue
			}
			var ev int64
			for _, f := range st.NodesByKind(task.ID, "fact") {
				if f.ID > ev {
					ev = f.ID
				}
			}
			if ev == 0 {
				return scriptTurn{tools: []fakeToolUse{{name: "record_fact",
					input: `{"summary":"follow-up evidence","confidence":"observed","evidence":"worker output confirms completion"}`}}}
			}
			return scriptTurn{tools: []fakeToolUse{{name: "prove_goal",
				input: fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d,"reason":"recorded fact satisfies the criteria"}`, g.ID, ev)}}}
		}
		return scriptTurn{text: "every goal is proven; task complete"}
	}}
	worker := &scriptedProvider{turns: []scriptTurn{
		{text: "Follow-up intent carried to completion; results recorded."},
	}}

	// The planner role needs record_fact to create evidence for prove_goal.
	p2 := testPack()
	p2.Roles[0].Tools = append(p2.Roles[0].Tools, "record_fact")

	res2, err := Run(ctx, Config{
		Pack: p2, Store: st, TaskID: task.ID,
		Provider: &roleRouted{planner: prove, worker: worker},
		WorkDir:  ".",
		Tuning:   pack.TuningSpec{Workers: 1, HeartbeatSeconds: 3600},
		// Same config the manager resumes with: seeding stays on — the
		// graph already carries goals, so the seed must skip (no
		// double-seed), which is what makes a plain re-Run correct.
		SeedOriginGoal: true,
		MaxRounds:      10,
		SettleGrace:    2 * time.Second,
		Logf:           trace("run2"),
	})
	if err != nil {
		t.Fatalf("run 2 (resume): %v", err)
	}

	// The resumed run settled again.
	if res2.Reason != engine.TerminalGoalMet {
		t.Errorf("run 2 reason = %q, want %q (new goal proven)", res2.Reason, engine.TerminalGoalMet)
	}
	if ts, err := st.GetTask(ctx, task.ID); err != nil || ts.Status != "done" {
		t.Errorf("run 2 task status = %q (err %v), want done", ts.Status, err)
	}

	// The new intent was dispatched and executed (worker CAS → done).
	intents := st.NodesByKind(task.ID, "intent")
	if len(intents) != 1 || intents[0].ID != intentID || intents[0].State != "done" {
		t.Errorf("intents after resume = %+v, want intent %d done", intents, intentID)
	}
	if res2.IntentsDone != 1 {
		t.Errorf("run 2 IntentsDone = %d, want 1", res2.IntentsDone)
	}

	// No double-seed: exactly ONE goal node exists (the main agent's).
	if goals := st.NodesByKind(task.ID, "goal"); len(goals) != 1 || goals[0].State != "met" {
		t.Errorf("goals after resume = %+v, want exactly 1, met (seed must skip a graph that has goals)", goals)
	}

	// Two pool spawns total across the task's lifetime: one per Run.
	spawns := 0
	for _, a := range st.Activity() {
		if a.Kind == "result" && strings.Contains(a.Summary, "worker pool started") {
			spawns++
		}
	}
	if spawns != 2 {
		t.Errorf("worker-pool spawn rows = %d, want 2 (one per run)", spawns)
	}
}
