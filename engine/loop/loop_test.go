package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/guard"
	"github.com/artex-anything/artex-anything/engine/provers"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// The store under these tests is the canonical in-memory GraphStore fake
// (engine/store/storetest) shared with the graphtools suite.

// --- scripted fake provider ---------------------------------------------------

type fakeToolUse struct {
	name  string
	input string // JSON
}

type scriptTurn struct {
	text  string
	tools []fakeToolUse
}

// scriptedProvider emits canned turns in order; past the end it repeats the
// last turn (so unexpected extra model calls never hang a test).
type scriptedProvider struct {
	mu    sync.Mutex
	turns []scriptTurn
	i     int
	calls int
}

func (p *scriptedProvider) next() scriptTurn {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if len(p.turns) == 0 {
		return scriptTurn{text: "NOOP"}
	}
	if p.i >= len(p.turns) {
		return p.turns[len(p.turns)-1]
	}
	t := p.turns[p.i]
	p.i++
	return t
}

func (p *scriptedProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *scriptedProvider) Stream(_ context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		t := p.next()
		if !yield(llm.StreamEvent{Type: llm.SEMessageStart}, nil) {
			return
		}
		for j, tu := range t.tools {
			id := fmt.Sprintf("toolu_%d_%d", j, time.Now().UnixNano())
			if !yield(llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: id, ToolName: tu.name}, nil) {
				return
			}
			if !yield(llm.StreamEvent{Type: llm.SEToolInputJSON, Text: tu.input}, nil) {
				return
			}
		}
		if t.text != "" {
			if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: t.text}, nil) {
				return
			}
		}
		stop := "end_turn"
		if len(t.tools) > 0 {
			stop = "tool_use"
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stop}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (p *scriptedProvider) Complete(_ context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	t := p.next()
	var blocks []llm.ContentBlock
	for j, tu := range t.tools {
		blocks = append(blocks, llm.ContentBlock{
			Type: llm.BlockToolUse, ID: fmt.Sprintf("toolu_c%d_%d", j, time.Now().UnixNano()),
			Name: tu.name, Input: json.RawMessage(tu.input),
		})
	}
	if t.text != "" {
		blocks = append(blocks, llm.TextBlock(t.text))
	}
	stop := "end_turn"
	if len(t.tools) > 0 {
		stop = "tool_use"
	}
	return llm.Message{Role: llm.RoleAssistant, Content: blocks}, stop, llm.Usage{}, nil
}

// --- test pack -----------------------------------------------------------------

func testPack() *pack.Pack {
	return &pack.Pack{
		APIVersion: pack.APIVersion,
		Name:       "loop-test",
		Version:    "0.0.1",
		Roles: []pack.RoleSpec{
			// graphtools binds graph tools strictly by role.Tools — a role
			// with no list gets none (same contract the dev pack follows).
			{Key: "planner", Kind: "planner", MaxTurns: 6,
				Tools: []string{"graph_overview", "set_goals", "add_intent", "prove_goal", "node_detail"}},
			{Key: "worker", Kind: "worker", MaxTurns: 6,
				Tools: []string{"record_fact", "insert_entities", "report_finding", "node_detail"}},
		},
	}
}

func runConfig(st *storetest.Store, prov llm.Provider, taskID int64, hb int) Config {
	return Config{
		Pack:     testPack(),
		Store:    st,
		TaskID:   taskID,
		Provider: prov,
		WorkDir:  ".",
		Tuning:   pack.TuningSpec{Workers: 1, HeartbeatSeconds: hb},
		Logf:     func(f string, a ...any) { fmt.Printf("[engine] "+f+"\n", a...) }, // trace
	}
}

// (a) A task with no goals and nothing to do completes on the goalless
// branch after one (forced seed) planner round.
func TestGoallessTaskCompletes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "nothing to do", "")
	if err != nil {
		t.Fatal(err)
	}
	prov := &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}}

	res, err := Run(ctx, runConfig(st, prov, task.ID, 3600))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalStopped {
		t.Errorf("reason = %q, want %q", res.Reason, engine.TerminalStopped)
	}
	if res.TaskID != task.ID {
		t.Errorf("TaskID = %d, want %d", res.TaskID, task.ID)
	}
	if got := prov.callCount(); got != 1 {
		t.Errorf("provider calls = %d, want 1 (seed round only)", got)
	}
	tsk, err := st.GetTask(ctx, task.ID)
	if err != nil || tsk.Status != "done" {
		t.Errorf("task status = %q (err %v), want done", tsk.Status, err)
	}
}

// (b) The planner emits an intent, a worker claims it (CAS) and finishes,
// and the resulting DoneEvent wakes the planner; the task then settles on
// the goalless branch.
func TestIntentRoundTrip(t *testing.T) {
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

	res, err := Run(ctx, runConfig(st, prov, task.ID, 3600))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalStopped {
		t.Errorf("reason = %q, want %q", res.Reason, engine.TerminalStopped)
	}
	if res.IntentsDone != 1 {
		t.Errorf("IntentsDone = %d, want 1", res.IntentsDone)
	}
	if got := prov.callCount(); got < 3 {
		t.Errorf("provider calls = %d, want >= 3 (planner tool_use + follow-up + worker)", got)
	}
	// intent settled to done by the worker's CAS
	intents, err := st.ListByKind(ctx, task.ID, "intent", 100)
	if err != nil || len(intents) != 1 {
		t.Fatalf("ListByKind intents: %d nodes, err %v; want 1", len(intents), err)
	}
	if intents[0].State != "done" {
		t.Errorf("intent state = %q, want done", intents[0].State)
	}
	// The DoneEvent woke the loop: the run ended right after the worker
	// settled (well under the 3600s heartbeat), via the goalless check at
	// the edge wake — only the seed round was ever planned.
	rounds := 0
	for _, a := range st.Activity() {
		if a.Kind == "round" {
			rounds++
		}
	}
	if rounds != 1 {
		t.Errorf("planner rounds = %d, want 1 (seed only; edge wake settles goalless)", rounds)
	}
}

// (c) A pre-met goal graph settles the task immediately with reason
// goal_met — before any LLM call.
func TestGoalMetCompletes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "do a thing", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNode(ctx, task.ID, "goal",
		map[string]any{"criteria": "thing done"}, 0, "met", "origin"); err != nil {
		t.Fatal(err)
	}
	prov := &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}}

	res, err := Run(ctx, runConfig(st, prov, task.ID, 3600))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalGoalMet {
		t.Errorf("reason = %q, want %q", res.Reason, engine.TerminalGoalMet)
	}
	if res.GoalsMet != 1 || res.GoalsTotal != 1 {
		t.Errorf("goals = %d/%d, want 1/1", res.GoalsMet, res.GoalsTotal)
	}
	if got := prov.callCount(); got != 0 {
		t.Errorf("provider calls = %d, want 0 (settled before planning)", got)
	}
}

// (e) Settlement wrinkle (Phase-2 leftover): a worker mid-intent when the
// goal is proven must not leave the intent `running` forever on a settled
// task (the trail used to show "#N running / abandoned"). The settle
// cancels the workers, gives them a bounded grace, then sweeps every intent
// still `running` to `stopped` (existing ARTEX terminal taxonomy) BEFORE
// the task is marked done.
//
// Mechanics: a gated provider parks the worker's LLM call mid-intent — the
// intent is genuinely claimed and `running` (no store lock held, so the
// test can drive the store). The test then flips the goal to met; the loop
// must settle goal_met with ZERO intents left `running`, and the parked
// intent must read `stopped`.
func TestGoalMetSweepsRunningIntent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	gate := make(chan struct{}) // holds the worker mid-intent
	workerInFlight := make(chan struct{}, 1)
	prov := &gatedProvider{
		inner: &scriptedProvider{turns: []scriptTurn{
			{text: "NOOP"},              // planner round (seed or heartbeat wake)
			{text: "intent work done."}, // worker session turn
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

	type outcome struct {
		res engine.EngineResult
		err error
	}
	out := make(chan outcome, 1)
	go func() {
		res, rerr := Run(ctx, runConfig(st, prov, task.ID, 1)) // 1s heartbeat
		out <- outcome{res, rerr}
	}()

	// Wait until the worker has claimed the intent (state `running`) and is
	// parked inside its LLM call, then prove the goal underneath it.
	<-workerInFlight
	waitFor(t, 5*time.Second, func() bool {
		in, ok := st.Node(intentID)
		return ok && in.State == "running"
	})
	if err := st.SetNodeState(ctx, task.ID, goalID, "met"); err != nil {
		t.Fatal(err)
	}

	got := <-out
	if got.err != nil {
		t.Fatalf("Run: %v", got.err)
	}
	if got.res.Reason != engine.TerminalGoalMet {
		t.Errorf("reason = %q, want %q", got.res.Reason, engine.TerminalGoalMet)
	}
	tsk, gerr := st.GetTask(ctx, task.ID)
	if gerr != nil || tsk.Status != "done" {
		t.Errorf("task status = %q (err %v), want done", tsk.Status, gerr)
	}
	// Core assertion: a settled task has ZERO intents left in `running`,
	// and the abandoned intent was swept to `stopped` (existing terminal
	// taxonomy — not a new state, not a fictional `done`).
	for _, in := range st.NodesByKind(task.ID, "intent") {
		if in.State == "running" {
			t.Errorf("intent #%d still running on a settled task (abandoned, not swept)", in.ID)
		}
	}
	in, ok := st.Node(intentID)
	if !ok {
		t.Fatalf("intent #%d missing from store", intentID)
	}
	if in.State != "stopped" {
		t.Errorf("swept intent state = %q, want stopped", in.State)
	}
	// Release the parked worker; its late settle must be a harmless no-op
	// against the swept state.
	close(gate)
}

// waitFor polls cond until it holds or the budget elapses (last resort of
// the mid-intent reproduction: the claim CAS happens just before the gated
// LLM call, so a brief bounded wait removes the scheduling race without
// masking the behavior under test).
func waitFor(t *testing.T, budget time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", budget)
}

// gatedProvider parks WORKER-role LLM calls on gate (the worker is then
// genuinely mid-intent, state `running`) while letting planner calls
// through untouched. The worker system prompt carries the rendered role key
// ("role key worker"); the planner prompt never does.
type gatedProvider struct {
	inner         *scriptedProvider
	gate          chan struct{}
	workerStarted chan struct{} // signaled once, on the first gated call
	started       sync.Once
}

func isWorkerCall(req llm.CompletionRequest) bool {
	sys := strings.Join(req.System, "\n")
	return strings.Contains(sys, "role key worker")
}

func (p *gatedProvider) park() {
	p.started.Do(func() { close(p.workerStarted) })
	<-p.gate
}

func (p *gatedProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	if isWorkerCall(req) {
		p.park()
	}
	return p.inner.Stream(ctx, req)
}

func (p *gatedProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if isWorkerCall(req) {
		p.park()
	}
	return p.inner.Complete(ctx, req)
}

// (d) A planner prompt that fails to render (references a field the engine
// does not provide) is an infrastructure failure: Run returns an error, the
// task is failed (not done/stopped), and the reason is TerminalError.
func TestPlannerRenderFailureAbortsRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	packDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(packDir, "planner.md"),
		[]byte("Pack: {{.Pack.Name}} — {{.Pack.NoSuchField}}"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := testPack()
	for i := range p.Roles {
		if p.Roles[i].Kind == "planner" {
			p.Roles[i].Prompt = "planner.md"
		}
	}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "do a thing", "")
	if err != nil {
		t.Fatal(err)
	}
	prov := &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}}

	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Pack = p
	cfg.PackDir = packDir

	res, err := Run(ctx, cfg)
	if err == nil {
		t.Fatalf("Run: err = nil, want infrastructure error")
	}
	if !strings.Contains(err.Error(), "planner round") {
		t.Errorf("err = %v, want it to mention the failing planner round", err)
	}
	if res.Reason != engine.TerminalError {
		t.Errorf("reason = %q, want %q", res.Reason, engine.TerminalError)
	}
	tsk, gerr := st.GetTask(ctx, task.ID)
	if gerr != nil || tsk.Status != "failed" {
		t.Errorf("task status = %q (err %v), want failed", tsk.Status, gerr)
	}
	if got := prov.callCount(); got != 0 {
		t.Errorf("provider calls = %d, want 0 (never reached the LLM)", got)
	}
}

// (g) Phase-4 prerequisite #1 regression: a judge-prover pack (kind judge)
// is built into the registry and its goal autoProves end-to-end. The judge
// is the first builtin prover that calls provider.Complete directly; the
// scripted provider asserts the call happens with the input trust boundary
// in the system prompt, and the goal settles goal_met on the judge's pass
// verdict (verdict fact written back by graphtools).
func TestJudgePackAutoProvesGoal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// A judge-capable pack: goalTemplate.prover = "quality" (kind judge)
	// with autoProve, rubric resolved from the pack dir.
	packDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(packDir, "policies"), 0o755); err != nil {
		t.Fatal(err)
	}
	rubric := `# Rubric

## Criteria

**C1. Correctness** (weight 2)
The work does what the goal asked.

**C2. Clarity** (weight 1)
The summary states what was done.
`
	if err := os.WriteFile(filepath.Join(packDir, "policies", "rubric.md"), []byte(rubric), 0o644); err != nil {
		t.Fatal(err)
	}
	p := testPack()
	p.Domain.Nodes.GoalTemplate = pack.GoalTemplate{Prover: "quality", AutoProve: true}
	p.Provers = []pack.ProverSpec{{Name: "quality", Kind: "judge", Rubric: "policies/rubric.md"}}
	for i := range p.Roles {
		if p.Roles[i].Kind == "planner" {
			p.Roles[i].Tools = []string{"graph_overview", "prove_goal"}
		}
	}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "judge-test", "make it readable", "")
	if err != nil {
		t.Fatal(err)
	}
	goalID, err := st.AddNode(ctx, task.ID, "goal",
		map[string]any{"criteria": "the refactor is readable"}, 0, "open", "origin")
	if err != nil {
		t.Fatal(err)
	}
	factID, err := st.AddNode(ctx, task.ID, "fact",
		map[string]any{"summary": "extracted helper functions; go vet clean"}, 0, "confirmed", "worker-0")
	if err != nil {
		t.Fatal(err)
	}

	judgeJSON := fmt.Sprintf(`{"decision":"pass","score":0.9,` +
		`"criteria":[{"name":"C1. Correctness","pass":true,"comment":"goal criteria met"},` +
		`{"name":"C2. Clarity","pass":true,"comment":"clear"}],` +
		`"summary":"the refactor is readable"}`)
	inner := &scriptedProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{name: "prove_goal",
			input: fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d}`, goalID, factID)}}},
		{text: "The judge verified the goal; done."},
	}}
	prov := &judgeSpyProvider{inner: inner, verdict: judgeJSON}

	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Pack = p
	cfg.PackDir = packDir

	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalGoalMet {
		t.Errorf("reason = %q, want %q (judge pass must settle goal_met)", res.Reason, engine.TerminalGoalMet)
	}
	if res.GoalsMet != 1 || res.GoalsTotal != 1 {
		t.Errorf("goals = %d/%d, want 1/1", res.GoalsMet, res.GoalsTotal)
	}

	// The judge call happened, against the boundary-carrying system prompt.
	if prov.judgeCalls() == 0 {
		t.Fatal("the judge prover never called the provider")
	}
	sys, user := prov.lastJudgeRequest()
	if !strings.Contains(sys, provers.JudgeInputBoundary) {
		t.Error("judge system prompt missing the input trust boundary")
	}
	if !strings.Contains(user, "the refactor is readable") {
		t.Error("judge user message missing the goal criteria")
	}
	if !strings.Contains(user, "extracted helper functions") {
		t.Error("judge user message missing the evidence summary")
	}
	if !strings.Contains(user, "C1. Correctness") {
		t.Error("judge user message missing the rubric")
	}

	// graphtools wrote the typed verdict back as a fact.
	verdictFact := false
	for _, f := range st.NodesByKind(task.ID, "fact") {
		if name, _ := f.Payload["prover"].(string); name == "quality" {
			if v, _ := f.Payload["verdict"].(string); v == "pass" {
				verdictFact = true
			}
		}
	}
	if !verdictFact {
		t.Error("no judge verdict fact written back for prover quality")
	}
}

// judgeSpyProvider serves the canned verdict for judge Complete calls
// (recognized by the boundary segment in the system prompt) and delegates
// everything else to the scripted provider.
type judgeSpyProvider struct {
	inner   *scriptedProvider
	verdict string

	mu    sync.Mutex
	calls int
	sys   string
	user  string
}

func (p *judgeSpyProvider) isJudge(req llm.CompletionRequest) bool {
	return strings.Contains(strings.Join(req.System, "\n"), provers.JudgeInputBoundary)
}

func (p *judgeSpyProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if p.isJudge(req) {
		p.mu.Lock()
		p.calls++
		p.sys = strings.Join(req.System, "\n")
		if len(req.Messages) > 0 && len(req.Messages[0].Content) > 0 {
			p.user = req.Messages[0].Content[0].Text
		}
		p.mu.Unlock()
		return llm.Message{Role: llm.RoleAssistant,
			Content: []llm.ContentBlock{llm.TextBlock(p.verdict)}}, "end_turn", llm.Usage{}, nil
	}
	return p.inner.Complete(ctx, req)
}

func (p *judgeSpyProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return p.inner.Stream(ctx, req)
}

func (p *judgeSpyProvider) judgeCalls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *judgeSpyProvider) lastJudgeRequest() (sys, user string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sys, p.user
}

// --- A1 hardening regressions -------------------------------------------------
//
// logCapture collects Logf lines (the loop logs from every goroutine, so
// the capture is mutexed).
type logCapture struct {
	mu    sync.Mutex
	lines []string
}

func (l *logCapture) add(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func (l *logCapture) count(substr string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range l.lines {
		if strings.Contains(line, substr) {
			n++
		}
	}
	return n
}

func (l *logCapture) joined() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

// seedIntent pre-creates one open intent so a worker claims it without
// waiting on a scripted planner round.
func seedIntent(t *testing.T, ctx context.Context, st *storetest.Store, taskID int64, summary string) int64 {
	t.Helper()
	id, err := st.AddNode(ctx, taskID, "intent", map[string]any{"summary": summary}, 0, "open", "planner")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// roleScriptedProvider routes by session role: planner-role calls consume
// planner turns, worker-role calls consume worker turns. Test scenarios
// that need both sessions scripted stay free of cross-role turn races.
type roleScriptedProvider struct {
	planner *scriptedProvider
	worker  *scriptedProvider
}

func (p *roleScriptedProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	if isWorkerCall(req) {
		return p.worker.Stream(ctx, req)
	}
	return p.planner.Stream(ctx, req)
}

func (p *roleScriptedProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if isWorkerCall(req) {
		return p.worker.Complete(ctx, req)
	}
	return p.planner.Complete(ctx, req)
}

// (h) waitTimeout leak regression: before the fix, every bounded wait that
// timed out left a monitor goroutine blocked in wg.Wait() forever — with a
// worker parked past the settle grace, two monitors (complete's and Run's
// backstop) leaked per Run. The fix closes a done channel from the exiting
// worker itself, so the bounded wait is a plain select with nothing of its
// own to leak.
//
// 100 sequential runs, each with one worker parked past the settle grace
// (the intrinsic stuck worker the engine cannot reclaim); the goroutine
// count must grow by the parked workers only — NOT by another ~100 (or
// ~200) monitor goroutines on top.
func TestStuckWorkersDoNotAccumulateMonitorGoroutines(t *testing.T) {
	const runs = 100
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Second)
	defer cancel()

	var (
		mu     sync.Mutex
		gates  []chan struct{}
		parked int
	)
	// Release every parked worker at test end so its late settle is a
	// harmless no-op against the swept intent (and nothing outlives the
	// test binary).
	defer func() {
		mu.Lock()
		defer mu.Unlock()
		for _, g := range gates {
			close(g)
		}
	}()

	runtime.GC()
	time.Sleep(250 * time.Millisecond) // let earlier tests' goroutines drain
	baseline := runtime.NumGoroutine()

	for i := 0; i < runs; i++ {
		gate := make(chan struct{})
		workerStarted := make(chan struct{}, 1)
		prov := &gatedProvider{
			inner: &scriptedProvider{turns: []scriptTurn{
				{text: "NOOP"},         // planner seed round
				{text: "intent work."}, // worker turn (reached only after release)
			}},
			gate:          gate,
			workerStarted: workerStarted,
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
		intentID := seedIntent(t, ctx, st, task.ID, "park the worker mid-intent")

		hints := make(chan engine.HintEvent, 1)
		cfg := runConfig(st, prov, task.ID, 1) // 1s heartbeat (never fires)
		cfg.SettleGrace = 20 * time.Millisecond
		cfg.Hints = hints
		cfg.Logf = func(string, ...any) {} // quiet: 100 runs

		type outcome struct {
			res engine.EngineResult
			err error
		}
		out := make(chan outcome, 1)
		go func() {
			res, rerr := Run(ctx, cfg)
			out <- outcome{res, rerr}
		}()

		<-workerStarted
		waitFor(t, 10*time.Second, func() bool {
			in, ok := st.Node(intentID)
			return ok && in.State == "running"
		})
		mu.Lock()
		parked++
		gates = append(gates, gate)
		mu.Unlock()

		// Trip the goal and hint the planner awake: the run settles
		// goal_met, cancels the workers, waits the (20ms) grace, sweeps the
		// parked intent, and returns while the worker stays parked.
		if err := st.SetNodeState(ctx, task.ID, goalID, "met"); err != nil {
			t.Fatal(err)
		}
		hints <- engine.HintEvent{Text: "settle now"}
		got := <-out
		if got.err != nil {
			t.Fatalf("run %d: %v", i, got.err)
		}
		if got.res.Reason != engine.TerminalGoalMet {
			t.Fatalf("run %d: reason = %q, want %q", i, got.res.Reason, engine.TerminalGoalMet)
		}
	}

	if parked != runs {
		t.Fatalf("only %d/%d runs parked a worker; the measurement is vacuous", parked, runs)
	}
	runtime.GC()
	time.Sleep(250 * time.Millisecond)
	delta := runtime.NumGoroutine() - baseline
	// The intrinsic stuck workers are allowed (one per run); the leaking
	// monitors are not (two per run with the old waitTimeout).
	if delta > parked+25 {
		t.Fatalf("goroutine delta = %d after %d runs with %d parked workers: monitors are leaking (want ~%d)",
			delta, runs, parked, parked)
	}
}

// (i) errCh silent-drop regression: the error channel has a fixed buffer of
// 8 and the planner aborts on the first error it drains — every further
// infrastructure failure used to vanish without a trace when the buffer was
// full. Now every failure is logged where it occurs, and a drop is counted
// and reported on the settle line.
//
// Mechanics: a worker prompt that fails to render makes every worker
// session fail; the planner is parked inside its seed round so it cannot
// drain errCh. With 30 intents, exactly 8 errors fill the buffer and 22 are
// dropped — all 30 must be logged, and the settle line must report 22.
func TestEveryInfraErrorIsLoggedAndCounted(t *testing.T) {
	const intents = 30
	const errChCap = 8
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	packDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(packDir, "worker.md"),
		[]byte("Pack: {{.Pack.Name}} — {{.Pack.NoSuchField}}"), 0o644); err != nil {
		t.Fatal(err)
	}
	p := testPack()
	for i := range p.Roles {
		if p.Roles[i].Kind == "worker" {
			p.Roles[i].Prompt = "worker.md"
		}
	}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "storm the error channel", "")
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < intents; i++ {
		seedIntent(t, ctx, st, task.ID, fmt.Sprintf("intent %d", i))
	}

	// Park the planner inside its seed round (every planner-role call
	// blocks on the gate) so it cannot drain errCh during the storm.
	gate := make(chan struct{})
	plannerParked := make(chan struct{}, 1)
	prov := &plannerGateProvider{
		inner:  &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}},
		gate:   gate,
		parked: plannerParked,
	}

	logs := &logCapture{}
	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Pack = p
	cfg.PackDir = packDir
	cfg.Tuning = pack.TuningSpec{Workers: 4, HeartbeatSeconds: 3600}
	cfg.Logf = logs.add

	out := make(chan error, 1)
	go func() {
		_, rerr := Run(ctx, cfg)
		out <- rerr
	}()

	<-plannerParked
	waitFor(t, 30*time.Second, func() bool {
		n := 0
		for _, a := range st.Activity() {
			// NodeID != 0: the run-start "worker pool started" row is a
			// task-level engine result and never belongs to an intent.
			if a.Kind == "result" && a.NodeID != 0 {
				n++
			}
		}
		return n == intents
	})
	// Release the planner: its round ends, nothing is open or active, and
	// the run settles goalless — reporting the dropped count.
	close(gate)
	if err := <-out; err != nil {
		t.Fatalf("Run: %v", err)
	}

	if got := logs.count("infrastructure failure"); got != intents {
		t.Errorf("logged infrastructure failures = %d, want %d (every failure, delivered or dropped)", got, intents)
	}
	wantDropped := intents - errChCap
	if got := logs.count("error channel full"); got != wantDropped {
		t.Errorf("logged drops = %d, want %d", got, wantDropped)
	}
	if !strings.Contains(logs.joined(), fmt.Sprintf("infra_errors_dropped=%d", wantDropped)) {
		t.Errorf("settle line does not report infra_errors_dropped=%d\nlog:\n%s", wantDropped, logs.joined())
	}
}

// plannerGateProvider parks every PLANNER-role LLM call on gate (the
// planner prompt never carries the worker marker) while the test drives the
// store underneath.
type plannerGateProvider struct {
	inner  *scriptedProvider
	gate   chan struct{}
	parked chan struct{} // signaled once, on the first parked call
	once   sync.Once
}

func (p *plannerGateProvider) park() {
	p.once.Do(func() { close(p.parked) })
	<-p.gate
}

func (p *plannerGateProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	if !isWorkerCall(req) {
		p.park()
	}
	return p.inner.Stream(ctx, req)
}

func (p *plannerGateProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if !isWorkerCall(req) {
		p.park()
	}
	return p.inner.Complete(ctx, req)
}

// guardConfig installs the shared scripted provider into cfg: a
// pre-created intent whose worker session calls Bash once, then stops.
func guardConfig(cfg Config) Config {
	cfg.Provider = &roleScriptedProvider{
		planner: &scriptedProvider{turns: []scriptTurn{
			{text: "NOOP"}, // seed round (intent already open and being worked)
			{text: "NOOP"}, // edge wake after the worker settles
		}},
		worker: &scriptedProvider{turns: []scriptTurn{
			{tools: []fakeToolUse{{name: "Bash", input: `{"command":"echo guard-scenario"}`}}},
			{text: "done."},
		}},
	}
	return cfg
}

// guardResultRow finds the worker's Bash tool_result activity row (there is
// exactly one Bash call per scenario).
func guardResultRow(t *testing.T, ctx context.Context, st *storetest.Store, taskID int64) store.ActivityRow {
	t.Helper()
	rows, err := st.TailActivity(ctx, taskID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Kind == EventToolResult && r.Tool == "Bash" {
			return r
		}
	}
	t.Fatalf("no Bash tool_result activity row; rows:\n%+v", rows)
	return store.ActivityRow{}
}

// (j) Guard deny: a deny rule on Bash makes the tool call fail with the
// rule's reason, and the block is journalled on the owning intent (the
// tool_result activity row) — the honesty fix for checklists that
// advertise guards that don't enforce.
func TestGuardDenyBlocksBashAndRecordsOnIntent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	eval, err := guard.New(pack.GuardSpec{Rules: []pack.GuardRule{
		{Action: guard.ActionDeny, Match: pack.GuardRuleMatch{Tool: "Bash"}, Reason: "shell is off limits"},
	}})
	if err != nil {
		t.Fatal(err)
	}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "run a denied command", "")
	if err != nil {
		t.Fatal(err)
	}
	intentID := seedIntent(t, ctx, st, task.ID, "call bash")

	cfg := guardConfig(runConfig(st, nil, task.ID, 3600))
	cfg.Guard = eval

	if _, err := Run(ctx, cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}

	row := guardResultRow(t, ctx, st, task.ID)
	if !strings.Contains(row.Summary, "denied by guard: shell is off limits") {
		t.Errorf("denied tool_result summary = %q, want the rule's reason", row.Summary)
	}
	if row.NodeID != intentID {
		t.Errorf("denied tool_result row node = %d, want the intent %d", row.NodeID, intentID)
	}
	// The tool_use side of the blocked call is on the intent too.
	for _, a := range st.Activity() {
		if a.Kind == EventToolUse && a.Tool == "Bash" && a.NodeID == intentID {
			return
		}
	}
	t.Error("no tool_use activity row for the blocked Bash call on the intent")
}

// (k) Guard ask + AskDeny (the headless default): ask rules deny.
func TestGuardAskDeniedHeadless(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	eval, err := guard.New(pack.GuardSpec{Rules: []pack.GuardRule{
		{Action: guard.ActionAsk, Match: pack.GuardRuleMatch{Tool: "Bash"}, Reason: "needs a human"},
	}})
	if err != nil {
		t.Fatal(err)
	}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "run an ask command", "")
	if err != nil {
		t.Fatal(err)
	}
	intentID := seedIntent(t, ctx, st, task.ID, "call bash")

	cfg := guardConfig(runConfig(st, nil, task.ID, 3600)) // AskPolicy unset → Run defaults AskDeny
	cfg.Guard = eval

	if _, err := Run(ctx, cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}

	row := guardResultRow(t, ctx, st, task.ID)
	if !strings.Contains(row.Summary, "blocked by guard policy (ask, headless)") {
		t.Errorf("headless ask denial = %q, want the headless denial message", row.Summary)
	}
	if row.NodeID != intentID {
		t.Errorf("denial row node = %d, want intent %d", row.NodeID, intentID)
	}
}

// (l) Guard ask + AskQueue with StoreApprovalSink: the call blocks, the
// pending approval is visible to the UI surface (PendingApprovals), and an
// approval lets the call proceed.
func TestGuardAskQueueApprovalProceeds(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	eval, err := guard.New(pack.GuardSpec{Rules: []pack.GuardRule{
		{Action: guard.ActionAsk, Match: pack.GuardRuleMatch{Tool: "Bash"},
			Reason: "needs a human", TimeoutSeconds: 30},
	}})
	if err != nil {
		t.Fatal(err)
	}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "run an approved command", "")
	if err != nil {
		t.Fatal(err)
	}
	intentID := seedIntent(t, ctx, st, task.ID, "call bash")

	cfg := guardConfig(runConfig(st, nil, task.ID, 3600))
	cfg.Guard = eval
	cfg.AskPolicy = AskQueue
	cfg.Approvals = StoreApprovalSink{Store: st}

	out := make(chan error, 1)
	go func() {
		_, rerr := Run(ctx, cfg)
		out <- rerr
	}()

	// The call must BLOCK on the queued approval.
	var approvalID int64
	waitFor(t, 10*time.Second, func() bool {
		pend, err := st.PendingApprovals(ctx, task.ID)
		if err != nil || len(pend) == 0 {
			return false
		}
		approvalID = pend[0].ID
		return true
	})
	select {
	case err := <-out:
		t.Fatalf("Run returned while the approval was still pending: %v", err)
	case <-time.After(300 * time.Millisecond):
	}

	if err := st.DecideApproval(ctx, approvalID, true, "operator approved"); err != nil {
		t.Fatal(err)
	}
	if err := <-out; err != nil {
		t.Fatalf("Run: %v", err)
	}

	got, err := st.ApprovalResult(ctx, task.ID, approvalID)
	if err != nil || got.Status != "approved" {
		t.Errorf("approval status = %q (err %v), want approved", got.Status, err)
	}
	if pend, err := st.PendingApprovals(ctx, task.ID); err != nil || len(pend) != 0 {
		t.Errorf("PendingApprovals after decide = %d (err %v), want 0", len(pend), err)
	}
	row := guardResultRow(t, ctx, st, task.ID)
	if strings.Contains(row.Summary, "denied by guard") || strings.Contains(row.Summary, "blocked by guard") {
		t.Errorf("approved Bash call still denied: %q", row.Summary)
	}
	if !strings.Contains(row.Summary, "guard-scenario") {
		t.Errorf("approved Bash call result = %q, want the echo output", row.Summary)
	}
	if row.NodeID != intentID {
		t.Errorf("tool_result row node = %d, want intent %d", row.NodeID, intentID)
	}
}

// (m) Guard ask + AskQueue, decision never comes: when the rule's
// TimeoutSeconds elapses the call is denied and the run proceeds.
func TestGuardAskQueueTimeoutDenies(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	eval, err := guard.New(pack.GuardSpec{Rules: []pack.GuardRule{
		{Action: guard.ActionAsk, Match: pack.GuardRuleMatch{Tool: "Bash"},
			Reason: "needs a human", TimeoutSeconds: 1},
	}})
	if err != nil {
		t.Fatal(err)
	}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "run an undecided command", "")
	if err != nil {
		t.Fatal(err)
	}
	intentID := seedIntent(t, ctx, st, task.ID, "call bash")

	cfg := guardConfig(runConfig(st, nil, task.ID, 3600))
	cfg.Guard = eval
	cfg.AskPolicy = AskQueue
	cfg.Approvals = StoreApprovalSink{Store: st}

	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalStopped {
		t.Errorf("reason = %q, want %q (denial must not fail the run)", res.Reason, engine.TerminalStopped)
	}

	row := guardResultRow(t, ctx, st, task.ID)
	if !strings.Contains(row.Summary, "ask not approved") || !strings.Contains(row.Summary, "timed out") {
		t.Errorf("timed-out ask denial = %q, want 'ask not approved ... timed out'", row.Summary)
	}
	if row.NodeID != intentID {
		t.Errorf("denial row node = %d, want intent %d", row.NodeID, intentID)
	}
	// The approval row stays pending (undecided) — it outlives the run.
	if pend, err := st.PendingApprovals(ctx, task.ID); err != nil || len(pend) != 1 {
		t.Errorf("PendingApprovals after timeout = %d (err %v), want 1", len(pend), err)
	}
}
