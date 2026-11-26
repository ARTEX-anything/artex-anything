package loop

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// TestSetTaskStatusStartFailureFailsRun is the bug 6 (start site) regression:
// when marking the task running fails at run start, Run must journal an
// error activity row and fail early — before any planner/worker session
// runs over a task whose status write is broken. (Pre-fix proof: Run logged
// the failure, planned a full round anyway, and returned nil.)
func TestSetTaskStatusStartFailureFailsRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	boom := errors.New("disk on fire")
	logs := &logCapture{}
	st := storetest.NewWithHooks(storetest.Hooks{
		SetTaskStatus: func(id int64, status string) error {
			if status == "running" {
				return boom
			}
			return nil
		},
	})
	task, err := st.CreateTask(ctx, "loop-test", "nothing to do", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := runConfig(st, &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}}, task.ID, 3600)
	cfg.Logf = logs.add

	_, err = Run(ctx, cfg)
	if !errors.Is(err, boom) {
		t.Fatalf("Run error = %v, want the SetTaskStatus failure surfaced", err)
	}
	if logs.count("planner round") != 0 {
		t.Error("the run planned a round despite the failed start status write")
	}
	errRow := false
	for _, r := range st.Activity() {
		if r.Kind == EventError && strings.Contains(r.Summary, "running") {
			errRow = true
		}
	}
	if !errRow {
		t.Error("no error activity row journalled for the failed start status write")
	}
}

// TestSetTaskStatusSettleFailureJournaled is the bug 6 (settle site)
// regression: a failed terminal status write must be journalled as an error
// row AND named on the settle line, while the run still settles with its
// real result (the work is done; failing the call would discard it).
// (Pre-fix proof: the failure vanished after a one-line log.)
func TestSetTaskStatusSettleFailureJournaled(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	boom := errors.New("disk on fire")
	logs := &logCapture{}
	st := storetest.NewWithHooks(storetest.Hooks{
		SetTaskStatus: func(id int64, status string) error {
			if status == "done" {
				return boom
			}
			return nil
		},
	})
	task, err := st.CreateTask(ctx, "loop-test", "nothing to do", "")
	if err != nil {
		t.Fatal(err)
	}
	cfg := runConfig(st, &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}}, task.ID, 3600)
	cfg.Logf = logs.add

	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalStopped {
		t.Errorf("reason = %q, want %q (the run itself still settles)", res.Reason, engine.TerminalStopped)
	}
	errRow := false
	for _, r := range st.Activity() {
		if r.Kind == EventError && strings.Contains(r.Summary, "done") {
			errRow = true
		}
	}
	if !errRow {
		t.Error("no error activity row journalled for the failed settle status write")
	}
	if logs.count("disk on fire") == 0 {
		t.Error("settle line never mentions the failed status write")
	}
}

// TestProverSkipWarningRowIsPersisted is the bug 11 regression: filtering a
// pack's manual/scheduled/custom prover specs must leave a persistent
// task-level warning (activity row of kind "warning" naming the prover) and
// a settle-line mention, so a pack relying on manual approval can see why
// its goals can never auto-prove. (Pre-fix proof: the skip was a log line
// only — no warning row, no settle mention.)
func TestProverSkipWarningRowIsPersisted(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	logs := &logCapture{}
	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "nothing to do", "")
	if err != nil {
		t.Fatal(err)
	}
	p := testPack()
	p.Provers = []pack.ProverSpec{
		{Name: "human-signoff", Kind: "manual", Approvers: []string{"main"}},
		{Name: "nightly", Kind: "scheduled"},
	}

	cfg := runConfig(st, &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}}, task.ID, 3600)
	cfg.Pack = p
	cfg.Logf = logs.add

	if _, err := Run(ctx, cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, name := range []string{"human-signoff", "nightly"} {
		found := false
		for _, r := range st.Activity() {
			if r.Kind == EventWarning && strings.Contains(r.Summary, name) {
				found = true
			}
		}
		if !found {
			t.Errorf("no warning activity row naming the skipped prover %q", name)
		}
	}
	if logs.count("provers skipped: human-signoff (manual), nightly (scheduled)") == 0 {
		t.Error("settle line does not mention the skipped provers")
	}
}
