package loop

// Adaptive planner wake policy regressions (pack tuning:
// plannerWakePolicy). The heartbeat is floored to 1s by tune(), so these
// tests run with heartbeatSeconds=1 and observe 2+ ticks within a few
// seconds. The wakeSpyProvider parks WORKER-role LLM calls on a gate (the
// worker is then genuinely mid-intent, store state `running`) and counts
// planner-role calls, capturing each planner wake's user input.

import (
	"context"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
)

// wakeSpyProvider parks worker calls on gate (same contract as
// gatedProvider) and, for planner calls, counts the call and records the
// last user message text — the assertion surface for "heartbeat wakes
// reached / did not reach the planner" and for the STALLED hard-floor
// marker.
type wakeSpyProvider struct {
	inner         *scriptedProvider
	gate          chan struct{}
	workerStarted chan struct{} // signaled once, on the first gated call
	started       sync.Once

	mu               sync.Mutex
	plannerCalls     int
	lastPlannerInput string
}

func (p *wakeSpyProvider) observe(req llm.CompletionRequest) {
	if isWorkerCall(req) {
		p.started.Do(func() { close(p.workerStarted) })
		<-p.gate
		return
	}
	user := ""
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role != llm.RoleUser {
			continue
		}
		for _, b := range req.Messages[i].Content {
			user += b.Text
		}
		break
	}
	p.mu.Lock()
	p.plannerCalls++
	p.lastPlannerInput = user
	p.mu.Unlock()
}

func (p *wakeSpyProvider) plannerCallCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.plannerCalls
}

func (p *wakeSpyProvider) plannerInput() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.lastPlannerInput
}

func (p *wakeSpyProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	p.observe(req)
	return p.inner.Stream(ctx, req)
}

func (p *wakeSpyProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.observe(req)
	return p.inner.Complete(ctx, req)
}

// parkedMidIntent runs the engine with a one-intent script whose worker is
// parked mid-intent (claimed, state `running`, blocked in its LLM call) and
// returns once the park is confirmed. seedGoal additionally seeds an open,
// unmet goal node, so edge wakes after the intent lands still run a planner
// round (a fully drained goalless graph short-circuits to the goalless stop
// before the planner is called — the wake fires, the round doesn't).
func parkedMidIntent(t *testing.T, policy string, hb int, seedGoal bool) (*wakeSpyProvider, <-chan engine.EngineResult, chan error, context.CancelFunc, chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)

	gate := make(chan struct{}) // holds the worker mid-intent
	started := make(chan struct{}, 1)
	prov := &wakeSpyProvider{
		inner: &scriptedProvider{turns: []scriptTurn{
			{tools: []fakeToolUse{{
				name:  "add_intent",
				input: `{"intents":[{"summary":"long-running survey intent"}]}`,
			}}},
			{text: "Intent dispatched."},
		}},
		gate:          gate,
		workerStarted: started,
	}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "explore the repo", "")
	if err != nil {
		t.Fatal(err)
	}
	if seedGoal {
		if _, err := st.AddNode(ctx, task.ID, "goal",
			map[string]any{"criteria": "never proven in this test"}, 0, "open", "origin"); err != nil {
			t.Fatal(err)
		}
	}
	cfg := runConfig(st, prov, task.ID, hb)
	cfg.Tuning.PlannerWakePolicy = policy

	res := make(chan engine.EngineResult, 1)
	rerr := make(chan error, 1)
	go func() {
		r, e := Run(ctx, cfg)
		res <- r
		rerr <- e
	}()

	// Wait until the worker has claimed the intent and is parked inside its
	// LLM call, then hand the pieces back to the caller.
	<-started
	waitFor(t, 10*time.Second, func() bool {
		for _, in := range st.NodesByKind(task.ID, "intent") {
			if in.State == "running" {
				return true
			}
		}
		return false
	})
	return prov, res, rerr, cancel, gate
}

// (a) Adaptive policy: while a worker is parked mid-intent, heartbeat ticks
// must NOT reach the planner — the tick has no new state to plan over and
// the round would be pure ceremony. Pre-fix (policy plumbed but the loop
// ignores it) the planner wakes on every tick and the call count climbs
// within any multi-second window.
func TestAdaptiveHeartbeatSkipsWakeWhileWorkerRunning(t *testing.T) {
	prov, res, rerr, cancel, gate := parkedMidIntent(t, WakePolicyAdaptive, 1, false)
	defer cancel()

	// Any 2.5s window contains at least two 1s heartbeat ticks regardless
	// of timer phase, so this comparison is race-free: pre-fix the count
	// climbs, post-fix it must stay exactly where the park left it.
	before := prov.plannerCallCount()
	time.Sleep(2500 * time.Millisecond)
	if got := prov.plannerCallCount(); got != before {
		t.Fatalf("planner calls grew from %d to %d while the worker was parked mid-intent — adaptive policy woke the planner on heartbeat ticks", before, got)
	}

	// Release the worker: its done event must settle the goalless task
	// (edge-triggered wakes are never suppressed; the done wake drains the
	// graph and short-circuits to the goalless stop before any planner
	// round — see TestAdaptiveStillWakesOnWorkerDone for the planner-call
	// variant).
	close(gate)
	if err := <-rerr; err != nil {
		t.Fatalf("Run: %v", err)
	}
	got := <-res
	if got.Reason != engine.TerminalStopped {
		t.Errorf("reason = %q, want %q (goalless stop after the intent landed)", got.Reason, engine.TerminalStopped)
	}
	if got.IntentsDone != 1 {
		t.Errorf("IntentsDone = %d, want 1", got.IntentsDone)
	}
}

// (b) Adaptive policy suppresses only heartbeat ticks, never edge-triggered
// wakes: with an open goal still on the graph, releasing the parked worker
// fires the done-event wake and the planner runs a round over it.
func TestAdaptiveStillWakesOnWorkerDone(t *testing.T) {
	prov, res, rerr, cancel, gate := parkedMidIntent(t, WakePolicyAdaptive, 3600, true)
	defer cancel()

	before := prov.plannerCallCount()
	close(gate)
	waitFor(t, 15*time.Second, func() bool { return prov.plannerCallCount() > before })

	// The graph never settles (the goal stays open by construction); cancel
	// to end the run cleanly.
	cancel()
	if err := <-rerr; err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Bare cancel = interrupted (the goal never closed; this run did not
	// complete) — the interrupted terminal, per the bare-cancel taxonomy.
	if got := <-res; got.Reason != engine.TerminalInterrupted {
		t.Errorf("reason = %q, want %q", got.Reason, engine.TerminalInterrupted)
	}
}

// (c) Stall safety survives the adaptive policy: with NOTHING running, an
// open unmet goal, and an empty frontier, heartbeat wakes still fire — and
// carry the STALLED hard-floor marker in the planner wake message (the
// condition the hard floor requires — open goal, no active intent — is
// exactly the condition adaptive never skips).
func TestAdaptivePreservesStallDetection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	prov := &wakeSpyProvider{inner: &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}}}
	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "an unmet goal stays open", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := runConfig(st, prov, task.ID, 1)
	cfg.Tuning.PlannerWakePolicy = WakePolicyAdaptive
	cfg.SeedOriginGoal = true // open origin goal; nothing else in the graph

	res := make(chan engine.EngineResult, 1)
	rerr := make(chan error, 1)
	go func() {
		r, e := Run(ctx, cfg)
		res <- r
		rerr <- e
	}()

	// Seed round + at least one heartbeat wake (nothing is running, so
	// adaptive must not skip them).
	waitFor(t, 15*time.Second, func() bool { return prov.plannerCallCount() >= 2 })
	if input := prov.plannerInput(); !strings.Contains(input, "STALLED") {
		t.Fatalf("planner wake input while stalled does not carry the STALLED hard-floor marker:\n%s", input)
	}

	// End the run; the provider never emits intents, so cancellation is the
	// only way out.
	cancel()
	if err := <-rerr; err != nil {
		t.Fatalf("Run: %v", err)
	}
	// Bare cancel = interrupted (the goal never closed; this run did not
	// complete) — the interrupted terminal, per the bare-cancel taxonomy.
	if got := <-res; got.Reason != engine.TerminalInterrupted {
		t.Errorf("reason = %q, want %q", got.Reason, engine.TerminalInterrupted)
	}
}

// (d) Back-compat pin: under the default fixed policy a parked worker does
// NOT suppress heartbeat wakes — the planner still sees every tick (the
// original behavior adaptive opted out of).
func TestFixedPolicyWakesOnHeartbeat(t *testing.T) {
	prov, res, rerr, cancel, gate := parkedMidIntent(t, WakePolicyFixed, 1, false)
	defer cancel()

	before := prov.plannerCallCount()
	waitFor(t, 15*time.Second, func() bool { return prov.plannerCallCount() > before })

	close(gate)
	if err := <-rerr; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := <-res; got.Reason != engine.TerminalStopped {
		t.Errorf("reason = %q, want %q (goalless stop after the intent landed)", got.Reason, engine.TerminalStopped)
	}
}
