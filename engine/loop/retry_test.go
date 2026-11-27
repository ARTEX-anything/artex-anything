package loop

import (
	"context"
	"errors"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
)

// --- flaky providers -----------------------------------------------------------
//
// The live failure mode being reproduced: provider bursts kill worker
// sessions — some before ANY model response, some with an empty response —
// and before the retry existed every such death settled the intent `blocked`
// and wasted a session the planner had to re-dispatch.

// flakyWorkerProvider fails the first `failures` WORKER-role calls with a
// provider transport error (the harness surfaces it as model_error), then
// delegates everything to success. Planner-role calls always pass through.
type flakyWorkerProvider struct {
	mu       sync.Mutex
	failures int
	calls    int
	success  *scriptedProvider
}

func (p *flakyWorkerProvider) shouldFail(req llm.CompletionRequest) bool {
	if !isWorkerCall(req) {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return p.calls <= p.failures
}

func (p *flakyWorkerProvider) callsMade() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

func (p *flakyWorkerProvider) Stream(_ context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	if p.shouldFail(req) {
		return func(yield func(llm.StreamEvent, error) bool) {
			yield(llm.StreamEvent{}, errors.New("provider burst: 503 upstream overloaded"))
		}
	}
	return p.success.Stream(context.Background(), req)
}

func (p *flakyWorkerProvider) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if p.shouldFail(req) {
		return llm.Message{}, "", llm.Usage{}, errors.New("provider burst: 503 upstream overloaded")
	}
	return p.success.Complete(context.Background(), req)
}

// emptyOnceWorkerProvider plays one EMPTY worker turn (completed, no text, no
// tool_use — the live-observed "died with zero work" mode) on the first
// worker call, then delegates to success.
type emptyOnceWorkerProvider struct {
	mu      sync.Mutex
	calls   int
	success *scriptedProvider
}

func (p *emptyOnceWorkerProvider) firstWorkerCall(req llm.CompletionRequest) bool {
	if !isWorkerCall(req) {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return p.calls == 1
}

func (p *emptyOnceWorkerProvider) Stream(_ context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	if p.firstWorkerCall(req) {
		return func(yield func(llm.StreamEvent, error) bool) {
			yield(llm.StreamEvent{Type: llm.SEMessageStart}, nil)
			yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "end_turn"}, nil)
			yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
		}
	}
	return p.success.Stream(context.Background(), req)
}

func (p *emptyOnceWorkerProvider) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if p.firstWorkerCall(req) {
		return llm.Message{Role: llm.RoleAssistant}, "end_turn", llm.Usage{}, nil
	}
	return p.success.Complete(context.Background(), req)
}

// overflowWorkerProvider fails every WORKER-role call with a context-length
// error (the harness's reactive-compaction recovery classifies it
// prompt_too_long — a terminal outcome: the input itself is the problem).
type overflowWorkerProvider struct {
	inner *scriptedProvider
}

func (p *overflowWorkerProvider) Stream(_ context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	if isWorkerCall(req) {
		return func(yield func(llm.StreamEvent, error) bool) {
			yield(llm.StreamEvent{}, errors.New("prompt is too long: 200000 tokens > 180000 maximum context length"))
		}
	}
	return p.inner.Stream(context.Background(), req)
}

func (p *overflowWorkerProvider) Complete(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if isWorkerCall(req) {
		return llm.Message{}, "", llm.Usage{}, errors.New("prompt is too long: 200000 tokens > 180000 maximum context length")
	}
	return p.inner.Complete(context.Background(), req)
}

// successScript is the worker behavior every retry test converges to: record
// one fact, then stop with a conclusive reply.
var successScript = []scriptTurn{
	{tools: []fakeToolUse{{name: "record_fact",
		input: `{"summary":"recovered fact","confidence":"observed","evidence":"worker finished after retry"}`}}},
	{text: "The intent is done; fact recorded."},
}

// retryConfig seeds one intent and runs the loop over a worker-role flaky
// provider. Transcripts are on (the retry resumes the same per-intent
// session), the heartbeat never fires, and the run settles through the
// goalless branch once the intent lands.
func retryConfig(t *testing.T, ctx context.Context, st *storetest.Store, prov llm.Provider) (Config, int64) {
	t.Helper()
	task, err := st.CreateTask(ctx, "loop-test", "survive a provider storm", "")
	if err != nil {
		t.Fatal(err)
	}
	intentID := seedIntent(t, ctx, st, task.ID, "the intent the provider keeps killing")
	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Transcripts = transcript.NewStore(t.TempDir())
	cfg.Logf = func(string, ...any) {} // quiet by default; tests opt back in
	return cfg, intentID
}

// countRows counts activity rows whose kind and summary match.
func countRows(st *storetest.Store, kind, substr string) int {
	n := 0
	for _, r := range st.Activity() {
		if r.Kind == kind && strings.Contains(r.Summary, substr) {
			n++
		}
	}
	return n
}

// (n1) A transient provider failure on the first worker session is retried on
// the SAME intent with the SAME transcript session; attempt 2 succeeds, the
// intent lands done, and the ledger shows the storm (one warning row) plus
// the retry in the intent's usage story.
func TestWorkerRetrySucceedsOnSecondAttempt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st := storetest.New()
	prov := &flakyWorkerProvider{failures: 1, success: &scriptedProvider{turns: successScript}}
	planner := &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}, {text: "NOOP"}}}
	cfg, intentID := retryConfig(t, ctx, st, &roleScriptedProvider{planner: planner, worker: prov})

	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalStopped {
		t.Errorf("reason = %q, want %q", res.Reason, engine.TerminalStopped)
	}
	in, ok := st.Node(intentID)
	if !ok || in.State != "done" {
		t.Fatalf("intent state = %q (ok=%t), want done (retry succeeded)", in.State, ok)
	}
	if res.IntentsDone != 1 {
		t.Errorf("IntentsDone = %d, want 1", res.IntentsDone)
	}
	if n := countRows(st, EventWarning, "attempt 1/3 after transient provider failure"); n != 1 {
		t.Errorf("retry warning rows = %d, want 1", n)
	}
	if n := countRows(st, EventResult, "survived 1 transient provider failure"); n != 1 {
		t.Errorf("settle row does not carry the retry in the intent's usage story")
	}
	// One transcript session, records from BOTH attempts: the retry resumed
	// the same session id rather than starting a new conversation.
	path := cfg.Transcripts.MainPath(WorkerSessionID(cfg.TaskID, intentID))
	recs, err := cfg.Transcripts.Load(path)
	if err != nil {
		t.Fatalf("loading transcript: %v", err)
	}
	users := 0
	for _, r := range recs {
		if r.Message != nil && r.Message.Role == llm.RoleUser {
			users++
		}
	}
	if users < 2 {
		t.Errorf("transcript user turns = %d, want >= 2 (two attempts in one session)", users)
	}
}

// (n2) An always-failing provider exhausts the retry budget: the intent
// settles blocked after exactly 3 attempts with the last error text, and two
// warning rows journal the storm.
func TestWorkerRetryExhaustsAndBlocks(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	st := storetest.New()
	prov := &flakyWorkerProvider{failures: 99, success: &scriptedProvider{turns: successScript}}
	planner := &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}, {text: "NOOP"}}}
	cfg, intentID := retryConfig(t, ctx, st, &roleScriptedProvider{planner: planner, worker: prov})

	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	_ = res
	in, ok := st.Node(intentID)
	if !ok || in.State != "blocked" {
		t.Fatalf("intent state = %q (ok=%t), want blocked after 3 attempts", in.State, ok)
	}
	if n := countRows(st, EventWarning, "attempt 1/3"); n != 1 {
		t.Errorf("attempt 1/3 warning rows = %d, want 1", n)
	}
	if n := countRows(st, EventWarning, "attempt 2/3"); n != 1 {
		t.Errorf("attempt 2/3 warning rows = %d, want 1", n)
	}
	if n := countRows(st, EventWarning, "attempt 3/3"); n != 0 {
		t.Errorf("attempt 3/3 warning rows = %d, want 0 (last attempt is not retried)", n)
	}
	// The settle carries the last provider error text and the retry count.
	found := false
	for _, r := range st.Activity() {
		if r.Kind == EventResult && r.NodeID == intentID &&
			strings.Contains(r.Summary, "provider burst: 503 upstream overloaded") &&
			strings.Contains(r.Summary, "survived 2 transient provider failure(s)") {
			found = true
		}
	}
	if !found {
		t.Error("blocked settle row lacks the last provider error text or the retry count")
	}
	if prov.callsMade() != 3 {
		t.Errorf("worker provider calls = %d, want 3 (attempts cap)", prov.callsMade())
	}
}

// (n3) The empty-completed death mode (completed with no text and no
// tool_use) is transient, not a legitimate done: retried, then succeeded.
func TestWorkerEmptyCompletedRetried(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st := storetest.New()
	prov := &emptyOnceWorkerProvider{success: &scriptedProvider{turns: successScript}}
	planner := &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}, {text: "NOOP"}}}
	cfg, intentID := retryConfig(t, ctx, st, &roleScriptedProvider{planner: planner, worker: prov})

	if _, err := Run(ctx, cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}
	in, ok := st.Node(intentID)
	if !ok || in.State != "done" {
		t.Fatalf("intent state = %q (ok=%t), want done (empty-completed retried)", in.State, ok)
	}
	if n := countRows(st, EventWarning, "completed with empty text and no tool_use"); n != 1 {
		t.Errorf("empty-completed warning rows = %d, want 1", n)
	}
}

// (n4) Terminal outcomes never retry: a completed session WITH work (text)
// settles done immediately — no warning rows, one worker call.
func TestWorkerCompletedWithWorkNeverRetried(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st := storetest.New()
	worker := &scriptedProvider{turns: []scriptTurn{{text: "conclusive outcome recorded."}}}
	planner := &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}, {text: "NOOP"}}}
	cfg, intentID := retryConfig(t, ctx, st, &roleScriptedProvider{planner: planner, worker: worker})

	if _, err := Run(ctx, cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}
	in, ok := st.Node(intentID)
	if !ok || in.State != "done" {
		t.Fatalf("intent state = %q (ok=%t), want done", in.State, ok)
	}
	if n := countRows(st, EventWarning, "attempt"); n != 0 {
		t.Errorf("warning rows = %d, want 0 (a completed session with output is never retried)", n)
	}
}

// (n5) prompt_too_long is terminal (the input is the problem): no retry, the
// intent settles blocked with the overflow surfaced.
func TestWorkerPromptTooLongNeverRetried(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	st := storetest.New()
	worker := &overflowWorkerProvider{inner: &scriptedProvider{turns: successScript}}
	planner := &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}, {text: "NOOP"}}}
	cfg, intentID := retryConfig(t, ctx, st, &roleScriptedProvider{planner: planner, worker: worker})

	if _, err := Run(ctx, cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}
	in, ok := st.Node(intentID)
	if !ok || in.State != "blocked" {
		t.Fatalf("intent state = %q (ok=%t), want blocked (prompt_too_long is terminal)", in.State, ok)
	}
	if n := countRows(st, EventWarning, "attempt"); n != 0 {
		t.Errorf("warning rows = %d, want 0 (prompt_too_long is never retried)", n)
	}
	found := false
	for _, r := range st.Activity() {
		if r.Kind == EventResult && r.NodeID == intentID && strings.Contains(r.Summary, "too long") {
			found = true
		}
	}
	if !found {
		t.Error("blocked settle row lacks the prompt_too_long error text")
	}
}

// (n6) A retry must not re-run after a KILL: the transient failure's backoff
// window is interrupted by Control.KillWork; the intent settles stopped and
// no second attempt is made.
func TestRetryDoesNotRunAfterKill(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st := storetest.New()
	prov := &flakyWorkerProvider{failures: 99, success: &scriptedProvider{turns: successScript}}
	planner := &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}, {text: "NOOP"}}}
	cfg, intentID := retryConfig(t, ctx, st, &roleScriptedProvider{planner: planner, worker: prov})
	ctl := &Control{}
	cfg.Control = ctl

	type outcome struct {
		res engine.EngineResult
		err error
	}
	out := make(chan outcome, 1)
	go func() {
		res, rerr := Run(ctx, cfg)
		out <- outcome{res, rerr}
	}()

	// Wait for the retry journal row (attempt 1 failed, backoff running),
	// then kill inside the 1s window.
	waitFor(t, 30*time.Second, func() bool {
		return countRows(st, EventWarning, "attempt 1/3") == 1
	})
	if err := ctl.KillWork(intentID); err != nil {
		t.Fatalf("KillWork: %v", err)
	}
	got := <-out
	if got.err != nil {
		t.Fatalf("Run: %v", got.err)
	}
	in, ok := st.Node(intentID)
	if !ok || in.State != "stopped" {
		t.Fatalf("intent state = %q (ok=%t), want stopped (killed during retry backoff)", in.State, ok)
	}
	if prov.callsMade() != 1 {
		t.Errorf("worker provider calls = %d, want 1 (a killed intent must not re-run)", prov.callsMade())
	}
}

// (n7) A retry must not re-run after a PAUSE either: the pause interrupts the
// backoff, the recoverable `paused` state is committed, and no second attempt
// runs.
func TestRetryDoesNotRunAfterPause(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st := storetest.New()
	prov := &flakyWorkerProvider{failures: 99, success: &scriptedProvider{turns: successScript}}
	planner := &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}, {text: "NOOP"}}}
	cfg, intentID := retryConfig(t, ctx, st, &roleScriptedProvider{planner: planner, worker: prov})
	ctl := &Control{}
	cfg.Control = ctl

	type outcome struct {
		res engine.EngineResult
		err error
	}
	out := make(chan outcome, 1)
	go func() {
		res, rerr := Run(ctx, cfg)
		out <- outcome{res, rerr}
	}()

	waitFor(t, 30*time.Second, func() bool {
		return countRows(st, EventWarning, "attempt 1/3") == 1
	})
	if err := ctl.PauseIntent(ctx, intentID); err != nil {
		t.Fatalf("PauseIntent: %v", err)
	}
	in, ok := st.Node(intentID)
	if !ok || in.State != "paused" {
		t.Fatalf("intent state = %q (ok=%t), want paused (paused during retry backoff)", in.State, ok)
	}
	if prov.callsMade() != 1 {
		t.Errorf("worker provider calls = %d, want 1 (a paused intent must not re-run)", prov.callsMade())
	}
	// Resume puts it back on the frontier; the pool retries (transcript
	// resume) and the run settles. Release the provider so attempt succeeds.
	prov.mu.Lock()
	prov.failures = 0
	prov.mu.Unlock()
	if err := ctl.ResumeIntent(ctx, intentID); err != nil {
		t.Fatalf("ResumeIntent: %v", err)
	}
	got := <-out
	if got.err != nil {
		t.Fatalf("Run: %v", got.err)
	}
	if in, ok := st.Node(intentID); !ok || in.State != "done" {
		t.Fatalf("intent state after resume = %q (ok=%t), want done", in.State, ok)
	}
}
