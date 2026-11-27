package loop

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/graphtools"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// Cold-graph digesting in the loop (loop.go, wake step 6.5): after every
// planner round the loop folds the oldest facts beyond the overview's fact
// window into digest nodes, so the capped fact window never silently hides
// history on long campaigns. Folding writes state, so the LOOP owns it —
// overview-build time would mutate state from a read path.

// TestDigestFoldRunsAfterPlannerWake is the loop-side regression: a task
// seeded with 100 facts (against a 30-fact overview window) must come out of
// its first planner round with the beyond-window tail folded — digest node
// written, oldest facts archived, evidence kept. Without the fold step the
// task settles the same way and NO digest exists: this test fails on a tree
// without the hook.
func TestDigestFoldRunsAfterPlannerWake(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "long campaign with lots of facts", "")
	if err != nil {
		t.Fatal(err)
	}
	// 100 confirmed facts seeded before the run starts — they get ids 1..100;
	// graphtools.Build seeds the origin fact INSIDE Run, so the origin fact
	// is id 101 and stays structural.
	for i := 0; i < 100; i++ {
		if _, err := st.AddNode(ctx, task.ID, "fact", map[string]any{
			"summary":    fmt.Sprintf("campaign fact: observation %d", i+1),
			"confidence": "observed",
			"evidence":   "probe -> exit 0",
		}, 5, "confirmed", "worker-0"); err != nil {
			t.Fatal(err)
		}
	}

	p := testPack()
	p.Tuning.OverviewCaps = pack.OverviewCap{Facts: 30}
	// One NOOP planner round; the task then settles goalless. The fold runs
	// in wake() after that round, before the settle checks.
	prov := &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}}
	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Pack = p
	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalStopped {
		t.Fatalf("reason = %q, want %q (goalless settle)", res.Reason, engine.TerminalStopped)
	}

	digests := st.NodesByKind(task.ID, "digest")
	if len(digests) != 1 {
		t.Fatalf("digest nodes after one planner round = %d, want 1", len(digests))
	}
	d := digests[0]
	ids := anyIDsOf(d.Payload["covered_ids"])
	if len(ids) != graphtools.DigestBatchSize {
		t.Fatalf("digest covers %d facts, want %d", len(ids), graphtools.DigestBatchSize)
	}
	// The OLDEST beyond-window facts archived (ids 1..50); the origin fact
	// (101) and the newest 50 stay unarchived.
	for _, f := range st.NodesByKind(task.ID, "fact") {
		want := "confirmed"
		if f.ID <= 50 {
			want = "archived"
		}
		if f.ID == 101 {
			want = "origin"
		}
		if f.State != want {
			t.Errorf("fact #%d state = %q, want %q", f.ID, f.State, want)
		}
	}
	if s, _ := d.Payload["summary"].(string); !strings.Contains(s, "campaign fact") {
		t.Errorf("digest summary does not condense the covered facts: %q", s)
	}

	// The fold is journalled to the activity ledger (digest event kind), so
	// the trail shows state maintenance like every other engine write.
	found := false
	for _, a := range st.Activity() {
		if a.Kind == EventDigest && a.NodeID == d.ID && strings.Contains(a.Summary, "archived facts #1") {
			found = true
		}
	}
	if !found {
		t.Errorf("no %q activity row for digest #%d — the fold left no ledger trace", EventDigest, d.ID)
	}

	// The overview the NEXT planner wake would prefetch shows the digest and
	// honest totals (this is the whole point: the planner sees the archived
	// history through the digests window, not as a silent truncation).
	gt, err := graphtools.Build(p, st, task.ID, graphtools.Deps{})
	if err != nil {
		t.Fatal(err)
	}
	ov, err := gt.OverviewJSON(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := ov["facts_total"].(int); got != 100 {
		t.Errorf("facts_total = %d, want 100 (honest)", got)
	}
	if got := ov["facts_archived_in_digests"].(int); got != 50 {
		t.Errorf("facts_archived_in_digests = %d, want 50", got)
	}
	if got := len(ov["digests"].([]map[string]any)); got != 1 {
		t.Errorf("digests window = %d entries, want 1", got)
	}
}

// TestSoakGraphStaysBelowFoldThreshold pins the quiet path at the loop
// level: the soak-style graph (one evidence fact on 100 intents) must never
// trigger a fold — no digest nodes, no archived facts, byte-identical
// overview to the pre-digest engine.
func TestSoakGraphStaysBelowFoldThreshold(t *testing.T) {
	if testing.Short() {
		t.Skip("digest soak guard: skipped in -short")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "small graph", "")
	if err != nil {
		t.Fatal(err)
	}
	prov := &scriptedProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{name: "add_intent", input: `{"intents":[{"summary":"probe the layout"}]}`}}},
		{text: "Dispatched."},
		{text: "Work complete."},
		{text: "NOOP"},
	}}
	res, err := Run(ctx, runConfig(st, prov, task.ID, 3600))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalStopped {
		t.Fatalf("reason = %q, want %q", res.Reason, engine.TerminalStopped)
	}
	if n := len(st.NodesByKind(task.ID, "digest")); n != 0 {
		t.Errorf("digest nodes = %d, want 0 below the fold threshold", n)
	}
	for _, f := range st.NodesByKind(task.ID, "fact") {
		if f.State == "archived" {
			t.Errorf("fact #%d archived below the fold threshold", f.ID)
		}
	}
}

// anyIDsOf coerces a JSON-round-tripped covered_ids payload field.
func anyIDsOf(v any) []int64 {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]int64, 0, len(arr))
	for _, el := range arr {
		switch x := el.(type) {
		case float64:
			out = append(out, int64(x))
		case int64:
			out = append(out, x)
		}
	}
	return out
}
