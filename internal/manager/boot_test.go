package manager

import (
	"context"
	"fmt"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
)

func boolPtr(b bool) *bool { return &b }

// writeBootPackFixture is the resume fixture with the adaptive planner wake
// policy and a 1-worker pool: heartbeat ticks are skipped while a worker
// holds an intent, so a parked mid-flight intent does not burn planner
// rounds (a fixed-policy planner would exhaust its round budget standing by
// and settle the task out from under the parked work — exactly the
// premature-settle a real crash does not do).
func writeBootPackFixture(t *testing.T, packsDir, name string) {
	t.Helper()
	writePackFixtureAt(t, packsDir, name, `tuning:
  heartbeatSeconds: 1
  debounceMs: 10
  workers: 1
  plannerWakePolicy: adaptive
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

// waitForState polls until report returns "" (state converged); on timeout
// it fails with the LAST reported state so a stalled campaign is diagnosed,
// not guessed at.
func waitForState(t *testing.T, d time.Duration, report func() string) {
	t.Helper()
	deadline := time.Now().Add(d)
	var last string
	for time.Now().Before(deadline) {
		if last = report(); last == "" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("state not reached within %s: %s", d, last)
}

// --- boot recovery (ResumeOnBoot default ON) ----------------------------------

// TestBootRecoversInterruptedCampaign: a task left `running` by a dead
// process (status running, one intent stuck `running` with no owner) resumes
// at boot. The stuck intent is CASed back to `open` (re-claimable — the
// transcript resume continues it), the relaunch settles the campaign, and
// the ledger carries both the per-intent recovery rows and the campaign row.
func TestBootRecoversInterruptedCampaign(t *testing.T) {
	ctx := context.Background()
	packsDir := t.TempDir()
	writeBootPackFixture(t, packsDir, "p")
	st := storetest.New()

	// The crash state, exactly as a killed process leaves it: task running,
	// an open goal, two settled intents, one intent stuck `running` whose
	// owner goroutine no longer exists.
	task, err := st.CreateTask(ctx, "p", "survive the restart", "")
	if err != nil {
		t.Fatal(err)
	}
	taskID := task.ID
	if err := st.SetTaskStatus(ctx, taskID, "running"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNode(ctx, taskID, "goal",
		map[string]any{"criteria": "the campaign outcome is verifiably met"}, 0, "open", "origin"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []struct{ state, summary string }{
		{"done", "already-finished intent one"},
		{"done", "already-finished intent two"},
		{"running", "mid-flight intent killed by the process death"},
	} {
		if _, err := st.AddNode(ctx, taskID, "intent", map[string]any{"summary": s.summary}, 0, s.state, "planner"); err != nil {
			t.Fatal(err)
		}
	}

	worker := &scriptProvider{turns: []scriptTurn{
		{tool: "record_fact", input: `{"summary":"recovered intent fact","confidence":"observed","evidence":"worker completed the re-claimed intent"}`},
		{text: "The re-claimed intent is complete."},
	}}

	m, done := newTestManager(t, Options{
		PacksDir: packsDir,
		NewProvider: func() (llm.Provider, error) {
			return roleRouter{planner: resumePlannerScript(st, &taskID), worker: worker}, nil
		},
	}, map[string]store.GraphStore{"p": st})
	defer done()

	// Boot recovery launched the campaign; it must settle on its own.
	waitFor(t, 60*time.Second, func() bool { return m.RunOf(taskID) == nil })

	got, live, err := m.TaskStatus(taskID)
	if err != nil {
		t.Fatal(err)
	}
	if live {
		t.Errorf("task still live after boot-recovery settle")
	}
	if got.Status != "done" {
		t.Errorf("status = %q, want done (campaign resumed and settled)", got.Status)
	}

	// Every intent — including the recovered one — is done.
	for _, in := range st.NodesByKind(taskID, "intent") {
		if in.State != "done" {
			t.Errorf("intent #%d (%s) state = %q, want done after boot recovery", in.ID, in.Payload["summary"], in.State)
		}
	}
	// And the goal the planner proved is met.
	for _, g := range st.NodesByKind(taskID, "goal") {
		if g.State != "met" {
			t.Errorf("goal %d state = %q, want met", g.ID, g.State)
		}
	}

	rows, err := st.TailActivity(ctx, taskID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	recovered := 0
	campaign := false
	for _, r := range rows {
		if r.Kind == "sweep" && strings.Contains(r.Summary, "running→open at boot recovery") {
			recovered++
		}
		if r.Kind == "result" && strings.Contains(r.Summary, "campaign resumed after restart (boot recovery): 1 intents were in flight") {
			campaign = true
		}
	}
	if recovered != 1 {
		t.Errorf("boot-recovery intent rows = %d, want 1 (the stuck `running` intent)", recovered)
	}
	if !campaign {
		t.Errorf("no 'campaign resumed after restart' journal row; rows: %+v", rows)
	}
}

// --- mid-campaign restart (the 100-intent survivability claim) ----------------

// campaignPlannerScript drives a deterministic breadth campaign: dispatch
// intents in batches of 4 whenever the pool is idle until `target` intents
// exist, then (everything settled) record evidence and prove the origin
// goal. With parkAt > 0 the script FREEZES the planner forever once that
// many intents exist — the "process death" half of the restart test (a
// crashed process stops writing to the graph; the parked goroutine plays the
// dead run until the gate releases it at cleanup).
func campaignPlannerScript(st *storetest.Store, taskID *int64, target, parkAt int, park chan struct{}) *fnTurnProvider {
	return &fnTurnProvider{fn: func() scriptTurn {
		intents := st.NodesByKind(*taskID, "intent")
		if parkAt > 0 && len(intents) >= parkAt {
			<-park
		}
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
			return scriptTurn{tool: "add_intent", input: b.String()}
		}
		evidence := int64(0)
		for _, f := range st.NodesByKind(*taskID, "fact") {
			if s, _ := f.Payload["summary"].(string); s == "campaign evidence" {
				evidence = f.ID
			}
		}
		if evidence == 0 {
			return scriptTurn{tool: "record_fact", input: `{"summary":"campaign evidence","confidence":"observed","evidence":"all campaign intents completed"}`}
		}
		for _, g := range st.NodesByKind(*taskID, "goal") {
			if g.State != "met" {
				return scriptTurn{tool: "prove_goal", input: fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d,"reason":"all campaign intents completed"}`, g.ID, evidence)}
			}
		}
		return scriptTurn{text: "Every goal is proven; the task is complete."}
	}}
}

// parkAfterProvider plays its inner scripted turns for the first `after`
// provider calls, then parks forever on gate — the worker half of the
// simulated process death: the intent claimed when the calls run out stays
// `running` mid-session with no owner that will ever return.
type parkAfterProvider struct {
	inner *scriptProvider
	after int
	gate  chan struct{}
	logf  func(string, ...any)

	mu    sync.Mutex
	calls int
}

func (p *parkAfterProvider) callsMade() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *parkAfterProvider) park() bool {
	p.mu.Lock()
	p.calls++
	parked := p.calls > p.after
	p.mu.Unlock()
	if parked {
		if p.logf != nil {
			p.logf("[dead process] worker provider call #%d parking on the death gate", p.calls)
		}
		<-p.gate
	}
	return parked
}

func (p *parkAfterProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	_ = p.park()
	return p.inner.Stream(ctx, req)
}

func (p *parkAfterProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	_ = p.park()
	return p.inner.Complete(ctx, req)
}

// TestRestartMidCampaign runs a 100-intent campaign to ~intent 40, simulates
// the process dying (a NEW manager over the same store takes over — boot
// recovery re-claims the in-flight intent and relaunches), and asserts the
// campaign completes with exactly-once execution: every intent done, each
// with exactly one result row (the claim CAS + the boot running→open sweep
// guaranteeing no loss and no double-execution).
func TestRestartMidCampaign(t *testing.T) {
	ctx := context.Background()
	packsDir := t.TempDir()
	writeBootPackFixture(t, packsDir, "p")
	st := storetest.New()
	dataDir := t.TempDir() // shared across the two "processes": transcripts survive

	const target = 100
	gate := make(chan struct{})
	defer close(gate) // registered FIRST: releases the parked dead process after everything else tore down

	var taskID int64
	workerA := &parkAfterProvider{
		// One provider call completes one intent (a conclusive text turn);
		// call 41 parks mid-intent — the intent stays `running`, owned by a
		// goroutine that will never return. That is the crash shape.
		inner: &scriptProvider{turns: []scriptTurn{
			{text: "Intent complete."},
		}},
		after: 40,
		gate:  gate,
		logf:  func(f string, a ...any) { t.Logf(f, a...) },
	}
	// The dead process: abandoned, NOT shut down (a crash does not get to
	// sweep or correct anything). Its goroutines stay parked on gate.
	mA, err := New(Options{
		PacksDir:  packsDir,
		DataDir:   dataDir,
		Workers:   func() int { return 1 },
		MaxRounds: 500, // a 100-intent campaign cannot fit the engine default of 25
		Logf:      func(f string, a ...any) { t.Logf("[mgrA] "+f, a...) },
		NewProvider: func() (llm.Provider, error) {
			return roleRouter{planner: campaignPlannerScript(st, &taskID, target, 44, gate), worker: workerA}, nil
		},
		OpenStore: func(string) (store.GraphStore, error) { return st, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	id, err := mA.StartTask("p", fmt.Sprintf("complete %d campaign intents", target), "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	taskID = id

	// Run to ~intent #40 done with #41 mid-flight and the planner frozen.
	// (44 = the last batch the planner can dispatch before the parked worker
	// holds the pool forever: dispatch needs an idle pool.)
	waitForState(t, 120*time.Second, func() string {
		done, running, total := 0, 0, 0
		for _, in := range st.NodesByKind(taskID, "intent") {
			total++
			switch in.State {
			case "done":
				done++
			case "running":
				running++
			}
		}
		if done == 40 && running == 1 && total == 44 {
			return ""
		}
		return fmt.Sprintf("done=%d running=%d total=%d workerCalls=%d (want done=40 running=1 total=44)", done, running, total, workerA.callsMade())
	})

	// The replacement process: a NEW manager over the SAME store and
	// transcript dir. Boot recovery must re-claim the in-flight intent and
	// relaunch the campaign.
	workerB := &scriptProvider{turns: []scriptTurn{
		{text: "Intent complete."},
	}}
	mB, doneB := newTestManager(t, Options{
		PacksDir:  packsDir,
		DataDir:   dataDir,
		Workers:   func() int { return 1 },
		MaxRounds: 500,
		NewProvider: func() (llm.Provider, error) {
			return roleRouter{planner: campaignPlannerScript(st, &taskID, target, 0, nil), worker: workerB}, nil
		},
		OpenStore: func(string) (store.GraphStore, error) { return st, nil },
	}, map[string]store.GraphStore{"p": st})
	defer doneB()

	waitFor(t, 180*time.Second, func() bool {
		if mB.RunOf(taskID) != nil {
			return false
		}
		got, _, err := mB.TaskStatus(taskID)
		return err == nil && got.Status == "done"
	})

	// Exactly-once: all 100 intents exist, every one done, each with exactly
	// one result row (the parked intent has none from the dead process — its
	// single row comes from the re-claiming run).
	intents := st.NodesByKind(taskID, "intent")
	if len(intents) != target {
		t.Fatalf("intents = %d, want %d", len(intents), target)
	}
	rows, err := st.TailActivity(ctx, taskID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	results := map[int64]int{}
	recovered := 0
	campaign := false
	for _, r := range rows {
		if r.Kind == "result" && r.NodeID != 0 {
			results[r.NodeID]++
		}
		if r.Kind == "sweep" && strings.Contains(r.Summary, "running→open at boot recovery") {
			recovered++
		}
		if strings.Contains(r.Summary, "campaign resumed after restart (boot recovery)") {
			campaign = true
		}
	}
	for _, in := range intents {
		if in.State != "done" {
			t.Errorf("intent #%d state = %q, want done", in.ID, in.State)
		}
		if n := results[in.ID]; n != 1 {
			t.Errorf("intent #%d has %d result rows, want exactly 1 (exactly-once execution)", in.ID, n)
		}
	}
	if recovered != 1 {
		t.Errorf("boot-recovery re-claim rows = %d, want 1", recovered)
	}
	if !campaign {
		t.Errorf("no boot-recovery campaign journal row")
	}
}
