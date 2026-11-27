package manager

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine/loop"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
)

// supervision_test.go: the manager-side S3 plumbing — the workers override
// on StartTask, transcript cleanup on DeleteTask, the planner chat channel
// (journal + hint delivery), and the refusal of every supervision delegate
// without a live run. The engine's supervision semantics themselves are
// engine/loop's tests; the HTTP surface is internal/server's.

// StartTask workers override: >0 beats the pack's tuning.workers; 0 follows
// it. The effective pool size is observable on the Run.
func TestStartTaskWorkersOverrideAndPackFallback(t *testing.T) {
	packsDir := t.TempDir()
	writePackFixture(t, packsDir, "p", "tuning:\n  workers: 5\n")
	st := storetest.New()
	m, done := newTestManager(t, Options{PacksDir: packsDir}, map[string]store.GraphStore{"p": st})
	defer done()

	id, err := m.StartTask("p", "override wins", "", "", 2)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id) != nil })
	if got := m.RunOf(id).Workers(); got != 2 {
		t.Errorf("run workers = %d, want 2 (override beats tuning 5)", got)
	}
	if _, err := m.CancelTask(id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id) == nil })

	// Stored 0 → follow the pack's tuning.
	id2, err := m.StartTask("p", "pack tuning wins", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id2) != nil })
	if got := m.RunOf(id2).Workers(); got != 5 {
		t.Errorf("run workers = %d, want 5 (pack tuning)", got)
	}
	_, _ = m.CancelTask(id2)
}

// DeleteTask removes the task's transcript files (exp<id>-*) file-by-file;
// a lingering sidechain directory is tolerated (logged, never fatal).
func TestDeleteTaskRemovesTranscripts(t *testing.T) {
	st := storetest.New()
	m, done := newTestManager(t, Options{}, map[string]store.GraphStore{"p": st})
	defer done()

	id, err := m.StartTask("p", "transcript cleanup", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	transDir := filepath.Join(m.opts.DataDir, "transcripts", "p")
	if err := os.MkdirAll(transDir, 0o755); err != nil {
		t.Fatal(err)
	}
	session := fmt.Sprintf("exp%d-worker-i1", id)
	if err := os.WriteFile(filepath.Join(transDir, session+".jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A sidechain DIRECTORY with content: os.Remove must fail on it without
	// failing the delete.
	side := filepath.Join(transDir, fmt.Sprintf("exp%d-worker-i2", id), "subagents")
	if err := os.MkdirAll(side, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(side, "agent-a.jsonl"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := m.CancelTask(id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id) == nil })
	if err := m.DeleteTask(id); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if _, err := os.Stat(filepath.Join(transDir, session+".jsonl")); !os.IsNotExist(err) {
		t.Errorf("transcript file survived DeleteTask (stat err %v)", err)
	}
	// The seeded-origin-goal planner also wrote a transcript? No — only
	// worker sessions do; the worker never ran. Nothing else to assert.
}

// The "planner" chat channel: the turn is journalled on the planner
// transcript (worker="planner", kind="user") and the hint lands on the live
// run's hint channel; without a live run it is refused with ErrNotLive.
func TestPlannerChatJournalsAndDeliversHint(t *testing.T) {
	ctx := context.Background()
	st := storetest.New()
	prov := &blockingProvider{release: make(chan struct{})}
	defer prov.Release()
	m, done := newTestManager(t, Options{
		NewProvider: func() (llm.Provider, error) { return prov, nil },
	}, map[string]store.GraphStore{"p": st})
	defer done()

	id, err := m.StartTask("p", "hint me", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id) != nil })

	if err := m.PlannerChat(id, "focus on the docs folder"); err != nil {
		t.Fatalf("PlannerChat: %v", err)
	}
	waitFor(t, 10*time.Second, func() bool {
		rows, err := st.TailActivity(ctx, id, 0, 0)
		if err != nil {
			return false
		}
		for _, r := range rows {
			if r.Worker == "planner" && r.Kind == "user" && strings.Contains(r.Summary, "focus on the docs folder") {
				return true
			}
		}
		return false
	})
	select {
	case ev := <-m.RunOf(id).hints:
		if ev.Text != "focus on the docs folder" {
			t.Errorf("hint text = %q", ev.Text)
		}
	default:
		t.Fatal("no hint delivered to the live run's planner channel")
	}

	// Empty hints are refused before anything else.
	if err := m.SendHint(id, ""); err == nil {
		t.Error("empty hint must error")
	}

	// After the run settles, every channel entry point is a conflict.
	if _, err := m.CancelTask(id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id) == nil })
	if err := m.PlannerChat(id, "late"); !errors.Is(err, ErrNotLive) {
		t.Errorf("PlannerChat after settle = %v, want ErrNotLive", err)
	}
	if err := m.SendHint(id, "late"); !errors.Is(err, ErrNotLive) {
		t.Errorf("SendHint after settle = %v, want ErrNotLive", err)
	}
}

// Every supervision delegate refuses a task with no live run.
func TestSupervisionRefusedWithoutLiveRun(t *testing.T) {
	m, done := newTestManager(t, Options{}, map[string]store.GraphStore{"p": storetest.New()})
	defer done()

	ctx := context.Background()
	if err := m.Steer(123, 7, "msg"); !errors.Is(err, ErrNotLive) {
		t.Errorf("Steer = %v, want ErrNotLive", err)
	}
	if err := m.Kill(123, 7); !errors.Is(err, ErrNotLive) {
		t.Errorf("Kill = %v, want ErrNotLive", err)
	}
	if err := m.PauseIntent(ctx, 123, 7); !errors.Is(err, ErrNotLive) {
		t.Errorf("PauseIntent = %v, want ErrNotLive", err)
	}
	if err := m.ResumeIntent(ctx, 123, 7); !errors.Is(err, ErrNotLive) {
		t.Errorf("ResumeIntent = %v, want ErrNotLive", err)
	}
	if err := m.SendWorkerMessage(ctx, 123, 7, "r", "msg"); !errors.Is(err, ErrNotLive) {
		t.Errorf("SendWorkerMessage = %v, want ErrNotLive", err)
	}
	if err := m.SendHint(123, "msg"); !errors.Is(err, ErrNotLive) {
		t.Errorf("SendHint = %v, want ErrNotLive", err)
	}
	if got := m.RunningIntents(123); got != nil {
		t.Errorf("RunningIntents = %v, want nil", got)
	}
}

// --- role-routing provider (chat steer_work test) ----------------------------

// roleRouterProvider routes model calls by the rendered system prompt: the
// engine's default worker prompt embeds "role key worker", the chat main prompt
// "main assistant"; everything else is the planner. Each role gets its own
// script; mainc is swappable so the test can script the chat turn AFTER the
// task (and its intent id) exist.
type roleRouterProvider struct {
	mu      sync.Mutex
	planner *scriptProvider
	worker  *scriptProvider
	mainc   *scriptProvider

	gate   chan struct{}
	parked chan struct{}
	once   sync.Once
}

func (p *roleRouterProvider) route(req llm.CompletionRequest) *scriptProvider {
	sys := strings.Join(req.System, "\n")
	switch {
	case strings.Contains(sys, "role key worker"):
		p.once.Do(func() { close(p.parked) })
		return p.worker
	case strings.Contains(sys, "main assistant"):
		return p.main()
	default:
		return p.planner
	}
}

func (p *roleRouterProvider) main() *scriptProvider {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.mainc
}

func (p *roleRouterProvider) setMain(sp *scriptProvider) {
	p.mu.Lock()
	p.mainc = sp
	p.mu.Unlock()
}

// parkWorker blocks worker calls until the gate opens (cancel-aware so a
// task cancel aborts promptly).
func (p *roleRouterProvider) parkWorker(ctx context.Context) error {
	select {
	case <-p.gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *roleRouterProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	inner := p.route(req)
	if inner == p.worker {
		return func(yield func(llm.StreamEvent, error) bool) {
			if err := p.parkWorker(ctx); err != nil {
				yield(llm.StreamEvent{}, err)
				return
			}
			for ev, err := range inner.Stream(ctx, req) {
				if !yield(ev, err) {
					return
				}
			}
		}
	}
	return inner.Stream(ctx, req)
}

func (p *roleRouterProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	inner := p.route(req)
	if inner == p.worker {
		if err := p.parkWorker(ctx); err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
	}
	return inner.Complete(ctx, req)
}

// ARTEX mainagent parity: with a live run, the main-chat session holds the
// supervision tools — a scripted steer_work call lands on the running intent
// (queued steering) and is journalled on the main transcript.
func TestChatSteerWorkOnLiveRun(t *testing.T) {
	ctx := context.Background()
	packsDir := t.TempDir()
	writePackFixture(t, packsDir, "chatpack", "")
	st := storetest.New()
	gate := make(chan struct{})
	defer close(gate)
	router := &roleRouterProvider{
		planner: &scriptProvider{turns: []scriptTurn{{text: "NOOP"}}},
		worker:  &scriptProvider{turns: []scriptTurn{{text: "parked work"}}},
		gate:    gate,
		parked:  make(chan struct{}),
	}
	m, done := newTestManager(t, Options{
		PacksDir: packsDir,
		Model:    "test-model",
		NewProvider: func() (llm.Provider, error) {
			return router, nil
		},
	}, map[string]store.GraphStore{"chatpack": st})
	defer done()

	task, err := st.CreateTask(ctx, "chatpack", "steerable via chat", "")
	if err != nil {
		t.Fatal(err)
	}
	id, err := m.StartTask("chatpack", task.Goal, task.Description, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	intentID, err := st.AddNode(ctx, id, "intent", map[string]any{"summary": "steerable intent"}, 0, "open", "planner")
	if err != nil {
		t.Fatal(err)
	}
	<-router.parked
	waitFor(t, 15*time.Second, func() bool {
		n, ok := st.Node(intentID)
		return ok && n.State == "running"
	})
	run := m.RunOf(id)
	if run == nil || run.ctl == nil || !run.ctl.Live() {
		t.Fatal("live run without a live Control handle")
	}

	// Script the chat turn now that the intent id exists.
	router.setMain(&scriptProvider{turns: []scriptTurn{
		{tool: "steer_work", input: fmt.Sprintf(`{"intent_id":%d,"message":"stop probing; read the config files"}`, intentID)},
		{text: "steered the worker."},
	}})

	if err := m.Chat(id, "steer the worker please"); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	waitFor(t, 20*time.Second, func() bool {
		rows, err := st.TailActivity(ctx, id, 0, 0)
		if err != nil {
			return false
		}
		var use, queued, reply bool
		for _, r := range rows {
			switch {
			case r.Worker == "main" && r.Kind == loop.EventToolUse && r.Tool == "steer_work":
				use = true
			case r.Worker == "main" && r.Kind == loop.EventToolResult && strings.Contains(r.Summary, "steering queued"):
				queued = true
			case r.Worker == "main" && r.Kind == "result" && strings.Contains(r.Summary, "steered the worker"):
				reply = true
			}
		}
		return use && queued && reply
	})
	_, _ = m.CancelTask(id)
}
