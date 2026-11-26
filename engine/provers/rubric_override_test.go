package provers

import (
	"context"
	"strings"
	"testing"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/pack"
)

// packVerifyRequest builds the VerifyRequest builtin.Run would build for one
// goal (rubric_override tests drive j.verify directly for verdict access).
func packVerifyRequest(goal engine.Node) pack.VerifyRequest {
	return pack.VerifyRequest{TaskID: 1, Goal: toPackNode(goal)}
}

// TestGoalPayloadRubricOverrides is the bug 5 / D5 regression: a goal
// payload "rubric" key overrides the pack's default judge rubric for THAT
// goal — the override text becomes the rubric section of the user message
// and its parsed criteria replace the default criteria index in the system
// prompt. (Pre-fix proof: the override never reached the prompt and the
// default rubric was judged instead.)
func TestGoalPayloadRubricOverrides(t *testing.T) {
	dir := writeRubric(t, testRubric)
	f := &fakeJudgeLLM{responses: []string{
		judgeVerdictJSON("pass", nil, `{"name":"Syllables","pass":true,"comment":"17"}`, "good"),
	}}
	p, err := NewJudge(judgeSpec(nil), WithProvider(f), WithPackDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	const override = `### Criterion: Syllables
- weight: 1
Count 17 syllables and nothing else.`
	goal := engine.Node{ID: 3, Kind: "goal", Payload: map[string]any{
		"criteria": "a good haiku",
		"rubric":   override,
	}}
	ev := []engine.Node{{ID: 9, Kind: "fact", Payload: map[string]any{"summary": "haiku written"}}}

	if _, _, err := p.Run(context.Background(), 1, goal, ev); err != nil {
		t.Fatal(err)
	}
	req := f.lastRequest()
	user := req.Messages[0].Content[0].Text
	sys := strings.Join(req.System, "\n")
	if !strings.Contains(user, "Count 17 syllables") {
		t.Errorf("goal payload rubric override missing from the judge user message; tail: %s", tail(user, 300))
	}
	if !strings.Contains(sys, "Syllables") {
		t.Errorf("override criteria missing from the judge system prompt; tail: %s", tail(sys, 300))
	}
	if strings.Contains(user, "C1. Correctness") || strings.Contains(sys, "C1. Correctness") {
		t.Error("pack default rubric leaked into an overridden goal's judge prompt")
	}
}

// TestGoalPayloadRubricEmptyFallsBack pins the fallback: an empty/blank
// payload rubric is not an override — the pack default is judged (an empty
// override must never produce a rubric-less judge).
func TestGoalPayloadRubricEmptyFallsBack(t *testing.T) {
	dir := writeRubric(t, testRubric)
	f := &fakeJudgeLLM{responses: []string{
		judgeVerdictJSON("pass", nil, `{"name":"C1. Correctness","pass":true,"comment":"ok"}`, "good"),
	}}
	p, err := NewJudge(judgeSpec(nil), WithProvider(f), WithPackDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	goal := engine.Node{ID: 3, Kind: "goal", Payload: map[string]any{
		"criteria": "a good haiku",
		"rubric":   "   ",
	}}
	ev := []engine.Node{{ID: 9, Kind: "fact", Payload: map[string]any{"summary": "haiku written"}}}

	if _, _, err := p.Run(context.Background(), 1, goal, ev); err != nil {
		t.Fatal(err)
	}
	user := f.lastRequest().Messages[0].Content[0].Text
	if !strings.Contains(user, "C1. Correctness") {
		t.Error("blank payload rubric should fall back to the pack default rubric")
	}
}

// TestGoalPayloadRubricScoringUsesOverrideCriteria pins the scoring side of
// D5: the weighted pass fraction (the authoritative score) is computed over
// the OVERRIDE criteria, not the pack defaults — otherwise an overriding
// goal's pass could be recomputed against criteria it was never judged on.
func TestGoalPayloadRubricScoringUsesOverrideCriteria(t *testing.T) {
	dir := writeRubric(t, testRubric)
	// The model reports only the override criterion.
	f := &fakeJudgeLLM{responses: []string{
		judgeVerdictJSON("pass", ptrFloat(1), `{"name":"Syllables","pass":true,"comment":"17"}`, "good"),
	}}
	p, err := NewJudge(judgeSpec(nil), WithProvider(f), WithPackDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	j := p.(*judgeProver)
	goal := engine.Node{ID: 3, Kind: "goal", Payload: map[string]any{
		"criteria": "a good haiku",
		"rubric": `### Criterion: Syllables
- weight: 1
Count 17 syllables.`,
	}}
	v, err := j.verify(context.Background(), packVerifyRequest(goal))
	if err != nil {
		t.Fatal(err)
	}
	if v.Result != pack.VerdictPass {
		t.Fatalf("verdict = %q, want pass", v.Result)
	}
	if frac, ok := v.Metrics["judge_score_weighted"]; !ok || frac != 1 {
		t.Errorf("judge_score_weighted = %v (ok=%v), want 1 computed over the override criterion", frac, ok)
	}
}
