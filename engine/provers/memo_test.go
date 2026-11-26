package provers

import (
	"context"
	"testing"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/pack"
)

// TestMemoizeJudgeSameEvidenceOneCall is the bug 1 / D4 regression: the
// memo wrapper keyed (prover, goal id, sha256(sorted evidence ids)) must
// collapse a re-prove with an IDENTICAL evidence set to zero provider calls,
// while any evidence growth produces a new key and a fresh judge call.
// (Pre-fix proof, against the plain registry: identical evidence ran the
// judge twice — 2 provider calls.)
func TestMemoizeJudgeSameEvidenceOneCall(t *testing.T) {
	dir := writeRubric(t, testRubric)
	f := &fakeJudgeLLM{responses: []string{
		judgeVerdictJSON("pass", nil, `{"name":"C1. Correctness","pass":true,"comment":"ok"}`, "good"),
	}}
	reg, err := NewRegistry([]pack.ProverSpec{judgeSpec(nil)}, WithProvider(f), WithPackDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	memo := Memoize(reg)

	goal := engine.Node{ID: 7, Kind: "goal", Payload: map[string]any{"criteria": "be good"}}
	ev := []engine.Node{{ID: 1, Kind: "fact", Payload: map[string]any{"summary": "done"}}}

	ctx := context.Background()
	passed1, sum1, err := memo.Run(ctx, "quality", 1, goal, ev)
	if err != nil {
		t.Fatal(err)
	}
	if !passed1 {
		t.Fatalf("first judge run should pass, got %q", sum1)
	}
	if got := f.callCount(); got != 1 {
		t.Fatalf("provider calls after first prove = %d, want 1", got)
	}

	// Identical evidence set → cached verdict, zero model calls.
	passed2, sum2, err := memo.Run(ctx, "quality", 1, goal, ev)
	if err != nil {
		t.Fatal(err)
	}
	if !passed2 || sum2 != sum1 {
		t.Errorf("cached verdict drifted: passed=%v summary=%q (first: %q)", passed2, sum2, sum1)
	}
	if got := f.callCount(); got != 1 {
		t.Errorf("identical-evidence re-prove made %d provider call(s), want 0 new (total 1)", got-1)
	}

	// Evidence growth (any new node id) → new key → fresh judge call.
	grown := append(append([]engine.Node{}, ev...),
		engine.Node{ID: 2, Kind: "finding", Payload: map[string]any{"title": "more"}})
	if _, _, err := memo.Run(ctx, "quality", 1, goal, grown); err != nil {
		t.Fatal(err)
	}
	if got := f.callCount(); got != 2 {
		t.Errorf("provider calls after evidence growth = %d, want 2 (re-judged)", got)
	}

	// Evidence ORDER does not change the key: same set, shuffled → cached.
	shuffled := []engine.Node{grown[1], grown[0]}
	if _, _, err := memo.Run(ctx, "quality", 1, goal, shuffled); err != nil {
		t.Fatal(err)
	}
	if got := f.callCount(); got != 2 {
		t.Errorf("provider calls after reordered identical evidence = %d, want 2 (cached)", got)
	}
}

// TestMemoizeRunnerView pins the Runner(name) path (the structural
// graphtools.ProverRunner view) onto the same memo.
func TestMemoizeRunnerView(t *testing.T) {
	dir := writeRubric(t, testRubric)
	f := &fakeJudgeLLM{responses: []string{
		judgeVerdictJSON("fail", nil, `{"name":"C1. Correctness","pass":false,"comment":"no"}`, "bad"),
	}}
	reg, err := NewRegistry([]pack.ProverSpec{judgeSpec(nil)}, WithProvider(f), WithPackDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	memo := Memoize(reg)
	p, err := memo.Runner("quality")
	if err != nil {
		t.Fatal(err)
	}
	if p.Spec().Name != "quality" {
		t.Errorf("Spec().Name = %q, want quality", p.Spec().Name)
	}
	goal := engine.Node{ID: 5, Kind: "goal", Payload: map[string]any{"criteria": "x"}}
	ev := []engine.Node{{ID: 3, Kind: "fact", Payload: map[string]any{"summary": "s"}}}
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if _, _, err := p.Run(ctx, 1, goal, ev); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.callCount(); got != 1 {
		t.Errorf("Runner-view provider calls = %d, want 1 (second run cached)", got)
	}
}

// TestMemoizeDoesNotCacheErrors pins the error path: a prover that could not
// run (infrastructure failure) is retried — errors are never cached, or a
// transient failure would be frozen as the goal's verdict for the whole run.
func TestMemoizeDoesNotCacheErrors(t *testing.T) {
	dir := writeRubric(t, testRubric)
	reg, err := NewRegistry([]pack.ProverSpec{judgeSpec(nil)}, WithProvider(&fakeJudgeLLM{}), WithPackDir(dir))
	if err != nil {
		t.Fatal(err)
	}
	memo := Memoize(reg)
	goal := engine.Node{ID: 5, Kind: "goal", Payload: map[string]any{"criteria": "x"}}
	ctx := context.Background()
	if _, _, err := memo.Run(ctx, "missing-prover", 1, goal, nil); err == nil {
		t.Fatal("unknown prover should error")
	}
	if _, _, err := memo.Run(ctx, "missing-prover", 1, goal, nil); err == nil {
		t.Fatal("unknown prover should still error on the retry (error was cached)")
	}
}
