package provers

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/pack"
)

// TestJudgeSpecModelBindsViaFactory is the bug 13 regression: an explicit
// spec.Model["model"] must actually carry the judge's calls — with
// WithProviderForModel installed, the judge is built on a provider produced
// by factory(specModel), not on the host provider. (Pre-fix the model id was
// advisory only: the single injected provider served every call and the
// declared model never bound.)
func TestJudgeSpecModelBindsViaFactory(t *testing.T) {
	dir := writeRubric(t, testRubric)
	host := &fakeJudgeLLM{}
	dedicated := &fakeJudgeLLM{responses: []string{
		judgeVerdictJSON("pass", nil, `{"name":"C1. Correctness","pass":true,"comment":"ok"}`, "good"),
	}}
	requested := ""
	reg, err := NewRegistry(
		[]pack.ProverSpec{judgeSpec(func(s *pack.ProverSpec) {
			s.Model = map[string]any{"model": "glm-judge-7b"}
		})},
		WithProvider(host),
		WithPackDir(dir),
		WithProviderForModel(func(model string) (llm.Provider, error) {
			requested = model
			return dedicated, nil
		}))
	if err != nil {
		t.Fatal(err)
	}
	if requested != "glm-judge-7b" {
		t.Fatalf("factory asked for model %q, want glm-judge-7b", requested)
	}

	goal := engine.Node{ID: 5, Kind: "goal", Payload: map[string]any{"criteria": "x"}}
	ev := []engine.Node{{ID: 3, Kind: "fact", Payload: map[string]any{"summary": "s"}}}
	if _, _, err := reg.Run(context.Background(), "quality", 1, goal, ev); err != nil {
		t.Fatal(err)
	}
	if dedicated.callCount() == 0 {
		t.Error("the judge's call never reached the factory-built provider for the declared model")
	}
	if host.callCount() != 0 {
		t.Errorf("the host provider received %d judge call(s); a bound judge model must not fall back to the host provider", host.callCount())
	}
}

// TestJudgeFactoryErrorFailsRegistry pins the strict-construction contract:
// a factory failure is a registry construction error (a pack never half-boots
// with a judge silently running on the wrong model).
func TestJudgeFactoryErrorFailsRegistry(t *testing.T) {
	dir := writeRubric(t, testRubric)
	boom := errors.New("no quota for glm-judge-7b")
	_, err := NewRegistry(
		[]pack.ProverSpec{judgeSpec(func(s *pack.ProverSpec) {
			s.Model = map[string]any{"model": "glm-judge-7b"}
		})},
		WithProvider(&fakeJudgeLLM{}),
		WithPackDir(dir),
		WithProviderForModel(func(model string) (llm.Provider, error) { return nil, boom }))
	// NewRegistry aggregates problems as strings, so match on the message.
	if err == nil || !strings.Contains(err.Error(), "no quota for glm-judge-7b") {
		t.Fatalf("registry error = %v, want the factory failure surfaced", err)
	}
}

// TestJudgeSpecModelAdvisoryWithoutFactory documents the no-factory path:
// without WithProviderForModel the injected provider serves the judge (the
// declared model stays advisory) — the loop's own provider keeps working.
func TestJudgeSpecModelAdvisoryWithoutFactory(t *testing.T) {
	dir := writeRubric(t, testRubric)
	host := &fakeJudgeLLM{responses: []string{
		judgeVerdictJSON("pass", nil, `{"name":"C1. Correctness","pass":true,"comment":"ok"}`, "good"),
	}}
	reg, err := NewRegistry(
		[]pack.ProverSpec{judgeSpec(func(s *pack.ProverSpec) {
			s.Model = map[string]any{"model": "glm-judge-7b"}
		})},
		WithProvider(host),
		WithPackDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	goal := engine.Node{ID: 5, Kind: "goal", Payload: map[string]any{"criteria": "x"}}
	if _, _, err := reg.Run(context.Background(), "quality", 1, goal, nil); err != nil {
		t.Fatal(err)
	}
	if host.callCount() != 1 {
		t.Errorf("host provider calls = %d, want 1 (advisory path unchanged)", host.callCount())
	}
}
