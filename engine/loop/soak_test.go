package loop

import (
	"context"
	"fmt"
	"iter"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// The breadth soak: the O(1)-planner claim made structural. A deterministic
// 100-intent campaign (4 workers, scripted no-op provider) must settle
// correctly while the planner's per-wake prompt stays BOUNDED — the wake
// message carries capped windows (done events of the current batch, the
// overview's capped recent lists, honest totals), never per-intent history,
// so planner prompt size must not grow with intent count.

// soakPlannerProvider is the planner-side script + measurement probe. It
// produces the round's turn from live graph state (batches of 4 while the
// breadth target is unmet, then evidence + prove) and records the prompt
// size of every WAKE call — the first provider call of a fresh planner
// session: no assistant messages yet (only the wake user message plus, when
// the harness injects it, the system-reminder turn). Later calls in the same
// session replay accumulated tool traffic and are not the breadth signal.
type soakPlannerProvider struct {
	fn func() scriptTurn

	mu    sync.Mutex
	wakes int
	first int
	last  int
	max   int
}

func (p *soakPlannerProvider) observe(req llm.CompletionRequest) {
	for _, m := range req.Messages {
		if m.Role == llm.RoleAssistant {
			return // mid-session tool-turn replay, not the wake message
		}
	}
	size := len(strings.Join(req.System, "\n"))
	for _, m := range req.Messages {
		size += len(m.Text())
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.wakes++
	if p.wakes == 1 {
		p.first = size
	}
	p.last = size
	if size > p.max {
		p.max = size
	}
}

func (p *soakPlannerProvider) stats() (wakes, first, last, max int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.wakes, p.first, p.last, p.max
}

func (p *soakPlannerProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	if !isWorkerCall(req) {
		p.observe(req)
	}
	return (&scriptedProvider{turns: []scriptTurn{p.fn()}}).Stream(ctx, req)
}

func (p *soakPlannerProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if !isWorkerCall(req) {
		p.observe(req)
	}
	return (&scriptedProvider{turns: []scriptTurn{p.fn()}}).Complete(ctx, req)
}

// soakPlannerScript dispatches intents in batches of 4 whenever the pool is
// idle until `target` intents exist, then records evidence and proves the
// origin goal (assert-path — the test pack declares no prover).
func soakPlannerScript(t *testing.T, st *storetest.Store, taskID int64, target int) func() scriptTurn {
	t.Helper()
	return func() scriptTurn {
		intents := st.NodesByKind(taskID, "intent")
		for _, in := range intents {
			if in.State == "open" || in.State == "running" {
				return scriptTurn{text: "An intent is in flight; standing by."}
			}
		}
		if len(intents) < target {
			var b strings.Builder
			b.WriteString(`{"intents":[`)
			for i := 0; i < 4 && len(intents)+i < target; i++ {
				if i > 0 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, `{"summary":"soak intent %d"}`, len(intents)+i+1)
			}
			b.WriteString(`]}`)
			return scriptTurn{tools: []fakeToolUse{{name: "add_intent", input: b.String()}}}
		}
		evidence := int64(0)
		for _, f := range st.NodesByKind(taskID, "fact") {
			if s, _ := f.Payload["summary"].(string); s == "campaign evidence" {
				evidence = f.ID
			}
		}
		if evidence == 0 {
			return scriptTurn{tools: []fakeToolUse{{name: "record_fact",
				input: `{"summary":"campaign evidence","confidence":"observed","evidence":"all campaign intents completed"}`}}}
		}
		for _, g := range st.NodesByKind(taskID, "goal") {
			if g.State != "met" {
				return scriptTurn{tools: []fakeToolUse{{name: "prove_goal",
					input: fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d,"reason":"all campaign intents completed"}`, g.ID, evidence)}}}
			}
		}
		return scriptTurn{text: "Every goal is proven; the task is complete."}
	}
}

// TestSoakHundredIntents drives 100 intents through the scheduler (4
// workers, batches of 4 per planner wake, one record_fact per intent) and
// asserts: all intents settle done with exactly-once results, the final
// round proves the goal, planner prompt size stays bounded in the intent
// count (last wake's size within a CONSTANT of the first), no goroutine
// leaks, and the whole soak fits the CI budget.
func TestSoakHundredIntents(t *testing.T) {
	if testing.Short() {
		t.Skip("soak: skipped in -short")
	}
	const target = 100
	const promptBoundBytes = 12 * 1024 // constant slack over the first wake — NOT per-intent

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", fmt.Sprintf("complete %d campaign intents", target), "")
	if err != nil {
		t.Fatal(err)
	}

	p := testPack()
	p.Roles[0].Tools = append(p.Roles[0].Tools, "record_fact")
	planner := &soakPlannerProvider{fn: soakPlannerScript(t, st, task.ID, target)}
	// Workers are cheap no-ops: one conclusive text turn per intent session.
	// (The planner records the evidence fact it later proves with — worker
	// facts are not needed for the breadth claim.)
	worker := &scriptedProvider{turns: []scriptTurn{{text: "soak intent complete."}}}

	cfg := Config{
		Pack:     p,
		Store:    st,
		TaskID:   task.ID,
		Provider: &roleScriptedProvider{planner: planner, worker: worker},
		WorkDir:  ".",
		Tuning:   pack.TuningSpec{Workers: 4, HeartbeatSeconds: 1, DebounceMs: 10},
		// Adaptive heartbeat: ticks are skipped while workers hold intents,
		// so the round count tracks batches, not the wall clock.
		PlannerWakePolicy: WakePolicyAdaptive,
		SeedOriginGoal:    true,
		Transcripts:       transcript.NewStore(t.TempDir()),
		MaxRounds:         200,
		SettleGrace:       2 * time.Second,
		Logf:              func(string, ...any) {},
	}

	runtime.GC()
	time.Sleep(250 * time.Millisecond)
	baseline := runtime.NumGoroutine()
	start := time.Now()

	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	duration := time.Since(start)

	// Settled correctly: the final planner round proved the goal.
	if res.Reason != engine.TerminalGoalMet {
		t.Errorf("reason = %q, want %q (final round proves the goal)", res.Reason, engine.TerminalGoalMet)
	}
	if res.IntentsDone != target {
		t.Errorf("IntentsDone = %d, want %d", res.IntentsDone, target)
	}

	// Every intent done, each with EXACTLY ONE result row (claim CAS +
	// single settle = exactly-once execution; a retried intent would show a
	// second result row, which the scripted provider never triggers).
	rowsByIntent := map[int64]int{}
	for _, r := range st.Activity() {
		if r.Kind == EventResult && r.NodeID != 0 {
			rowsByIntent[r.NodeID]++
		}
	}
	intents := st.NodesByKind(task.ID, "intent")
	if len(intents) != target {
		t.Errorf("intents = %d, want %d", len(intents), target)
	}
	for _, in := range intents {
		if in.State != "done" {
			t.Errorf("intent #%d state = %q, want done", in.ID, in.State)
		}
		if n := rowsByIntent[in.ID]; n != 1 {
			t.Errorf("intent #%d has %d result rows, want exactly 1", in.ID, n)
		}
	}
	// And no transient-failure retries fired (the provider never failed).
	if n := countRows(st, EventWarning, "attempt"); n != 0 {
		t.Errorf("retry warning rows = %d, want 0 in a clean soak", n)
	}

	// The O(1)-in-breadth claim: planner prompt size must NOT grow with the
	// intent count. The wake message carries capped windows + honest totals
	// only, so the last wake's size must sit within a CONSTANT of the first
	// wake's (and the max within a slightly wider constant) — an O(N) leak
	// (e.g. an uncapped done-intent list) blows this at 100 intents.
	wakes, first, last, max := planner.stats()
	if wakes < target/4 {
		t.Errorf("planner wakes = %d, want >= %d (25 batches of 4)", wakes, target/4)
	}
	t.Logf("planner: %d wakes, prompt sizes first=%dB last=%dB max=%dB, wall clock=%s",
		wakes, first, last, max, duration.Truncate(time.Millisecond))
	if last > first+promptBoundBytes {
		t.Errorf("planner prompt grew with breadth: first=%dB last=%dB (bound first+%dB) — the O(1)-planner claim is false", first, last, promptBoundBytes)
	}
	if max > first+2*promptBoundBytes {
		t.Errorf("planner max prompt %dB exceeds first+%dB — unbounded growth in the wake path", max, first+2*promptBoundBytes)
	}

	// No goroutine leaks (the existing leak-test pattern).
	runtime.GC()
	time.Sleep(250 * time.Millisecond)
	if delta := runtime.NumGoroutine() - baseline; delta > 25 {
		t.Errorf("goroutine delta = %d after the soak, want <= 25 (workers/planner must exit)", delta)
	}

	// CI budget: the soak must stay far under the test step's wall clock.
	if duration > 150*time.Second {
		t.Errorf("soak took %s, want under the 150s CI budget", duration)
	}
}
