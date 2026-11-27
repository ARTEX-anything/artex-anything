package loop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/transcript"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
)

// transcript_test.go: the deterministic per-intent session ids, transcript
// resume, detached chat-message delivery (marker dedup), and the
// planner supervision tool attachment rules (S1c / S1d).

// (S1c) WorkerSessionID is deterministic per intent (ARTEX verbatim).
func TestWorkerSessionIDFormat(t *testing.T) {
	if got := WorkerSessionID(7, 42); got != "exp7-worker-i42" {
		t.Fatalf("WorkerSessionID = %q, want exp7-worker-i42", got)
	}
	if WorkerSessionID(1, 2) == WorkerSessionID(1, 3) {
		t.Fatal("distinct intents must map to distinct session ids")
	}
}

// transcriptConfig returns a config with transcripts wired to a fresh store
// (the test's temp dir), Control enabled, and the worker parked on the first
// model call.
func parkedTranscriptRun(t *testing.T, ctx context.Context, intentSummary string) (*storetest.Store, *gatedWorkerProvider, *Control, Config, int64, string) {
	t.Helper()
	spy := &workerSpyProvider{
		planner: &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}},
		worker: &scriptedProvider{turns: []scriptTurn{
			{text: "first attempt interrupted"},
			{text: "resumed and finished."},
		}},
	}
	prov := &gatedWorkerProvider{inner: spy, gate: make(chan struct{}), workerParked: make(chan struct{})}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "transcript work", "")
	if err != nil {
		t.Fatal(err)
	}
	intentID := seedIntent(t, ctx, st, task.ID, intentSummary)

	tdir := t.TempDir()
	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Control = &Control{}
	cfg.Transcripts = transcript.NewStore(tdir)
	return st, prov, cfg.Control, cfg, intentID, tdir
}

// (S1c) A paused-then-resumed intent RESUMES its prior conversation: the
// second run's request carries the first run's messages and the bare
// continue instruction — the intent context lives in the system prompt, so
// the transcript is what makes a resume a continuation.
func TestTranscriptResumeCarriesPriorContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	st, prov, ctrl, cfg, intentID, tdir := parkedTranscriptRun(t, ctx, "resumable survey")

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
	if err := ctrl.PauseIntent(ctx, intentID); err != nil {
		t.Fatalf("PauseIntent: %v", err)
	}
	close(prov.gate)
	if err := ctrl.ResumeIntent(ctx, intentID); err != nil {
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

	reqs := prov.inner.workerRequests()
	if len(reqs) < 2 {
		t.Fatalf("worker model calls = %d, want >= 2", len(reqs))
	}
	resumed := reqs[1]
	if resumed.msgs <= reqs[0].msgs {
		t.Errorf("resumed request carries %d messages, want more than the fresh run's %d (prior context must be replayed)", resumed.msgs, reqs[0].msgs)
	}
	if !strings.HasPrefix(resumed.lastUser, workerResumeInstruction) {
		// The instruction line is followed by the "Current time:" stamp that
		// moved out of the default system prompt (prompt-cache stability).
		t.Errorf("resumed input = %q, want the bare continue instruction %q prefix", resumed.lastUser, workerResumeInstruction)
	}
	// The transcript file exists under the deterministic per-intent id.
	if _, err := os.Stat(filepath.Join(tdir, WorkerSessionID(cfg.TaskID, intentID)+".jsonl")); err != nil {
		t.Errorf("transcript file for the intent missing: %v", err)
	}
}

// (S1c) Fresh intents get fresh sessions: two intents produce two distinct
// transcript files.
func TestFreshIntentFreshSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	tdir := t.TempDir()
	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "two intents", "")
	if err != nil {
		t.Fatal(err)
	}
	id1 := seedIntent(t, ctx, st, task.ID, "worker one works")
	id2 := seedIntent(t, ctx, st, task.ID, "worker two works")

	prov := &workerSpyProvider{
		planner: &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}},
		worker:  &scriptedProvider{turns: []scriptTurn{{text: "work done."}}},
	}
	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Transcripts = transcript.NewStore(tdir)

	if _, err := Run(ctx, cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, id := range []int64{id1, id2} {
		path := filepath.Join(tdir, WorkerSessionID(task.ID, id)+".jsonl")
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("transcript for intent #%d missing: %v", id, err)
		}
		if !strings.Contains(string(b), "work done.") {
			t.Errorf("transcript for intent #%d does not record the worker's reply", id)
		}
	}
}

// (S1c) The detached chat path (Control.SendMessage → runDetachedIntent):
// the human message becomes the marker-carrying user turn on a resumed
// conversation OUTSIDE the pool; a RETRIED delivery with the same requestID
// is marker-deduplicated into the continuation instruction and never replays
// the message.
func TestDetachedChatMessageAndMarkerDedup(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	spy := &workerSpyProvider{
		planner: &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}},
		worker:  &scriptedProvider{turns: []scriptTurn{{text: "executed the human instruction."}}},
	}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "chat continuation", "")
	if err != nil {
		t.Fatal(err)
	}
	// A paused intent, as it looks after a user paused the running work.
	intentID, err := st.AddNode(ctx, task.ID, "intent", map[string]any{"summary": "paused by user"}, 0, "paused", "worker-0")
	if err != nil {
		t.Fatal(err)
	}
	// An open goal keeps the run alive across both deliveries: without it
	// the first delivery's DoneEvent would settle the task goalless and
	// close the Control handle before the retry.
	if _, err := st.AddNode(ctx, task.ID, "goal", map[string]any{"criteria": "keep alive"}, 0, "open", "origin"); err != nil {
		t.Fatal(err)
	}

	tdir := t.TempDir()
	cfg := runConfig(st, spy, task.ID, 3600)
	cfg.Control = &Control{}
	cfg.Transcripts = transcript.NewStore(tdir)

	type outcome struct {
		res engine.EngineResult
		err error
	}
	out := make(chan outcome, 1)
	go func() {
		res, rerr := Run(ctx, cfg)
		out <- outcome{res, rerr}
	}()
	waitFor(t, 10*time.Second, cfg.Control.Live)

	if err := cfg.Control.SendMessage(ctx, intentID, "req-1", "check the config directory first"); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	// The paused intent is re-attributed to chat by the detached path.
	waitFor(t, 10*time.Second, func() bool {
		in, ok := st.Node(intentID)
		return ok && in.Owner == "chat"
	})
	waitFor(t, 20*time.Second, func() bool {
		in, ok := st.Node(intentID)
		return ok && in.State == "done"
	})

	// Simulate a RETRIED delivery: the same requestID against the same
	// conversation (paused again by the store, as a crashed run would leave
	// it). The marker must dedup into the continuation instruction.
	if ok, err := st.CompareAndSetIntentState(ctx, task.ID, intentID, "done", "paused"); err != nil || !ok {
		t.Fatalf("simulating a retry (done→paused): ok=%v err=%v", ok, err)
	}
	if err := cfg.Control.SendMessage(ctx, intentID, "req-1", "check the config directory first"); err != nil {
		t.Fatalf("retried SendMessage: %v", err)
	}
	waitFor(t, 20*time.Second, func() bool {
		in, ok := st.Node(intentID)
		return ok && in.State == "done"
	})

	reqs := spy.workerRequests()
	if len(reqs) < 2 {
		t.Fatalf("worker model calls = %d, want >= 2 (delivery + retry)", len(reqs))
	}
	first, retry := reqs[0], reqs[1]
	if !strings.Contains(first.lastUser, workerChatMarker("req-1")) || !strings.Contains(first.lastUser, "check the config directory first") {
		t.Errorf("first delivery input missing the marker + message:\n%q", first.lastUser)
	}
	if strings.Contains(retry.lastUser, workerChatMarker("req-1")) {
		t.Errorf("retried delivery replayed the marker-carrying message (dedup broken):\n%q", retry.lastUser)
	}
	if !strings.HasPrefix(retry.lastUser, workerChatRepeatInstruction) {
		// Followed by the "Current time:" stamp (moved out of the default
		// system prompt; see the resume test above).
		t.Errorf("retried delivery input = %q, want the continuation instruction prefix", retry.lastUser)
	}

	// Wind the run down: settle the goal so the run returns instead of
	// idling to the test timeout.
	goals := st.NodesByKind(task.ID, "goal")
	if len(goals) != 1 {
		t.Fatalf("goals = %d, want 1", len(goals))
	}
	if err := st.SetNodeState(ctx, task.ID, goals[0].ID, "met"); err != nil {
		t.Fatal(err)
	}
	got := <-out
	if got.err != nil {
		t.Fatalf("Run: %v", got.err)
	}
	_ = got
}

// (S1d) The planner session carries steer_work/kill_work (+ the supervision
// prompt block) ONLY when a Control handle is configured.
func TestPlannerSupervisionToolsAttachment(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	run := func(withControl bool) (toolNames []string, sys string) {
		st := storetest.New()
		task, err := st.CreateTask(ctx, "loop-test", "tooling", "")
		if err != nil {
			t.Fatal(err)
		}
		spy := &workerSpyProvider{
			planner: &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}},
			worker:  &scriptedProvider{turns: []scriptTurn{{text: "work"}}},
		}
		cfg := runConfig(st, spy, task.ID, 3600)
		if withControl {
			cfg.Control = &Control{}
		}
		if _, err := Run(ctx, cfg); err != nil {
			t.Fatalf("Run: %v", err)
		}
		reqs := spy.plannerRequests()
		if len(reqs) == 0 {
			t.Fatal("no planner request recorded")
		}
		return reqs[0].toolNames, reqs[0].sys
	}

	names, sys := run(false)
	for _, want := range []string{"steer_work", "kill_work"} {
		for _, n := range names {
			if n == want {
				t.Errorf("planner session advertised %q without a Control handle", want)
			}
		}
	}
	if strings.Contains(sys, supervisionPromptBlock) {
		t.Error("supervision prompt block present without a Control handle")
	}

	names, sys = run(true)
	have := map[string]bool{}
	for _, n := range names {
		have[n] = true
	}
	if !have["steer_work"] || !have["kill_work"] {
		t.Errorf("planner tools with Control = %v, want steer_work and kill_work", names)
	}
	if !strings.Contains(sys, supervisionPromptBlock) {
		t.Error("supervision prompt block missing from the planner prompt with Control on")
	}
}
