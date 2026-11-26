package loop

import (
	"context"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine/provers"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// perGoalJudgeSpy captures every judge call's (goal criteria, user prompt,
// system prompt) so the two-goal rubric override test can assert per-goal
// prompt content. Judge calls are recognized by the boundary segment, and
// the goal is identified by its criteria text inside the user message.
type perGoalJudgeSpy struct {
	inner   *scriptedProvider
	verdict string

	mu    sync.Mutex
	calls []judgeCall
}

type judgeCall struct {
	sys, user string
}

func (p *perGoalJudgeSpy) isJudge(req llm.CompletionRequest) bool {
	return strings.Contains(strings.Join(req.System, "\n"), provers.JudgeInputBoundary)
}

func (p *perGoalJudgeSpy) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if p.isJudge(req) {
		user := ""
		if len(req.Messages) > 0 && len(req.Messages[0].Content) > 0 {
			user = req.Messages[0].Content[0].Text
		}
		p.mu.Lock()
		p.calls = append(p.calls, judgeCall{sys: strings.Join(req.System, "\n"), user: user})
		p.mu.Unlock()
		return llm.Message{Role: llm.RoleAssistant,
			Content: []llm.ContentBlock{llm.TextBlock(p.verdict)}}, "end_turn", llm.Usage{}, nil
	}
	return p.inner.Complete(ctx, req)
}

func (p *perGoalJudgeSpy) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return p.inner.Stream(ctx, req)
}

// TestGoalPayloadRubricOverridePerGoal is the bug 5 / D5 regression at the
// loop level: two goals, one carrying a payload `rubric` override — the
// judge prompt for THAT goal contains the override text, the prompt for the
// other goal contains the pack default rubric.
func TestGoalPayloadRubricOverridePerGoal(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	packDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(packDir, "policies"), 0o755); err != nil {
		t.Fatal(err)
	}
	defaultRubric := `### Criterion: Default-Criterion
- weight: 1
Judge against the pack default.`
	if err := os.WriteFile(filepath.Join(packDir, "policies", "rubric.md"), []byte(defaultRubric), 0o644); err != nil {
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
	task, err := st.CreateTask(ctx, "judge-test", "two goals", "")
	if err != nil {
		t.Fatal(err)
	}
	const override = "### Criterion: Per-Goal-Criterion\n- weight: 1\nGrade ONLY the haiku syllable count."
	goalOverride, err := st.AddNode(ctx, task.ID, "goal", map[string]any{
		"criteria": "CRITERIA-MARKER-OVERRIDE-GOAL", "rubric": override,
	}, 0, "open", "origin")
	if err != nil {
		t.Fatal(err)
	}
	goalDefault, err := st.AddNode(ctx, task.ID, "goal", map[string]any{
		"criteria": "CRITERIA-MARKER-DEFAULT-GOAL",
	}, 0, "open", "origin")
	if err != nil {
		t.Fatal(err)
	}
	factOv, err := st.AddNode(ctx, task.ID, "fact", map[string]any{"summary": "haiku evidence"}, 0, "confirmed", "worker-0")
	if err != nil {
		t.Fatal(err)
	}
	factDef, err := st.AddNode(ctx, task.ID, "fact", map[string]any{"summary": "default evidence"}, 0, "confirmed", "worker-0")
	if err != nil {
		t.Fatal(err)
	}

	verdict := `{"decision":"pass","score":1,"criteria":[{"name":"Per-Goal-Criterion","pass":true,"comment":"ok"},{"name":"Default-Criterion","pass":true,"comment":"ok"}],"summary":"met"}`
	inner := &scriptedProvider{turns: []scriptTurn{
		// One prove_goal call per goal; the memo re-judges because the
		// evidence sets differ per goal.
		{tools: []fakeToolUse{{name: "prove_goal",
			input: fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d}`, goalOverride, factOv)}}},
		{tools: []fakeToolUse{{name: "prove_goal",
			input: fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d}`, goalDefault, factDef)}}},
		{text: "Both goals verified."},
	}}
	spy := &perGoalJudgeSpy{inner: inner, verdict: verdict}

	cfg := runConfig(st, spy, task.ID, 3600)
	cfg.Pack = p
	cfg.PackDir = packDir

	if _, err := Run(ctx, cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}

	spy.mu.Lock()
	calls := append([]judgeCall{}, spy.calls...)
	spy.mu.Unlock()
	if len(calls) < 2 {
		t.Fatalf("judge calls = %d, want at least 2 (one per goal)", len(calls))
	}
	var overrideCall, defaultCall *judgeCall
	for i := range calls {
		if strings.Contains(calls[i].user, "CRITERIA-MARKER-OVERRIDE-GOAL") {
			overrideCall = &calls[i]
		}
		if strings.Contains(calls[i].user, "CRITERIA-MARKER-DEFAULT-GOAL") {
			defaultCall = &calls[i]
		}
	}
	if overrideCall == nil || defaultCall == nil {
		t.Fatalf("both goals must be judged; override goal seen=%v default goal seen=%v",
			overrideCall != nil, defaultCall != nil)
	}
	if !strings.Contains(overrideCall.user, "Grade ONLY the haiku syllable count.") ||
		!strings.Contains(overrideCall.sys, "Per-Goal-Criterion") {
		t.Errorf("overridden goal's judge prompt missing the payload rubric\nsys: %s", tailOf(overrideCall.sys, 300))
	}
	if strings.Contains(overrideCall.user, "Judge against the pack default.") {
		t.Error("pack default rubric leaked into the overridden goal's judge prompt")
	}
	if !strings.Contains(defaultCall.user, "Judge against the pack default.") ||
		!strings.Contains(defaultCall.sys, "Default-Criterion") {
		t.Errorf("default goal's judge prompt missing the pack default rubric\nsys: %s", tailOf(defaultCall.sys, 300))
	}
}

func tailOf(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}
