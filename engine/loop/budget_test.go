package loop

// budget_test.go: the task-level token budget (pack tuning.budgetTokens) —
// graceful degradation, never death mid-write. The usage signature comes
// from roleUsageProvider (usage_test.go): planner calls 100/10, worker
// calls 2000/20, so a budget of 2100 is exceeded by the worker's FIRST
// call (120 planner + 2020 worker = 2140 spent) while the intent is
// running.

import (
	"context"
	"fmt"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
)

// userMessageRecorder records the user-message text of every call while
// delegating to the usage-stamping provider (so budget tests can assert on
// the planner wake message's budget line).
type userMessageRecorder struct {
	inner *roleUsageProvider

	mu   sync.Mutex
	user []string
}

func (p *userMessageRecorder) record(req llm.CompletionRequest) {
	var b strings.Builder
	for _, m := range req.Messages {
		if m.Role == llm.RoleUser {
			b.WriteString(m.Text())
			b.WriteString("\n---\n")
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.user = append(p.user, b.String())
}

func (p *userMessageRecorder) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	p.record(req)
	return p.inner.Stream(ctx, req)
}

func (p *userMessageRecorder) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.record(req)
	return p.inner.Complete(ctx, req)
}

func (p *userMessageRecorder) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.user...)
}

// budgetFixture seeds a task with one open intent (and optionally an open
// goal + evidence fact) and returns the store, task id, intent id, and a
// usage-stamping scripted provider whose planner/worker turns are
// caller-scripted.
func budgetFixture(t *testing.T, ctx context.Context, withGoal bool, turns []scriptTurn) (*storetest.Store, int64, int64, *roleUsageProvider) {
	t.Helper()
	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "spend against a budget", "")
	if err != nil {
		t.Fatal(err)
	}
	if withGoal {
		if _, err := st.AddNode(ctx, task.ID, "goal",
			map[string]any{"criteria": "the page is read"}, 0, "open", "origin"); err != nil {
			t.Fatal(err)
		}
		if _, err := st.AddNode(ctx, task.ID, "fact",
			map[string]any{"summary": "page fetched", "confidence": "observed", "evidence": "e"}, 5, "confirmed", "worker-0"); err != nil {
			t.Fatal(err)
		}
	}
	intentID := seedIntent(t, ctx, st, task.ID, "read the page")
	return st, task.ID, intentID, &roleUsageProvider{inner: &scriptedProvider{turns: turns}}
}

// Budget exceeded mid-run: the running intent settles naturally, no new
// claims happen after the flag, the planner gets one prove-or-wrap-up round
// (its wake message carries the BUDGET EXHAUSTED line and the stall floor
// is suspended), and the run settles with the distinct budget_exhausted
// reason plus a journal row stating spent vs limit.
func TestBudgetExhaustedSettlesGracefully(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st, taskID, intentID, prov := budgetFixture(t, ctx, true, []scriptTurn{
		{text: "NOOP"}, // seed round: the worker claims
		{text: "Budget spent; nothing provable."}, // prove-or-wrap-up round
	})
	rec := &userMessageRecorder{inner: prov}

	cfg := runConfig(st, rec, taskID, 3600)
	cfg.Tuning.BudgetTokens = 2100
	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalBudgetExhausted {
		t.Fatalf("reason = %q, want %q", res.Reason, engine.TerminalBudgetExhausted)
	}

	// Task status: stopped (policy end, not success, not failure).
	tsk, err := st.GetTask(ctx, cfg.TaskID)
	if err != nil || tsk.Status != "stopped" {
		t.Errorf("task status = %q (err %v), want stopped", tsk.Status, err)
	}

	// The running intent settled NATURALLY (done), and it is the only intent
	// — the barred pool never claimed anything else.
	intents, err := st.ListByKind(ctx, cfg.TaskID, "intent", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(intents) != 1 || intents[0].ID != intentID || intents[0].State != "done" {
		t.Fatalf("intents = %+v, want exactly #%d done (running work finished, no new claims)", intents, intentID)
	}

	// The planner wake carried the BUDGET EXHAUSTED line.
	user := rec.seen()
	foundBudgetLine := false
	for _, u := range user {
		if strings.Contains(u, "BUDGET EXHAUSTED") && strings.Contains(u, "no new intents") {
			foundBudgetLine = true
		}
		if strings.Contains(u, "STALLED") && strings.Contains(u, "MUST emit at least one intent") {
			t.Errorf("stall hard floor fired under an exhausted budget (must be suspended):\n%s", u)
		}
	}
	if !foundBudgetLine {
		t.Errorf("no BUDGET EXHAUSTED line in any planner wake; msgs:\n%s", strings.Join(user, "\n=====\n"))
	}

	// Journal row stating spent vs limit.
	rows, err := st.TailActivity(ctx, cfg.TaskID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	journaled := false
	for _, r := range rows {
		if strings.HasPrefix(r.Summary, "token budget exhausted: spent ") && strings.Contains(r.Summary, "of 2100 tokens") {
			journaled = true
		}
	}
	if !journaled {
		t.Errorf("no budget journal row; rows: %+v", rows)
	}
}

// Budget NOT hit: behavior is identical to today — a goalless task settles
// stopped with the normal reason and no budget artifacts.
func TestBudgetNotHitBehaviorIdentical(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st, taskID, _, rec := budgetFixture(t, ctx, false, []scriptTurn{{text: "NOOP"}})

	cfg := runConfig(st, rec, taskID, 3600)
	cfg.Tuning.BudgetTokens = 10_000_000
	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalStopped {
		t.Fatalf("reason = %q, want %q (budget untouched, normal settle)", res.Reason, engine.TerminalStopped)
	}
	tsk, err := st.GetTask(ctx, taskID)
	if err != nil || tsk.Status != "done" {
		t.Errorf("task status = %q (err %v), want done", tsk.Status, err)
	}
	// No budget journal row — the ledger only records an exhausted budget.
	rows, err := st.TailActivity(ctx, taskID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if strings.HasPrefix(r.Summary, "token budget exhausted") {
			t.Errorf("unexpected budget journal row on an unexhausted run: %q", r.Summary)
		}
	}
}

// Proving under exhaustion is allowed — spending on verification is the
// point: an already-provable goal settles goal_met (not budget_exhausted)
// when the planner proves it in its wrap-up round.
func TestBudgetExhaustedStillProvesGoal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "prove under budget", "")
	if err != nil {
		t.Fatal(err)
	}
	goalID, err := st.AddNode(ctx, task.ID, "goal",
		map[string]any{"criteria": "the page is read"}, 0, "open", "origin")
	if err != nil {
		t.Fatal(err)
	}
	factID, err := st.AddNode(ctx, task.ID, "fact",
		map[string]any{"summary": "page fetched", "confidence": "observed", "evidence": "e"}, 5, "confirmed", "worker-0")
	if err != nil {
		t.Fatal(err)
	}
	intentID := seedIntent(t, ctx, st, task.ID, "read the page")
	_ = intentID

	rec := &roleUsageProvider{inner: &scriptedProvider{turns: []scriptTurn{
		{text: "NOOP"}, // seed round: worker claims and spends past the budget
		{tools: []fakeToolUse{{
			name:  "prove_goal",
			input: fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d}`, goalID, factID),
		}}}, // wrap-up round: prove the already-provable goal
	}}}

	cfg := runConfig(st, rec, task.ID, 3600)
	cfg.Tuning.BudgetTokens = 2100
	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalGoalMet {
		t.Fatalf("reason = %q, want %q (proving under exhaustion is allowed)", res.Reason, engine.TerminalGoalMet)
	}
	if res.GoalsMet != 1 || res.GoalsTotal != 1 {
		t.Errorf("goals = %d/%d, want 1/1", res.GoalsMet, res.GoalsTotal)
	}
	tsk, err := st.GetTask(ctx, task.ID)
	if err != nil || tsk.Status != "done" {
		t.Errorf("task status = %q (err %v), want done", tsk.Status, err)
	}
}

var _ llm.Provider = (*roleUsageProvider)(nil) // compile-time shape pin
