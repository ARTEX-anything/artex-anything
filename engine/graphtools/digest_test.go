package graphtools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// Cold-graph digesting (digest.go): deterministic fold of the facts beyond
// the overview's fact window into digest nodes, the expand_digest read, and
// the bounded-overview guarantee the fold preserves.

// digestTestPack returns the base pack with a 30-fact overview window (the
// wave-2 brief's threshold example: fold once facts exceed 30 + batch).
func digestTestPack() *pack.Pack {
	p := testPack()
	p.Tuning.OverviewCaps = pack.OverviewCap{OpenIntents: 5, RecentDone: 5, Facts: 30, Findings: 5}
	return p
}

// seedFacts adds n confirmed facts with distinct, greppable summaries and
// evidence, newest last (ids ascend).
func seedFacts(t *testing.T, st *storetest.Store, taskID int64, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		_, err := st.AddNode(context.Background(), taskID, "fact", map[string]any{
			"summary":    fmt.Sprintf("fact summary line %d of %d", i+1, n),
			"confidence": "observed",
			"evidence":   fmt.Sprintf("cmd --probe-%d -> exit 0", i+1),
		}, defaultPriority, stateConfirmed, "worker-0")
		if err != nil {
			t.Fatalf("seeding fact %d: %v", i+1, err)
		}
	}
}

// countFactStates returns how many of the task's facts carry the given state.
func countFactStates(st *storetest.Store, taskID int64, state string) int {
	n := 0
	for _, f := range st.NodesByKind(taskID, "fact") {
		if f.State == state {
			n++
		}
	}
	return n
}

// mustNode fetches one node from the store, failing the test when absent.
func mustNode(t *testing.T, st *storetest.Store, id int64) engine.Node {
	t.Helper()
	n, ok := st.Node(id)
	if !ok {
		t.Fatalf("node #%d not found", id)
	}
	return n
}

// payloadInt reads a numeric payload field that survived a JSON round-trip
// (int, int64, or float64).
func payloadInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return -1
}

// TestDigestFoldArchivesBeyondWindow is the wave-2 core regression: 100
// confirmed facts against caps.facts=30 fold the oldest facts beyond the
// window into digests (state archived, evidence kept), the overview lists
// the digest with an honest total, and the newest facts stay untouched.
// Before the fold step existed, everything past the 30-fact window was
// simply invisible — this test fails on a tree without digest.go.
func TestDigestFoldArchivesBeyondWindow(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, digestTestPack(), st, Deps{})
	ctx := context.Background()
	seedFacts(t, st, testTaskID, 100)

	// Fold step 1: the oldest 50 beyond-window facts fold into one digest.
	fold, err := g.FoldColdFacts(ctx, 7)
	if err != nil {
		t.Fatalf("FoldColdFacts: %v", err)
	}
	if fold.DigestID == 0 || fold.Folded != DigestBatchSize {
		t.Fatalf("fold = %+v, want a digest covering %d facts", fold, DigestBatchSize)
	}

	d := mustNode(t, st, fold.DigestID)
	if d.Kind != "digest" || d.State != stateConfirmed || d.Origin != originDigest {
		t.Errorf("digest node kind/state/origin = %q/%q/%q, want digest/confirmed/engine", d.Kind, d.State, d.Origin)
	}
	if got := payloadInt(d.Payload["created_round"]); got != 7 {
		t.Errorf("created_round = %v, want 7", d.Payload["created_round"])
	}
	ids := anyIDs(d.Payload["covered_ids"])
	if len(ids) != DigestBatchSize {
		t.Fatalf("covered_ids = %d entries, want %d", len(ids), DigestBatchSize)
	}
	// The batch is the OLDEST beyond-window facts: ids 2..51 (id 1 is the
	// origin fact, seeded by Build — never folded, never archived).
	if ids[0] != 2 || ids[len(ids)-1] != 51 {
		t.Errorf("covered range = #%d..#%d, want #2..#51 (oldest beyond-window facts; origin fact excluded)", ids[0], ids[len(ids)-1])
	}
	if payloadInt(d.Payload["covered_from"]) != 2 || payloadInt(d.Payload["covered_to"]) != 51 {
		t.Errorf("covered_from/to = %v/%v, want 2/51", d.Payload["covered_from"], d.Payload["covered_to"])
	}
	// Every covered fact is archived (not deleted) and covered by a covers edge.
	for _, f := range st.NodesByKind(testTaskID, "fact") {
		want := stateConfirmed
		if f.ID <= 51 {
			want = stateArchived
		}
		if f.ID == 1 {
			want = stateOrigin
		}
		if f.State != want {
			t.Errorf("fact #%d state = %q, want %q", f.ID, f.State, want)
		}
	}
	if n := countFactStates(st, testTaskID, stateArchived); n != DigestBatchSize {
		t.Errorf("archived facts = %d, want %d", n, DigestBatchSize)
	}
	covers := 0
	for _, e := range st.Edges() {
		if e.Rel == relCovers && e.From == fold.DigestID {
			covers++
		}
	}
	if covers != DigestBatchSize {
		t.Errorf("covers edges from digest = %d, want %d", covers, DigestBatchSize)
	}
	if !strings.Contains(d.Payload["summary"].(string), "#2: fact summary line 1 of 100") {
		t.Errorf("digest summary is not the deterministic condensed list: %q", d.Payload["summary"])
	}

	// Fold step 2: the remaining 20 beyond-window facts fold too.
	fold2, err := g.FoldColdFacts(ctx, 8)
	if err != nil {
		t.Fatalf("second FoldColdFacts: %v", err)
	}
	if fold2.DigestID == 0 || fold2.Folded != 20 {
		t.Fatalf("second fold = %+v, want the remaining 20 beyond-window facts", fold2)
	}
	// Fold step 3: converged — the beyond-window tail is fully digested.
	fold3, err := g.FoldColdFacts(ctx, 9)
	if err != nil {
		t.Fatalf("third FoldColdFacts: %v", err)
	}
	if fold3.Folded != 0 || fold3.DigestID != 0 {
		t.Errorf("third fold = %+v, want a no-op once the cold tail is digested", fold3)
	}

	// Overview: honest totals, digest listed, window intact.
	ov, err := g.OverviewJSON(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := ov["facts_total"].(int); got != 100 {
		t.Errorf("facts_total = %d, want 100 (archived facts still exist as evidence)", got)
	}
	if got := ov["facts_archived_in_digests"].(int); got != 70 {
		t.Errorf("facts_archived_in_digests = %d, want 70", got)
	}
	digests := ov["digests"].([]map[string]any)
	if len(digests) != 2 || digests[len(digests)-1]["id"].(int64) != fold.DigestID {
		t.Fatalf("digests window = %+v, want both digests, newest first", digests)
	}
	if got := payloadInt(digests[0]["covered_count"]); got != 20 {
		t.Errorf("newest digest covered_count = %d, want 20", got)
	}
	recent := ov["recent_facts"].([]map[string]any)
	if len(recent) != 30 {
		t.Fatalf("recent_facts = %d entries, want the full 30-fact window", len(recent))
	}
	// The window is the newest UNfolded facts (#72..#101), none archived.
	for _, item := range recent {
		id := item["id"].(int64)
		if id <= 71 {
			t.Errorf("recent_facts lists #%d; the window must hold the newest unfolded facts (#72..#101)", id)
		}
		if mustNode(t, st, id).State == stateArchived {
			t.Errorf("recent_facts lists archived fact #%d", id)
		}
	}
}

// TestDigestNoFoldBelowThreshold pins the quiet path: at or below
// window + batch, folding is a no-op and the overview is exactly what the
// pre-digest engine produced (no digest nodes, no archived facts).
func TestDigestNoFoldBelowThreshold(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, digestTestPack(), st, Deps{})
	ctx := context.Background()
	seedFacts(t, st, testTaskID, 30+DigestBatchSize) // exactly at the threshold

	fold, err := g.FoldColdFacts(ctx, 1)
	if err != nil {
		t.Fatalf("FoldColdFacts: %v", err)
	}
	if fold.Folded != 0 || fold.DigestID != 0 {
		t.Fatalf("fold at the threshold = %+v, want a no-op", fold)
	}
	if n := len(st.NodesByKind(testTaskID, "digest")); n != 0 {
		t.Errorf("digest nodes = %d, want 0 below the threshold", n)
	}
	if n := countFactStates(st, testTaskID, stateArchived); n != 0 {
		t.Errorf("archived facts = %d, want 0 below the threshold", n)
	}
	ov, err := g.OverviewJSON(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := ov["facts_total"].(int); got != 80 {
		t.Errorf("facts_total = %d, want 80", got)
	}
	if got := ov["facts_archived_in_digests"].(int); got != 0 {
		t.Errorf("facts_archived_in_digests = %d, want 0", got)
	}
	if got := len(ov["digests"].([]map[string]any)); got != 0 {
		t.Errorf("digests window = %d entries, want 0", got)
	}
	if got := len(ov["recent_facts"].([]map[string]any)); got != 30 {
		t.Errorf("recent_facts = %d entries, want 30", got)
	}
}

// TestExpandDigestReturnsCoveredFacts covers the restore path: expand_digest
// returns every covered fact verbatim (id, summary, evidence), archived
// facts drop out of list_facts windows, and node_detail still serves them —
// evidence integrity survives the fold.
func TestExpandDigestReturnsCoveredFacts(t *testing.T) {
	p := digestTestPack()
	p.Roles[0].Tools = append(p.Roles[0].Tools, "expand_digest")
	st := newTestStore(t)
	g := mustBuild(t, p, st, Deps{})
	ctx := context.Background()
	seedFacts(t, st, testTaskID, 100)

	fold, err := g.FoldColdFacts(ctx, 1)
	if err != nil {
		t.Fatalf("FoldColdFacts: %v", err)
	}

	tool := toolByName(t, g.PlannerTools(), "expand_digest")
	res := callTool(t, tool, fmt.Sprintf(`{"digest_id":%d}`, fold.DigestID))
	if res.IsError {
		t.Fatalf("expand_digest errored: %s", res.Flatten())
	}
	var out struct {
		Summary      string `json:"summary"`
		CoveredCount int    `json:"covered_count"`
		Facts        []struct {
			ID         int64  `json:"id"`
			State      string `json:"state"`
			Summary    string `json:"summary"`
			Evidence   string `json:"evidence"`
			Confidence string `json:"confidence"`
		} `json:"facts"`
	}
	if err := json.Unmarshal([]byte(res.Flatten()), &out); err != nil {
		t.Fatalf("expand_digest result is not JSON: %v (%s)", err, res.Flatten())
	}
	if out.CoveredCount != DigestBatchSize || len(out.Facts) != DigestBatchSize {
		t.Fatalf("covered_count=%d facts=%d, want %d each", out.CoveredCount, len(out.Facts), DigestBatchSize)
	}
	// Verbatim: the first and last covered facts' summaries and evidence pointers.
	if out.Facts[0].ID != 2 || !strings.Contains(out.Facts[0].Summary, "fact summary line 1 of 100") || !strings.Contains(out.Facts[0].Evidence, "cmd --probe-1") {
		t.Errorf("first covered fact = %+v, want fact #2 verbatim", out.Facts[0])
	}
	if out.Facts[len(out.Facts)-1].ID != 51 || !strings.Contains(out.Facts[len(out.Facts)-1].Evidence, "cmd --probe-50") {
		t.Errorf("last covered fact = %+v, want fact #51 verbatim", out.Facts[len(out.Facts)-1])
	}
	if out.Facts[0].State != stateArchived || out.Facts[0].Confidence != "observed" {
		t.Errorf("covered fact state/confidence = %q/%q, want archived/observed", out.Facts[0].State, out.Facts[0].Confidence)
	}

	// Error paths: unknown id and a non-digest node both report honestly.
	if res := callTool(t, tool, `{"digest_id":99999}`); !res.IsError {
		t.Errorf("expand_digest on an unknown id should error, got: %s", res.Flatten())
	}
	if res := callTool(t, tool, `{"digest_id":2}`); !res.IsError {
		t.Errorf("expand_digest on a fact node should error, got: %s", res.Flatten())
	}

	// list_facts windows exclude archived facts…
	lf := callTool(t, toolByName(t, g.PlannerTools(), "list_facts"), `{"limit":200}`)
	if strings.Contains(lf.Flatten(), "fact summary line 1 of 100") {
		t.Errorf("list_facts leaked an archived fact:\n%s", lf.Flatten())
	}
	// …while node_detail on an archived fact still returns its full payload.
	nd := callTool(t, toolByName(t, g.PlannerTools(), "node_detail"), `{"id":2}`)
	if !strings.Contains(nd.Flatten(), "fact summary line 1 of 100") || !strings.Contains(nd.Flatten(), "cmd --probe-1") {
		t.Errorf("node_detail lost the archived fact's evidence: %s", nd.Flatten())
	}
}

// TestOverviewBoundedWithDigests extends the soak's O(1)-wake claim to the
// data side: 500 facts digested into digests leave the overview payload
// BOUNDED — the digest window caps at caps.digests entries, the fact window
// at caps.facts, regardless of how much history folded away.
func TestOverviewBoundedWithDigests(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, digestTestPack(), st, Deps{})
	ctx := context.Background()
	seedFacts(t, st, testTaskID, 500)

	// Converge the cold tail (470 facts beyond the window = 9 batches of 50
	// plus one of 20).
	for i := 0; i < 15; i++ {
		fold, err := g.FoldColdFacts(ctx, int64(i+1))
		if err != nil {
			t.Fatalf("FoldColdFacts: %v", err)
		}
		if fold.Folded == 0 {
			break
		}
	}
	if n := countFactStates(st, testTaskID, stateArchived); n != 470 {
		t.Fatalf("archived facts = %d, want 470 (500 minus the 30-fact window)", n)
	}

	ov, err := g.OverviewJSON(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(ov)
	if err != nil {
		t.Fatal(err)
	}
	// The digest summaries are previews (DigestPreviewRunes), the fact
	// window is capped — the payload must not carry the folded history.
	const overviewBoundBytes = 12 * 1024
	if len(b) > overviewBoundBytes {
		t.Errorf("overview payload with 500 facts + digests = %dB, want < %dB — the fold did not bound the planner's view", len(b), overviewBoundBytes)
	}
	if got := len(ov["recent_facts"].([]map[string]any)); got != 30 {
		t.Errorf("recent_facts = %d entries, want the 30-fact window", got)
	}
	if got := len(ov["digests"].([]map[string]any)); got != 10 || got > DigestsWindowCap {
		t.Errorf("digests window = %d entries, want the 10 digests (470 facts / 50 per digest)", got)
	}
	if got := ov["digests_total"].(int); got != 10 {
		t.Errorf("digests_total = %d, want 10", got)
	}
	if got := ov["facts_total"].(int); got != 500 {
		t.Errorf("facts_total = %d, want 500 (honest: archived facts still exist)", got)
	}
}

// Regression (repo-audit finding #295): lineage-critical Link writes were
// silently discarded (`_ =`). They must surface through deps.Warn so a
// broken provenance chain is visible.
func TestLinkFailureWarns(t *testing.T) {
	st := newTestStore(t)
	var warns []string
	g := mustBuild(t, testPack(), st, Deps{Warn: func(f string, a ...any) {
		warns = append(warns, f)
	}})
	// A wrapped store whose Link always fails.
	g.st = &failingLinkStore{GraphStore: st}
	ctx := context.Background()
	g.linkOrWarn(ctx, 1, relYields, 2)
	if len(warns) == 0 {
		t.Fatal("Link failure did not warn")
	}
	// deps.Warn is format+args; the raw format string is what the sink sees.
	if !strings.Contains(warns[0], "link %s %d") {
		t.Errorf("warn = %q, want the link failure format", warns[0])
	}
}

type failingLinkStore struct {
	store.GraphStore
}

func (s *failingLinkStore) Link(_ context.Context, taskID int64, from int64, rel string, to int64) error {
	return fmt.Errorf("synthetic link failure")
}
