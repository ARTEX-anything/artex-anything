package loop

// Panic containment + wake-state conservatism regression tests, from the
// repo-audit self-campaign's HIGH findings: (1) no panic containment in
// package loop — a panicking tool/provider/hook would kill the whole server
// process; (2) store errors on HasActiveIntent/HasOpenGoal discarded in
// wake(), letting an errored probe settle a task with live work.

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// panicProvider panics on model calls whose system prompt matches `when`
// ("worker" = the rendered worker prompt, "all" = every call); unmatched
// calls go to the scripted inner provider.
type panicProvider struct {
	inner llm.Provider
	when  string
}

func (p *panicProvider) shouldPanic(req llm.CompletionRequest) bool {
	sys := strings.Join(req.System, "\n")
	if p.when == "worker" {
		return strings.Contains(sys, "role key worker")
	}
	return true // "all"
}

func (p *panicProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if p.shouldPanic(req) {
		panic("synthetic session panic")
	}
	return p.inner.Complete(ctx, req)
}

func (p *panicProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	if p.shouldPanic(req) {
		return func(yield func(llm.StreamEvent, error) bool) {
			panic("synthetic session panic")
		}
	}
	return p.inner.Stream(ctx, req)
}

func seededTaskWithIntent(t *testing.T, st store.GraphStore, pk *pack.Pack) (int64, Config) {
	t.Helper()
	task, err := st.CreateTask(context.Background(), pk.Name, "prove me", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Pack:           pk,
		Store:          st,
		TaskID:         task.ID,
		SeedOriginGoal: true,
		MaxRounds:      10,
		Tuning:         pack.TuningSpec{HeartbeatSeconds: 1, DebounceMs: 10},
	}
	return task.ID, cfg
}

// TestWorkerPanicSettlesIntentBlocked: a panicking worker session must
// settle the intent blocked with the panic recorded — and must NOT take
// down the process or the pool (the run continues to a clean settle).
func TestWorkerPanicSettlesIntentBlocked(t *testing.T) {
	ctx := context.Background()
	st := storetest.New()
	p := testPack()
	planner := &scriptedProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{
			name:  "add_intent",
			input: `{"intents":[{"summary":"doomed work that panics"}]}`,
		}}},
		{text: "NOOP"},
		{text: "NOOP"},
	}}
	prov := &panicProvider{inner: planner, when: "worker"}
	taskID, cfg := seededTaskWithIntent(t, st, p)
	cfg.Provider = prov
	cfg.Events = func(Event) {}

	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("run returned error (panic must be contained): %v", err)
	}
	_ = res

	rows, _ := st.TailActivity(ctx, taskID, 0, 200)
	found := false
	for _, r := range rows {
		if strings.Contains(r.Summary, "panic recovered in worker session") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no panic-recovered settle row in the ledger (%d rows)", len(rows))
	}
	// The doomed intent must be terminal-blocked, not stuck running.
	intents, _ := st.ListByKind(ctx, taskID, "intent", 50)
	for _, n := range intents {
		if n.State == "running" {
			t.Errorf("intent #%d left running after panic containment", n.ID)
		}
	}
}

// TestPlannerPanicAbortsRunCleanly: a panicking planner session aborts the
// run with an infra error — Run returns instead of crashing the process.
func TestPlannerPanicAbortsRunCleanly(t *testing.T) {
	ctx := context.Background()
	st := storetest.New()
	p := testPack()
	// Panics on everything (planner included).
	prov := &panicProvider{inner: &scriptedProvider{}, when: "all"}
	_, cfg := seededTaskWithIntent(t, st, p)
	cfg.Provider = prov

	res, err := Run(ctx, cfg)
	if err == nil {
		t.Fatal("planner panic should surface as an infra error, got nil")
	}
	if !strings.Contains(err.Error(), "panic recovered") {
		t.Errorf("err = %v, want the panic-recovered cause", err)
	}
	if res.Reason != engine.TerminalError {
		t.Errorf("reason = %q, want %q", res.Reason, engine.TerminalError)
	}
}

// errProbeStore fails the wake-state probes, simulating a transient store
// error; every other call passes through.
type errProbeStore struct {
	store.GraphStore
	// Atomic: the watcher goroutine flips these while engine goroutines
	// read them — plain fields race under CI's -race run.
	failProbes    atomic.Bool
	probeFailures atomic.Int64
}

func (s *errProbeStore) HasActiveIntent(ctx context.Context, taskID int64) (bool, error) {
	if s.failProbes.Load() {
		s.probeFailures.Add(1)
		return false, fmt.Errorf("synthetic store error")
	}
	return s.GraphStore.HasActiveIntent(ctx, taskID)
}

func (s *errProbeStore) HasOpenGoal(ctx context.Context, taskID int64) (bool, error) {
	if s.failProbes.Load() {
		s.probeFailures.Add(1)
		return false, fmt.Errorf("synthetic store error")
	}
	return s.GraphStore.HasOpenGoal(ctx, taskID)
}

// TestWakeStoreErrorNeverSettlesTask: a transient store error during the
// wake-state probe must NOT read as "no open goal, nothing active" — that
// settled tasks with live work as goalless (repo-audit finding). The run
// must keep waiting instead.
func TestWakeStoreErrorNeverSettlesTask(t *testing.T) {
	ctx := context.Background()
	base := storetest.New()
	est := &errProbeStore{GraphStore: base}
	p := testPack()
	planner := &scriptedProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{
			name:  "add_intent",
			input: `{"intents":[{"summary":"live work"}]}`,
		}}},
		{text: "NOOP"},
	}}
	task, err := base.CreateTask(ctx, p.Name, "goal", "")
	if err != nil {
		t.Fatal(err)
	}
	taskID := task.ID
	cfg := Config{
		Pack:           p,
		Store:          est,
		TaskID:         taskID,
		Provider:       planner,
		SeedOriginGoal: true,
		MaxRounds:      4,
		SettleGrace:    50 * time.Millisecond,
		Tuning:         pack.TuningSpec{HeartbeatSeconds: 1, DebounceMs: 10},
	}
	// Enable probe failures after the first wake (the intent exists, live
	// work is in flight — exactly the dangerous moment).
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			cnt, _ := base.ListByKind(ctx, taskID, "intent", 10)
			for _, n := range cnt {
				if n.State == "running" || n.State == "done" {
					est.failProbes.Store(true) // permanent: the conservative guard must hold
					return
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()

	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	// The run must survive multiple errored probes (the conservative guard
	// keeps it alive) and exit via the ROUND budget — never goalless with
	// zero completed intents, which is what the discarded errors caused.
	if got := est.probeFailures.Load(); got < 2 {
		t.Fatalf("probe failures observed = %d, want >=2 (error window never engaged)", got)
	}
	if res.Reason == engine.TerminalStopped && res.IntentsDone == 0 {
		t.Fatalf("run settled goalless with no completed intents despite live work: %+v", res)
	}
	if res.Reason != engine.TerminalMaxTurns {
		t.Errorf("reason = %q, want %q (round budget, not a goalless stop)", res.Reason, engine.TerminalMaxTurns)
	}
}

var _ = json.Marshal

// Regression (repo-audit finding #180): a BARE context cancellation (host
// cancels the parent ctx without a named AbortCause) used to settle the
// task with status "done" — recording an interrupted run as completed.
// It must land as reason=interrupted / status=stopped.
func TestBareCancelInterruptsNotCompletes(t *testing.T) {
	ctx := context.Background()
	st := storetest.New()
	pk := testPack()
	// Planner dispatches an intent; the worker parks forever on the gate.
	planner := &scriptedProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{
			name:  "add_intent",
			input: `{"intents":[{"summary":"long-running interrupted work"}]}`,
		}}},
		{text: "NOOP"},
	}}
	gate := make(chan struct{})
	prov := &parkingProvider{inner: planner, gate: gate, started: make(chan struct{})}
	task, err := st.CreateTask(ctx, pk.Name, "goal", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Pack:           pk,
		Store:          st,
		TaskID:         task.ID,
		Provider:       prov,
		SeedOriginGoal: true,
		MaxRounds:      10,
		SettleGrace:    50 * time.Millisecond,
		Tuning:         pack.TuningSpec{HeartbeatSeconds: 1, DebounceMs: 10},
	}
	runCtx, cancel := context.WithCancel(context.Background())
	out := make(chan error, 1)
	resCh := make(chan engine.EngineResult, 1)
	go func() {
		res, rerr := Run(runCtx, cfg)
		resCh <- res
		out <- rerr
	}()
	<-prov.started // worker is parked inside its LLM call
	cancel()       // bare cancel: no named AbortCause

	rerr := <-out
	res := <-resCh
	if rerr != nil {
		t.Fatalf("Run: %v", rerr)
	}
	if res.Reason != engine.TerminalInterrupted {
		t.Errorf("reason = %q, want %q", res.Reason, engine.TerminalInterrupted)
	}
	tsk, gerr := st.GetTask(ctx, task.ID)
	if gerr != nil {
		t.Fatal(gerr)
	}
	if tsk.Status != "stopped" {
		t.Errorf("task status = %q, want stopped (an interrupted run is not 'done')", tsk.Status)
	}
	close(gate)
}

// parkingProvider passes planner calls through and parks the FIRST worker
// call on gate (signaling started when it does).
type parkingProvider struct {
	inner   llm.Provider
	gate    chan struct{}
	started chan struct{}
	once    sync.Once
}

func (p *parkingProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if strings.Contains(strings.Join(req.System, "\n"), "role key worker") {
		p.once.Do(func() { close(p.started) })
		<-p.gate
	}
	return p.inner.Complete(ctx, req)
}

func (p *parkingProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	if strings.Contains(strings.Join(req.System, "\n"), "role key worker") {
		p.once.Do(func() { close(p.started) })
		return func(yield func(llm.StreamEvent, error) bool) {
			<-p.gate
			yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
		}
	}
	return p.inner.Stream(ctx, req)
}

// Regression (audit coverage finding #F186-adjacent): the buffered
// non-blocking notify paths (done + finding) drop on overflow with a log
// line. Pin it: N drops are logged, the buffered wakes survive the flood,
// and the notify calls never block (a full buffer must never wedge the
// worker that is calling them mid-intent).
func TestNotifyOverflowDropsAreLogged(t *testing.T) {
	drops := 0
	s := &state{
		doneCh:    make(chan engine.DoneEvent, doneChannelSize),
		findingCh: make(chan findingNote, doneChannelSize),
		cfg:       Config{TaskID: 7},
		logf:      func(f string, a ...any) { drops++ },
	}
	for i := 0; i < doneChannelSize; i++ {
		s.notifyDone(engine.DoneEvent{IntentID: int64(i + 1)})
		s.notifyFinding(int64(i+1), "note")
	}
	if drops != 0 {
		t.Fatalf("drops logged before overflow: %d", drops)
	}
	// Overflow: buffered full, non-blocking send must drop + log, not block.
	done := make(chan struct{})
	go func() {
		for i := 0; i < 50; i++ {
			s.notifyDone(engine.DoneEvent{IntentID: 999})
			s.notifyFinding(999, "flood")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("notify blocked on a full buffer")
	}
	if drops < 2 {
		t.Fatalf("drop log lines = %d, want >=2 (one done + one finding)", drops)
	}
	if len(s.doneCh) != doneChannelSize || len(s.findingCh) != doneChannelSize {
		t.Fatalf("buffered counts changed after overflow: done=%d finding=%d",
			len(s.doneCh), len(s.findingCh))
	}
	// The buffered wakes still fire: drain one and confirm content order.
	first := <-s.doneCh
	if first.IntentID != 1 {
		t.Errorf("buffered first done = intent #%d, want #1", first.IntentID)
	}
}
