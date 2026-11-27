package loop

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/tool"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
)

// control_test.go: the per-intent supervision regressions (Control handle:
// steer / kill / pause / resume / detached chat), driven against the shared
// storetest fake and a scripted provider.

// --- request-recording providers ---------------------------------------------

// workerReq is one recorded WORKER-role model request: the message count,
// the LAST user text (transcript resume assertions), the full nested text
// (a hook-blocked tool call reaches the model inside a tool_result block,
// not a plain text block), and the advertised tool names.
type workerReq struct {
	msgs      int
	lastUser  string
	allText   string
	sys       string
	toolNames []string
}

// nestedText flattens every message's text, descending into tool_result
// blocks (whose payload text is nested one level).
func nestedText(msgs []llm.Message) string {
	var sb strings.Builder
	var walk []llm.ContentBlock
	for _, m := range msgs {
		walk = append(walk, m.Content...)
	}
	for len(walk) > 0 {
		b := walk[0]
		walk = walk[1:]
		if b.Type == llm.BlockText {
			sb.WriteString(b.Text)
		}
		walk = append(walk, b.Content...)
	}
	return sb.String()
}

// workerSpyProvider routes by role (like roleScriptedProvider) and records
// every worker-role request. Planner requests are not recorded.
type workerSpyProvider struct {
	planner *scriptedProvider
	worker  *scriptedProvider

	mu          sync.Mutex
	reqs        []workerReq // worker-role requests, in call order
	plannerReqs []workerReq // planner-role requests, in call order
}

func (p *workerSpyProvider) record(req llm.CompletionRequest) {
	wr := workerReq{msgs: len(req.Messages), allText: nestedText(req.Messages), sys: strings.Join(req.System, "\n")}
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if req.Messages[i].Role == llm.RoleUser {
			wr.lastUser = req.Messages[i].Text()
			break
		}
	}
	for _, tl := range req.Tools {
		wr.toolNames = append(wr.toolNames, tl.Name)
	}
	p.mu.Lock()
	if isWorkerCall(req) {
		p.reqs = append(p.reqs, wr)
	} else {
		p.plannerReqs = append(p.plannerReqs, wr)
	}
	p.mu.Unlock()
}

// plannerRequests returns the recorded planner-role requests.
func (p *workerSpyProvider) plannerRequests() []workerReq {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]workerReq(nil), p.plannerReqs...)
}

func (p *workerSpyProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	p.record(req)
	if isWorkerCall(req) {
		return p.worker.Stream(ctx, req)
	}
	return p.planner.Stream(ctx, req)
}

func (p *workerSpyProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.record(req)
	if isWorkerCall(req) {
		return p.worker.Complete(ctx, req)
	}
	return p.planner.Complete(ctx, req)
}

func (p *workerSpyProvider) workerRequests() []workerReq {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]workerReq(nil), p.reqs...)
}

// gatedWorkerProvider parks the FIRST worker-role model call on gate (the
// worker is then genuinely mid-intent with live registered work) while
// planner calls pass through. When ctx is cancelled (kill/pause), the park
// returns immediately so the session aborts promptly.
type gatedWorkerProvider struct {
	inner        *workerSpyProvider
	gate         chan struct{}
	workerParked chan struct{}
	parkOnce     sync.Once
}

func (p *gatedWorkerProvider) park(ctx context.Context) error {
	first := false
	p.parkOnce.Do(func() {
		first = true
		close(p.workerParked)
	})
	if !first {
		return nil // only the first worker call parks
	}
	select {
	case <-p.gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *gatedWorkerProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	if isWorkerCall(req) {
		if err := p.park(ctx); err != nil {
			// The aborted call never reaches the inner provider; record it
			// here so the spy sees the full request sequence.
			p.inner.record(req)
			return func(yield func(llm.StreamEvent, error) bool) {
				yield(llm.StreamEvent{}, err)
			}
		}
	}
	return p.inner.Stream(ctx, req)
}

func (p *gatedWorkerProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if isWorkerCall(req) {
		if err := p.park(ctx); err != nil {
			p.inner.record(req)
			return llm.Message{}, "", llm.Usage{}, err
		}
	}
	return p.inner.Complete(ctx, req)
}

// --- steer ---------------------------------------------------------------------

// (S1b) A queued steer message blocks the worker's NEXT tool call and its
// text reaches the model as the following input; the second queued message
// stays behind (FIFO, one per boundary) and is dropped at detach; Bash never
// executed.
func TestSteerBlocksNextToolCallAndReachesModel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	gate := make(chan struct{})
	spy := &workerSpyProvider{
		planner: &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}},
		worker: &scriptedProvider{turns: []scriptTurn{
			{tools: []fakeToolUse{{name: "Bash", input: `{"command":"echo never-executed-4311"}`}}},
			{text: "adjusted course and done."},
		}},
	}
	prov := &gatedWorkerProvider{inner: spy, gate: gate, workerParked: make(chan struct{})}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "survey", "")
	if err != nil {
		t.Fatal(err)
	}
	intentID := seedIntent(t, ctx, st, task.ID, "steerable survey")

	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Control = &Control{}

	type outcome struct {
		res engine.EngineResult
		err error
	}
	out := make(chan outcome, 1)
	go func() {
		res, rerr := Run(ctx, cfg)
		out <- outcome{res, rerr}
	}()

	<-prov.workerParked
	waitFor(t, 10*time.Second, func() bool {
		in, ok := st.Node(intentID)
		return ok && in.State == "running"
	})

	// Steering an unknown/finished intent errors; FIFO queue on the live one.
	if err := cfg.Control.SteerWork(999999, "nobody home"); err == nil {
		t.Fatal("steer to unknown intent must error")
	}
	if err := cfg.Control.SteerWork(intentID, "stop probing ports; focus on the config files"); err != nil {
		t.Fatalf("SteerWork: %v", err)
	}
	if err := cfg.Control.SteerWork(intentID, "second message must stay queued"); err != nil {
		t.Fatalf("second SteerWork: %v", err)
	}
	close(gate)

	got := <-out
	if got.err != nil {
		t.Fatalf("Run: %v", got.err)
	}
	in, ok := st.Node(intentID)
	if !ok || in.State != "done" {
		t.Fatalf("intent state = %q (ok %v), want done", in.State, ok)
	}

	reqs := spy.workerRequests()
	if len(reqs) < 2 {
		t.Fatalf("worker model calls = %d, want >= 2", len(reqs))
	}
	steered := reqs[1]
	if strings.Contains(steered.allText, "second message must stay queued") {
		t.Error("the second queued steer message was delivered at the same boundary (FIFO violated)")
	}
	if !strings.Contains(steered.allText, "stop probing ports") || !strings.Contains(steered.allText, steerPrefix) {
		t.Errorf("steer message did not reach the model as the next input:\n%q", steered.allText)
	}
	// The pending tool call was blocked, not executed.
	for _, a := range st.Activity() {
		if a.Kind == EventToolResult && a.Tool == "Bash" && strings.Contains(a.Summary, "never-executed-4311") {
			t.Error("the steered tool call was executed despite being blocked")
		}
	}
}

// (S1b) The steer box is FIFO at the state level, errors for intents without
// live work, and every undelivered entry is dropped on detach.
func TestSteerBoxFIFOAndDetachDrop(t *testing.T) {
	s := &state{
		work:     map[int64]*workExecution{},
		steerBox: map[int64][]string{},
		logf:     func(string, ...any) {},
		grace:    time.Second,
	}
	_, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	s.registerWork(7, cancel)

	if err := s.SteerWork(7, ""); err == nil {
		t.Fatal("empty steer message must error")
	}
	if err := s.SteerWork(8, "no such work"); err == nil {
		t.Fatal("steer to an intent without live work must error")
	}
	if err := s.SteerWork(7, "first"); err != nil {
		t.Fatalf("SteerWork: %v", err)
	}
	if err := s.SteerWork(7, "second"); err != nil {
		t.Fatalf("SteerWork: %v", err)
	}
	if msg, ok := s.drainSteer(7); !ok || msg != "first" {
		t.Fatalf("first drain = %q %v, want first", msg, ok)
	}
	if msg, ok := s.drainSteer(7); !ok || msg != "second" {
		t.Fatalf("second drain = %q %v, want second (FIFO)", msg, ok)
	}
	if _, ok := s.drainSteer(7); ok {
		t.Fatal("drain on an empty box must report false")
	}

	s.detachWork(7)
	if err := s.SteerWork(7, "after detach"); err == nil {
		t.Fatal("steer after detach must error")
	}
	if _, ok := s.drainSteer(7); ok {
		t.Fatal("detach must drop undelivered steering")
	}
}

// --- kill ----------------------------------------------------------------------

// (S1b) KillWork cancels the running work; runIntent classifies the named
// cause and settles the intent `stopped` with an error DoneEvent (result row
// IsError), which wakes the planner — the run then settles goalless.
func TestKillSettlesStoppedAndEmitsDoneEvent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	gate := make(chan struct{})
	spy := &workerSpyProvider{
		planner: &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}},
		worker:  &scriptedProvider{turns: []scriptTurn{{text: "still working"}}},
	}
	prov := &gatedWorkerProvider{inner: spy, gate: gate, workerParked: make(chan struct{})}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "killable work", "")
	if err != nil {
		t.Fatal(err)
	}
	intentID := seedIntent(t, ctx, st, task.ID, "direction that went off-track")

	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Control = &Control{}

	type outcome struct {
		res engine.EngineResult
		err error
	}
	out := make(chan outcome, 1)
	go func() {
		res, rerr := Run(ctx, cfg)
		out <- outcome{res, rerr}
	}()

	<-prov.workerParked
	waitFor(t, 10*time.Second, func() bool {
		in, ok := st.Node(intentID)
		return ok && in.State == "running"
	})
	if err := cfg.Control.KillWork(intentID); err != nil {
		t.Fatalf("KillWork: %v", err)
	}
	if err := cfg.Control.KillWork(999999); err == nil {
		t.Fatal("kill of an unknown intent must error")
	}

	got := <-out
	if got.err != nil {
		t.Fatalf("Run: %v", got.err)
	}
	if got.res.Reason != engine.TerminalStopped {
		t.Errorf("reason = %q, want %q (kill must not fail the run)", got.res.Reason, engine.TerminalStopped)
	}
	in, ok := st.Node(intentID)
	if !ok || in.State != "stopped" {
		t.Fatalf("killed intent state = %q (ok %v), want stopped", in.State, ok)
	}
	found := false
	for _, a := range st.Activity() {
		if a.Kind == EventResult && a.NodeID == intentID && strings.Contains(a.Summary, "planner killed") {
			found = true
		}
	}
	if !found {
		t.Error("no result row for the killed intent (settle must record the kill outcome)")
	}
	// The gate is irrelevant now (the park honored the kill's ctx cancel);
	// closing it keeps the test binary clean.
	close(gate)
}

// --- pause / resume -------------------------------------------------------------

// (S1b) PauseIntent cancels the work under the pause cause, runIntent commits
// the recoverable `paused` state with NO DoneEvent (the task stays running —
// a paused intent counts as active), the pause caller unblocks only after the
// state is durable, and ResumeIntent returns the intent to the frontier where
// the pool re-claims and finishes it.
func TestPauseResumeRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	gate := make(chan struct{})
	spy := &workerSpyProvider{
		planner: &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}},
		worker: &scriptedProvider{turns: []scriptTurn{
			{text: "first attempt interrupted"},
			{text: "resumed and finished."},
		}},
	}
	prov := &gatedWorkerProvider{inner: spy, gate: gate, workerParked: make(chan struct{})}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "pausable work", "")
	if err != nil {
		t.Fatal(err)
	}
	intentID := seedIntent(t, ctx, st, task.ID, "pausable survey")

	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Control = &Control{}

	type outcome struct {
		res engine.EngineResult
		err error
	}
	out := make(chan outcome, 1)
	go func() {
		res, rerr := Run(ctx, cfg)
		out <- outcome{res, rerr}
	}()

	<-prov.workerParked
	waitFor(t, 10*time.Second, func() bool {
		in, ok := st.Node(intentID)
		return ok && in.State == "running"
	})

	// Concurrent pause calls: one wins the reservation and commits; the
	// other conflicts (the reservation rule), which is fine.
	pauseErrs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { pauseErrs <- cfg.Control.PauseIntent(ctx, intentID) }()
	}
	sawOK, sawConflict := false, false
	for i := 0; i < 2; i++ {
		err := <-pauseErrs
		switch {
		case err == nil:
			sawOK = true
		case errors.Is(err, errWorkControlConflict):
			sawConflict = true
		default:
			t.Fatalf("PauseIntent: %v", err)
		}
	}
	if !sawOK {
		t.Fatal("no PauseIntent call committed the pause")
	}
	// At least one call must have succeeded; the conflicting one may error.
	// Simplify: whichever returned nil proves the commit; both-error fails.
	in, ok := st.Node(intentID)
	if !ok || in.State != "paused" {
		t.Fatalf("paused intent state = %q (ok %v), want paused", in.State, ok)
	}
	// A paused intent keeps the task active: nothing settled while paused.
	tsk, err := st.GetTask(ctx, task.ID)
	if err != nil || tsk.Status != "running" {
		t.Fatalf("task status while paused = %q (err %v), want running (no goalless settle)", tsk.Status, err)
	}
	for _, a := range st.Activity() {
		if a.Kind == EventResult && a.NodeID == intentID {
			t.Errorf("pause must not emit a DoneEvent/result row; found %q", a.Summary)
		}
	}

	// Resume: back to the frontier, re-claimed, and finished.
	close(gate)
	if err := cfg.Control.ResumeIntent(ctx, intentID); err != nil {
		t.Fatalf("ResumeIntent: %v", err)
	}
	waitFor(t, 20*time.Second, func() bool {
		in, ok := st.Node(intentID)
		return ok && in.State == "done"
	})
	got := <-out
	if got.err != nil {
		t.Fatalf("Run: %v", got.err)
	}
	if got.res.Reason != engine.TerminalStopped {
		t.Errorf("reason = %q, want %q", got.res.Reason, engine.TerminalStopped)
	}
	if reqs := spy.workerRequests(); len(reqs) < 2 {
		t.Errorf("worker model calls = %d, want >= 2 (resume must re-run the intent)", len(reqs))
	}
	_ = sawConflict
}

// --- task settle sweep ----------------------------------------------------------

// (S1b) complete() sweeps a paused intent to `stopped` (journalled): on a
// settled task a paused intent is unresumable, and leaving it paused would
// keep HasActiveIntent true forever.
func TestCompleteSweepsPausedIntent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	gate := make(chan struct{})
	spy := &workerSpyProvider{
		planner: &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}},
		worker:  &scriptedProvider{turns: []scriptTurn{{text: "parked work"}}},
	}
	prov := &gatedWorkerProvider{inner: spy, gate: gate, workerParked: make(chan struct{})}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "settle over a paused intent", "")
	if err != nil {
		t.Fatal(err)
	}
	goalID, err := st.AddNode(ctx, task.ID, "goal", map[string]any{"criteria": "settle me"}, 0, "open", "origin")
	if err != nil {
		t.Fatal(err)
	}
	intentID := seedIntent(t, ctx, st, task.ID, "paused when the task settles")

	hints := make(chan engine.HintEvent, 1)
	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Control = &Control{}
	cfg.Hints = hints

	type outcome struct {
		res engine.EngineResult
		err error
	}
	out := make(chan outcome, 1)
	go func() {
		res, rerr := Run(ctx, cfg)
		out <- outcome{res, rerr}
	}()

	<-prov.workerParked
	waitFor(t, 10*time.Second, func() bool {
		in, ok := st.Node(intentID)
		return ok && in.State == "running"
	})
	if err := cfg.Control.PauseIntent(ctx, intentID); err != nil {
		t.Fatalf("PauseIntent: %v", err)
	}
	if err := st.SetNodeState(ctx, task.ID, goalID, "met"); err != nil {
		t.Fatal(err)
	}
	hints <- engine.HintEvent{Text: "settle now"}

	got := <-out
	if got.err != nil {
		t.Fatalf("Run: %v", got.err)
	}
	if got.res.Reason != engine.TerminalGoalMet {
		t.Errorf("reason = %q, want %q", got.res.Reason, engine.TerminalGoalMet)
	}
	in, ok := st.Node(intentID)
	if !ok || in.State != "stopped" {
		t.Fatalf("paused intent after settle = %q (ok %v), want stopped (swept)", in.State, ok)
	}
	swept := false
	for _, a := range st.Activity() {
		if a.Kind == EventSweep && a.NodeID == intentID && strings.Contains(a.Summary, "paused→stopped") {
			swept = true
		}
	}
	if !swept {
		t.Error("no paused→stopped sweep row journalled for the intent")
	}
	close(gate)
}

// --- race-free concurrent supervision --------------------------------------------

// (S1b) Concurrent steer / kill / pause on one live intent must be race-free
// and leave the run in a consistent settleable state; after Run returns the
// Control handle is closed and every method errors.
func TestConcurrentSupervisionRaceFree(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	gate := make(chan struct{})
	defer close(gate) // release a worker parked past the settle, if any
	spy := &workerSpyProvider{
		planner: &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}},
		worker:  &scriptedProvider{turns: []scriptTurn{{text: "work"}, {text: "more work"}}},
	}
	prov := &gatedWorkerProvider{inner: spy, gate: gate, workerParked: make(chan struct{})}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "racy supervision", "")
	if err != nil {
		t.Fatal(err)
	}
	intentID := seedIntent(t, ctx, st, task.ID, "supervised intent")

	cfg := runConfig(st, prov, task.ID, 1) // heartbeat: let the loop settle however the race lands
	cfg.Control = &Control{}

	type outcome struct {
		res engine.EngineResult
		err error
	}
	out := make(chan outcome, 1)
	go func() {
		res, rerr := Run(ctx, cfg)
		out <- outcome{res, rerr}
	}()

	<-prov.workerParked
	waitFor(t, 10*time.Second, func() bool {
		in, ok := st.Node(intentID)
		return ok && in.State == "running"
	})

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_ = cfg.Control.SteerWork(intentID, fmt.Sprintf("nudge %d", i))
		}(i)
	}
	pauseErr := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { pauseErr <- cfg.Control.PauseIntent(ctx, intentID) }()
	}
	wg.Wait()
	// One decisive control action settles the outcome; whichever wins the
	// cancel race, the run must stay consistent. If PAUSE won, the intent
	// sits paused and the run cannot settle on its own — resume it so the
	// pool re-claims and finishes it. The pause commit is asynchronous
	// (PauseIntent may still be in flight), so poll until the intent lands
	// somewhere terminal or the resume has carried it through.
	killErr := cfg.Control.KillWork(intentID)
	_ = killErr // may legitimately conflict when pause won the race
	resumeDeadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(resumeDeadline) {
		in, _ := st.Node(intentID)
		if isTerminalIntentState(in.State) {
			break
		}
		if in.State == "paused" {
			if err := cfg.Control.ResumeIntent(ctx, intentID); err != nil {
				t.Logf("resume after race-pause: %v", err)
			}
		}
		time.Sleep(20 * time.Millisecond)
	}

	got := <-out
	if got.err != nil {
		t.Fatalf("Run: %v", got.err)
	}
	in, ok := st.Node(intentID)
	if !ok {
		t.Fatal("intent missing from store")
	}
	switch in.State {
	case "paused":
		t.Error("intent still paused after Run returned (must have been swept to stopped)")
	case "running", "open":
		t.Errorf("intent left %q after Run returned", in.State)
	}

	// Use-after-Run: the handle is closed and every method errors.
	if cfg.Control.Live() {
		t.Error("Control must not be live after Run returned")
	}
	if err := cfg.Control.SteerWork(intentID, "late"); !errors.Is(err, errControlClosed) {
		t.Errorf("SteerWork after Run = %v, want errControlClosed", err)
	}
	if err := cfg.Control.KillWork(intentID); !errors.Is(err, errControlClosed) {
		t.Errorf("KillWork after Run = %v, want errControlClosed", err)
	}
	if err := cfg.Control.PauseIntent(ctx, intentID); !errors.Is(err, errControlClosed) {
		t.Errorf("PauseIntent after Run = %v, want errControlClosed", err)
	}
	for i := 0; i < 2; i++ {
		if err := <-pauseErr; err != nil && !errors.Is(err, errWorkControlConflict) && !errors.Is(err, errControlClosed) && ctx.Err() == nil {
			t.Errorf("concurrent PauseIntent: %v", err)
		}
	}
}

// --- supervision tools (S1d) ------------------------------------------------------

// (S1d) The supervision tools delegate to Control: steer queues on a running
// intent and errors when idle; kill cancels under the named cause;
// get_worker_output is NOT re-registered (graphtools owns it); nil Control
// builds no tools.
func TestSupervisionToolsDelegation(t *testing.T) {
	ctx := context.Background()
	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "supervise", "")
	if err != nil {
		t.Fatal(err)
	}
	intentID, err := st.AddNode(ctx, task.ID, "intent", map[string]any{"summary": "target"}, 0, "open", "planner")
	if err != nil {
		t.Fatal(err)
	}

	if got := NewSupervisionTools(nil, st, task.ID); len(got) != 0 {
		t.Fatalf("NewSupervisionTools(nil) = %d tools, want 0", len(got))
	}

	s := &state{
		cfg:      Config{TaskID: task.ID, Store: st},
		store:    st,
		work:     map[int64]*workExecution{},
		steerBox: map[int64][]string{},
		logf:     func(string, ...any) {},
		grace:    2 * time.Second,
	}
	ctrl := &Control{}
	ctrl.bind(s)
	tools := NewSupervisionTools(ctrl, st, task.ID)
	names := map[string]tool.CoreTool{}
	for _, tl := range tools {
		names[tl.Name()] = tl
	}
	if _, ok := names["get_worker_output"]; ok {
		t.Error("get_worker_output must not be re-registered here (graphtools owns it)")
	}
	if len(names) != 2 {
		t.Fatalf("supervision tools = %v, want exactly steer_work and kill_work", names)
	}

	run := func(name string, in string) tool.Result {
		t.Helper()
		res, err := names[name].Call(ctx, []byte(in), nil)
		if err != nil {
			t.Fatalf("%s call: %v", name, err)
		}
		return res
	}

	// steer on a non-intent node errors at validation.
	if _, err := st.AddNode(ctx, task.ID, "goal", map[string]any{"criteria": "x"}, 0, "open", "planner"); err != nil {
		t.Fatal(err)
	}
	goalID, _ := st.AddNode(ctx, task.ID, "goal", map[string]any{"criteria": "y"}, 0, "open", "planner")
	if res := run("steer_work", fmt.Sprintf(`{"intent_id":%d,"message":"x"}`, goalID)); !isErrorResult(res) {
		t.Error("steer_work on a goal id must error")
	}

	// steer with no live work errors (idle intent).
	if res := run("steer_work", fmt.Sprintf(`{"intent_id":%d,"message":"focus"}`, intentID)); !isErrorResult(res) {
		t.Error("steer_work on an idle intent must error")
	}

	// steer on a RUNNING intent queues the message.
	wctx, wcancel := context.WithCancelCause(ctx)
	defer wcancel(nil)
	s.registerWork(intentID, wcancel)
	res := run("steer_work", fmt.Sprintf(`{"intent_id":%d,"message":"stop X, do Y"}`, intentID))
	if isErrorResult(res) {
		t.Fatalf("steer_work on a running intent errored: %v", res)
	}
	if msg, ok := s.drainSteer(intentID); !ok || msg != "stop X, do Y" {
		t.Fatalf("drained steer = %q %v, want the queued message", msg, ok)
	}

	// kill_work cancels the work under the named cause.
	if res := run("kill_work", fmt.Sprintf(`{"intent_id":%d}`, intentID)); isErrorResult(res) {
		t.Fatalf("kill_work errored: %v", res)
	}
	cause := context.Cause(wctx)
	if !errors.Is(cause, AbortKilledByPlanner) {
		t.Fatalf("kill cause = %v, want AbortKilledByPlanner", cause)
	}
	// A repeated kill is an idempotent no-op while the work is still
	// registered (the cancel already fired); after detach it errors.
	if res := run("kill_work", fmt.Sprintf(`{"intent_id":%d}`, intentID)); isErrorResult(res) {
		t.Error("kill_work on a still-registered cancelled work must stay a no-op success")
	}
	s.detachWork(intentID)
	if res := run("kill_work", fmt.Sprintf(`{"intent_id":%d}`, intentID)); !isErrorResult(res) {
		t.Error("kill_work after detach must error")
	}

	// Collision rule: a clashing name is warned and skipped.
	warned := make(chan string, 1)

	clash := claimSupervisionTools([]tool.CoreTool{tool.Build(tool.Spec{Name: "steer_work"})},
		tools, func(f string, a ...any) { warned <- fmt.Sprintf(f, a...) })
	if len(clash) != 1 {
		t.Fatalf("claimSupervisionTools kept %d tools past a steer_work clash, want only kill_work", len(clash))
	}
	if clash[0].Name() != "kill_work" {
		t.Fatalf("kept %q, want kill_work", clash[0].Name())
	}
	select {
	case w := <-warned:
		if !strings.Contains(w, "steer_work") {
			t.Errorf("clash warning = %q, want it to name the tool", w)
		}
	default:
		t.Error("no clash warning emitted")
	}

}

// isErrorResult reports whether a tool.Result is the error form.
func isErrorResult(r tool.Result) bool {
	return r.IsError
}

// isTerminalIntentState reports whether an intent state is terminal (the
// race test polls until the cancel race lands somewhere final).
func isTerminalIntentState(s string) bool {
	switch s {
	case "done", "stopped", "blocked", "exhausted":
		return true
	}
	return false
}

// --- empty-turn nudge -----------------------------------------------------------

// (S1b) The Stop hook injects the empty-turn continuation nudge for a
// thinking-only turn, at most defaultEmptyTurnNudges times per intent; real
// text/tool turns never trigger it, and limit<=0 disables the layer.
func TestEmptyTurnNudgeCappedAtTwo(t *testing.T) {
	nudges := &atomic.Int64{}
	h := steerHooks{nudges: nudges, limit: defaultEmptyTurnNudges, label: "worker-0 #1", logf: func(string, ...any) {}}

	thinkingOnly := []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{{Type: llm.BlockThinking, Thinking: "deep in thought"}}}}
	realTurn := []llm.Message{{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("all done")}}}

	// Two thinking-only turns get nudged, the third is let through.
	for i := 1; i <= defaultEmptyTurnNudges; i++ {
		prevent, blocking, _ := h.Stop(context.Background(), thinkingOnly)
		if prevent || len(blocking) != 1 || blocking[0] != emptyTurnNudge {
			t.Fatalf("nudge %d: prevent=%v blocking=%v, want the continuation nudge", i, prevent, blocking)
		}
	}
	if prevent, blocking, _ := h.Stop(context.Background(), thinkingOnly); prevent || len(blocking) != 0 {
		t.Fatalf("nudge past the cap: prevent=%v blocking=%v, want no injection", prevent, blocking)
	}
	// The counter counts attempts (the over-cap attempt is consumed but not
	// injected — ARTEX parity).
	if got := nudges.Load(); got != int64(defaultEmptyTurnNudges)+1 {
		t.Errorf("nudge counter = %d, want %d attempts", got, defaultEmptyTurnNudges+1)
	}

	// A turn with real text is a natural completion — never nudged.
	if _, blocking, _ := h.Stop(context.Background(), realTurn); len(blocking) != 0 {
		t.Errorf("text turn nudged: %v", blocking)
	}

	// Disabled layer: limit<=0 never injects.
	off := steerHooks{nudges: &atomic.Int64{}, limit: 0, logf: func(string, ...any) {}}
	if _, blocking, _ := off.Stop(context.Background(), thinkingOnly); len(blocking) != 0 {
		t.Errorf("disabled layer injected: %v", blocking)
	}
}
