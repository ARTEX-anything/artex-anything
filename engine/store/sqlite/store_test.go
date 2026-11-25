package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	sqlite3 "modernc.org/sqlite"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/pack"
)

// testPack declares four entity types covering every dedup mode:
//
//	host      — hard identity, single-field dedupKey
//	service   — hard identity, composite dedupKey
//	segment   — soft identity (advisory dedup only, no unique index)
//	note      — no dedupKey at all (always inserts)
func testPack() *pack.Pack {
	return &pack.Pack{
		Name:    "test-pack",
		Version: "0.1.0",
		Domain: pack.DomainSpec{
			Entities: []pack.EntityType{
				{Name: "host", DedupKey: []string{"hostname"}},
				{Name: "service", DedupKey: []string{"host", "port"}},
				{Name: "segment", DedupKey: []string{"label"}, SoftIdentity: true},
				{Name: "note"},
			},
		},
	}
}

func newTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "test.db"), testPack())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	store := s.(*Store)
	t.Cleanup(func() { store.Close() })
	return store
}

func mustTask(t *testing.T, st *Store) int64 {
	t.Helper()
	task, err := st.CreateTask(context.Background(), "test-pack", "goal", "desc")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return task.ID
}

// --- Tasks -------------------------------------------------------------

func TestTasks(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	task, err := st.CreateTask(ctx, "test-pack", "pwn the box", "desc")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if task.Status != "open" || task.Pack != "test-pack" || task.Goal != "pwn the box" {
		t.Fatalf("unexpected task: %+v", task)
	}
	if task.CreatedAt.IsZero() {
		t.Fatal("CreatedAt must be set")
	}
	got, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatalf("GetTask: %v", err)
	}
	if got.ID != task.ID || got.Status != "open" {
		t.Fatalf("roundtrip mismatch: %+v vs %+v", got, task)
	}
	if err := st.SetTaskStatus(ctx, task.ID, "running"); err != nil {
		t.Fatalf("SetTaskStatus: %v", err)
	}
	got, _ = st.GetTask(ctx, task.ID)
	if got.Status != "running" {
		t.Fatalf("status = %q, want running", got.Status)
	}
	if _, err := st.GetTask(ctx, 99999); err == nil {
		t.Fatal("GetTask(missing) must error")
	}
	if err := st.SetTaskStatus(ctx, 99999, "done"); err == nil {
		t.Fatal("SetTaskStatus(missing) must error")
	}
}

// --- Nodes -------------------------------------------------------------

func TestNodes(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	taskID := mustTask(t, st)

	id, err := st.AddNode(ctx, taskID, "intent", map[string]any{"what": "scan"}, 7, "open", "planner")
	if err != nil {
		t.Fatalf("AddNode: %v", err)
	}
	n, err := st.GetNode(ctx, taskID, id)
	if err != nil {
		t.Fatalf("GetNode: %v", err)
	}
	if n.Kind != "intent" || n.Priority != 7 || n.State != "open" || n.Origin != "planner" {
		t.Fatalf("unexpected node: %+v", n)
	}
	if n.Payload["what"] != "scan" {
		t.Fatalf("payload = %v", n.Payload)
	}
	if n.CreatedAt.IsZero() || n.UpdatedAt.IsZero() {
		t.Fatal("timestamps must be set")
	}

	// nil payload → '{}' ; empty state → 'open'
	id2, err := st.AddNode(ctx, taskID, "fact", nil, 0, "", "worker")
	if err != nil {
		t.Fatalf("AddNode(nil payload): %v", err)
	}
	n2, _ := st.GetNode(ctx, taskID, id2)
	if n2.Payload == nil || len(n2.Payload) != 0 {
		t.Fatalf("nil payload must store as {}, got %v", n2.Payload)
	}
	if n2.State != "open" {
		t.Fatalf("empty state must default to open, got %q", n2.State)
	}

	// GetNode in the wrong task must not find it.
	if _, err := st.GetNode(ctx, taskID+1, id); err == nil {
		t.Fatal("GetNode with wrong taskID must error")
	}

	// ListByKind: limit + id ASC ordering.
	for i := 0; i < 3; i++ {
		if _, err := st.AddNode(ctx, taskID, "fact", map[string]any{"i": i}, 0, "open", "worker"); err != nil {
			t.Fatal(err)
		}
	}
	facts, err := st.ListByKind(ctx, taskID, "fact", 2)
	if err != nil {
		t.Fatalf("ListByKind: %v", err)
	}
	if len(facts) != 2 {
		t.Fatalf("limit not honored: got %d", len(facts))
	}
	if facts[0].ID > facts[1].ID {
		t.Fatal("ListByKind must be ordered by id ASC")
	}
}

func TestNodePayloadUpdateBumpsContentVersion(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	taskID := mustTask(t, st)
	id, _ := st.AddNode(ctx, taskID, "hint", map[string]any{"v": 1}, 0, "open", "human")

	v1 := contentVersion(t, st, id)
	time.Sleep(2 * time.Millisecond) // updated_at must strictly change
	if err := st.UpdateNodePayload(ctx, taskID, id, map[string]any{"v": 2}); err != nil {
		t.Fatalf("UpdateNodePayload: %v", err)
	}
	if got := contentVersion(t, st, id); got != v1+1 {
		t.Fatalf("content_version = %d, want %d", got, v1+1)
	}
	n, _ := st.GetNode(ctx, taskID, id)
	if n.Payload["v"] != float64(2) {
		t.Fatalf("payload = %v", n.Payload)
	}
}

// contentVersion reads content_version via the underlying handle (not part
// of the frozen interface, hence direct SQL in this same-package test).
func contentVersion(t *testing.T, st *Store, nodeID int64) int64 {
	t.Helper()
	var v int64
	if err := st.db.QueryRow(`SELECT content_version FROM nodes WHERE id=?`, nodeID).Scan(&v); err != nil {
		t.Fatalf("content_version: %v", err)
	}
	return v
}

// --- Frontier + intent lifecycle ---------------------------------------

func TestFrontierOrderAndLimit(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	taskID := mustTask(t, st)

	// Insert deliberately out of order; FIFO tiebreak on equal priority.
	seq := []struct {
		prio int
		what string
	}{{1, "low"}, {5, "high"}, {3, "mid"}, {5, "high-second"}}
	var ids []int64
	for _, s := range seq {
		id, err := st.AddNode(ctx, taskID, "intent", map[string]any{"what": s.what}, s.prio, "open", "planner")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}

	front, err := st.Frontier(ctx, taskID, 0) // limit<=0 → default
	if err != nil {
		t.Fatalf("Frontier: %v", err)
	}
	if len(front) != 4 {
		t.Fatalf("len = %d, want 4", len(front))
	}
	wantOrder := []int64{ids[1], ids[3], ids[2], ids[0]} // prio 5,5,3,1; FIFO tiebreak
	for i, w := range wantOrder {
		if front[i].ID != w {
			t.Fatalf("frontier[%d].ID = %d, want %d (full: %+v)", i, front[i].ID, w, front)
		}
	}

	top2, err := st.Frontier(ctx, taskID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(top2) != 2 || top2[0].ID != ids[1] || top2[1].ID != ids[3] {
		t.Fatalf("Frontier limit 2 = %+v", top2)
	}

	// Non-open and non-intent nodes never appear.
	if _, err := st.AddNode(ctx, taskID, "intent", nil, 99, "running", "planner"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddNode(ctx, taskID, "goal", nil, 999, "open", "planner"); err != nil {
		t.Fatal(err)
	}
	front, _ = st.Frontier(ctx, taskID, 0)
	if len(front) != 4 {
		t.Fatalf("frontier must filter kind+state; got %d", len(front))
	}
}

func TestClaimIntentCAS(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	taskID := mustTask(t, st)
	id, _ := st.AddNode(ctx, taskID, "intent", nil, 1, "open", "planner")

	ok, err := st.ClaimIntent(ctx, taskID, id, "worker-1")
	if err != nil || !ok {
		t.Fatalf("first claim: ok=%v err=%v", ok, err)
	}
	n, _ := st.GetNode(ctx, taskID, id)
	if n.State != "running" || n.Owner != "worker-1" {
		t.Fatalf("after claim: state=%q owner=%q", n.State, n.Owner)
	}

	// Second claim of the same intent must lose the CAS.
	ok, err = st.ClaimIntent(ctx, taskID, id, "worker-2")
	if err != nil {
		t.Fatalf("second claim: %v", err)
	}
	if ok {
		t.Fatal("second claim must fail")
	}
	n, _ = st.GetNode(ctx, taskID, id)
	if n.Owner != "worker-1" {
		t.Fatalf("owner changed by losing claim: %q", n.Owner)
	}

	// Claiming a non-intent node must fail.
	gid, _ := st.AddNode(ctx, taskID, "goal", nil, 1, "open", "planner")
	if ok, _ := st.ClaimIntent(ctx, taskID, gid, "w"); ok {
		t.Fatal("ClaimIntent on a goal must fail")
	}
}

func TestIntentLifecycleChecks(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	taskID := mustTask(t, st)

	if active, _ := st.HasActiveIntent(ctx, taskID); active {
		t.Fatal("no intents yet → HasActiveIntent=false")
	}
	if open, _ := st.HasOpenGoal(ctx, taskID); open {
		t.Fatal("no goals yet → HasOpenGoal=false")
	}

	iid, _ := st.AddNode(ctx, taskID, "intent", nil, 0, "open", "planner")
	gid, _ := st.AddNode(ctx, taskID, "goal", map[string]any{"criteria": "x"}, 0, "open", "planner")

	if active, _ := st.HasActiveIntent(ctx, taskID); !active {
		t.Fatal("open intent → HasActiveIntent=true")
	}
	if open, _ := st.HasOpenGoal(ctx, taskID); !open {
		t.Fatal("open goal → HasOpenGoal=true")
	}

	// running still counts as active (ARTEX race-proof semantics).
	if ok, _ := st.ClaimIntent(ctx, taskID, iid, "w"); !ok {
		t.Fatal("claim")
	}
	if active, _ := st.HasActiveIntent(ctx, taskID); !active {
		t.Fatal("running intent → HasActiveIntent=true")
	}

	// CAS transitions: running→done wins, stale running→done loses.
	if ok, err := st.CompareAndSetIntentState(ctx, taskID, iid, "running", "done"); err != nil || !ok {
		t.Fatalf("CAS running→done: ok=%v err=%v", ok, err)
	}
	if ok, _ := st.CompareAndSetIntentState(ctx, taskID, iid, "running", "blocked"); ok {
		t.Fatal("stale CAS must fail")
	}
	if active, _ := st.HasActiveIntent(ctx, taskID); active {
		t.Fatal("done intent → HasActiveIntent=false")
	}

	// Goal met → no open goal.
	if err := st.SetNodeState(ctx, taskID, gid, "met"); err != nil {
		t.Fatal(err)
	}
	if open, _ := st.HasOpenGoal(ctx, taskID); open {
		t.Fatal("met goal → HasOpenGoal=false")
	}

	// Tasks are isolated.
	other := mustTask(t, st)
	if active, _ := st.HasActiveIntent(ctx, other); active {
		t.Fatal("HasActiveIntent leaked across tasks")
	}
}

func TestSetNodeStateBumpsContentVersion(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	taskID := mustTask(t, st)
	id, _ := st.AddNode(ctx, taskID, "intent", nil, 0, "open", "planner")

	v1 := contentVersion(t, st, id)
	if err := st.SetNodeState(ctx, taskID, id, "running"); err != nil {
		t.Fatalf("SetNodeState: %v", err)
	}
	if got := contentVersion(t, st, id); got != v1+1 {
		t.Fatalf("content_version = %d, want %d", got, v1+1)
	}
	n, _ := st.GetNode(ctx, taskID, id)
	if n.State != "running" {
		t.Fatalf("state = %q", n.State)
	}
	if err := st.SetNodeState(ctx, taskID, 99999, "done"); err == nil {
		t.Fatal("SetNodeState(missing) must error")
	}
}

// --- Edges -------------------------------------------------------------

func TestLinkIdempotency(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	taskID := mustTask(t, st)
	a, _ := st.AddNode(ctx, taskID, "intent", nil, 0, "open", "planner")
	b, _ := st.AddNode(ctx, taskID, "fact", nil, 0, "open", "worker")
	c, _ := st.AddNode(ctx, taskID, "finding", nil, 0, "open", "worker")

	// Repeated linking is idempotent (PK over all four columns).
	for i := 0; i < 3; i++ {
		if err := st.Link(ctx, taskID, a, "yields", b); err != nil {
			t.Fatalf("Link #%d: %v", i, err)
		}
	}
	if err := st.Link(ctx, taskID, b, "proves", c); err != nil {
		t.Fatal(err)
	}
	touch, err := st.EdgesTouching(ctx, taskID, b)
	if err != nil {
		t.Fatalf("EdgesTouching: %v", err)
	}
	got := map[string]int{}
	for _, e := range touch {
		got[fmtEdge(e)]++
	}
	if len(touch) != 2 {
		t.Fatalf("touching = %v, want exactly 2 edges", touch)
	}
	if got[fmtEdge(engine.Edge{From: a, Rel: "yields", To: b})] != 1 {
		t.Fatal("duplicate links must be idempotent")
	}
	if got[fmtEdge(engine.Edge{From: b, Rel: "proves", To: c})] != 1 {
		t.Fatalf("edge set wrong: %v", touch)
	}

	// Self-loop rejected by the CHECK constraint.
	if err := st.Link(ctx, taskID, a, "derived_from", a); err == nil {
		t.Fatal("self-link must error")
	}

	// Task isolation.
	other := mustTask(t, st)
	touch, _ = st.EdgesTouching(ctx, other, b)
	if len(touch) != 0 {
		t.Fatalf("EdgesTouching leaked across tasks: %v", touch)
	}
}

func fmtEdge(e engine.Edge) string {
	return strings.Join([]string{
		strconv.FormatInt(e.From, 10), e.Rel, strconv.FormatInt(e.To, 10),
	}, "|")
}

// --- Entities ----------------------------------------------------------

func TestEntityDedupByDedupKey(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	t1 := mustTask(t, st)
	t2 := mustTask(t, st)

	id1, err := st.UpsertEntity(ctx, t1, "host", map[string]any{"hostname": "web01", "ip": "10.0.0.1"})
	if err != nil {
		t.Fatalf("UpsertEntity: %v", err)
	}
	// Same dedupKey from another task, different extra payload.
	id2, err := st.UpsertEntity(ctx, t2, "host", map[string]any{"hostname": "web01", "ip": "10.0.0.9"})
	if err != nil {
		t.Fatal(err)
	}
	if id1 != id2 {
		t.Fatalf("same dedupKey must yield same id: %d vs %d", id1, id2)
	}

	// Different dedupKey → different entity.
	id3, err := st.UpsertEntity(ctx, t1, "host", map[string]any{"hostname": "db01"})
	if err != nil {
		t.Fatal(err)
	}
	if id3 == id1 {
		t.Fatal("different hostname must yield different entity")
	}

	// Merged entity: payload updated, task_ids union covers both tasks.
	e, err := st.GetEntity(ctx, id1)
	if err != nil {
		t.Fatal(err)
	}
	if e.Type != "host" || e.Payload["ip"] != "10.0.0.9" {
		t.Fatalf("merged payload wrong: %+v", e)
	}
	scoped, err := st.ListEntitiesInScope(ctx, t1)
	if err != nil {
		t.Fatal(err)
	}
	if len(scoped) != 2 { // web01 + db01
		t.Fatalf("scope of task1 = %d entities, want 2", len(scoped))
	}
	scoped2, _ := st.ListEntitiesInScope(ctx, t2)
	if len(scoped2) != 1 || scoped2[0].ID != id1 {
		t.Fatalf("scope of task2 = %+v, want only host web01", scoped2)
	}

	// Composite dedupKey: (host,port) distinguishes services.
	s1, _ := st.UpsertEntity(ctx, t1, "service", map[string]any{"host": "web01", "port": 80})
	s2, _ := st.UpsertEntity(ctx, t1, "service", map[string]any{"host": "web01", "port": 443})
	if s1 == s2 {
		t.Fatal("composite dedupKey must distinguish services")
	}
	s3, _ := st.UpsertEntity(ctx, t1, "service", map[string]any{"host": "web01", "port": 80})
	if s3 != s1 {
		t.Fatal("same (host,port) must dedup")
	}

	// Undeclared type is an error.
	if _, err := st.UpsertEntity(ctx, t1, "crypto_coin", map[string]any{}); err == nil {
		t.Fatal("undeclared entity type must error")
	}
}

func TestSoftIdentityAdvisoryDedup(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	t1 := mustTask(t, st)

	// Same dedupKey fields → advisory match merges (no unique index involved).
	a, err := st.UpsertEntity(ctx, t1, "segment", map[string]any{"label": "smb", "size": 10})
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.UpsertEntity(ctx, t1, "segment", map[string]any{"label": "smb", "size": 50})
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("advisory match must reuse entity: %d vs %d", a, b)
	}

	// Different key field → separate entity (advisory, not enforced).
	c, err := st.UpsertEntity(ctx, t1, "segment", map[string]any{"label": "enterprise"})
	if err != nil {
		t.Fatal(err)
	}
	if c == a {
		t.Fatal("different label must not advisory-match")
	}
}

func TestNoDedupKeyAlwaysInserts(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	t1 := mustTask(t, st)
	a, err := st.UpsertEntity(ctx, t1, "note", map[string]any{"text": "x"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := st.UpsertEntity(ctx, t1, "note", map[string]any{"text": "x"})
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("type without dedupKey must always insert")
	}
}

// --- Anchors -----------------------------------------------------------

func TestAnchorsAndAnchoredEntityIDs(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	taskID := mustTask(t, st)

	fact1, _ := st.AddNode(ctx, taskID, "fact", nil, 0, "open", "worker")
	fact2, _ := st.AddNode(ctx, taskID, "fact", nil, 0, "open", "worker")
	hint, _ := st.AddNode(ctx, taskID, "hint", nil, 0, "open", "human")

	hostA, _ := st.UpsertEntity(ctx, taskID, "host", map[string]any{"hostname": "a"})
	hostB, _ := st.UpsertEntity(ctx, taskID, "host", map[string]any{"hostname": "b"})
	hostC, _ := st.UpsertEntity(ctx, taskID, "host", map[string]any{"hostname": "c"})

	// Idempotent anchoring; hostA anchored twice via fact1.
	for i := 0; i < 2; i++ {
		if err := st.Anchor(ctx, taskID, fact1, hostA); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Anchor(ctx, taskID, fact2, hostB); err != nil {
		t.Fatal(err)
	}
	if err := st.Anchor(ctx, taskID, hint, hostC); err != nil {
		t.Fatal(err)
	}

	// AnchoredEntityIDs(["fact"]): distinct, kind-filtered, ordered.
	ids, err := st.AnchoredEntityIDs(ctx, taskID, []string{"fact"})
	if err != nil {
		t.Fatalf("AnchoredEntityIDs: %v", err)
	}
	if len(ids) != 2 || ids[0] != hostA || ids[1] != hostB {
		t.Fatalf("anchored = %v, want [%d %d]", ids, hostA, hostB)
	}

	ids, _ = st.AnchoredEntityIDs(ctx, taskID, []string{"hint"})
	if len(ids) != 1 || ids[0] != hostC {
		t.Fatalf("hint-anchored = %v", ids)
	}
	ids, _ = st.AnchoredEntityIDs(ctx, taskID, []string{"fact", "hint"})
	if len(ids) != 3 {
		t.Fatalf("multi-kind anchored = %v", ids)
	}

	// Empty kinds → empty result, not an error.
	if ids, err := st.AnchoredEntityIDs(ctx, taskID, nil); err != nil || len(ids) != 0 {
		t.Fatalf("empty kinds = %v, %v", ids, err)
	}

	// Task isolation.
	other := mustTask(t, st)
	if ids, _ := st.AnchoredEntityIDs(ctx, other, []string{"fact"}); len(ids) != 0 {
		t.Fatalf("anchors leaked across tasks: %v", ids)
	}
}

// --- Coverage inputs (scope ⋈ fact-anchored) ---------------------------

func TestCoverageInputsIntersection(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	taskID := mustTask(t, st)

	// The two coverage-formula inputs: scope (denominator) and
	// fact-anchored entities (numerator), ARTEX formula unchanged.
	var factAnchored []int64
	for _, h := range []string{"a", "b", "c", "d"} {
		id, err := st.UpsertEntity(ctx, taskID, "host", map[string]any{"hostname": h})
		if err != nil {
			t.Fatal(err)
		}
		if h == "a" || h == "c" {
			factID, err := st.AddNode(ctx, taskID, "fact", map[string]any{"about": h}, 0, "open", "worker")
			if err != nil {
				t.Fatal(err)
			}
			if err := st.Anchor(ctx, taskID, factID, id); err != nil {
				t.Fatal(err)
			}
			factAnchored = append(factAnchored, id)
		}
	}

	scope, err := st.ListEntitiesInScope(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(scope) != 4 {
		t.Fatalf("denominator = %d, want 4", len(scope))
	}
	anchored, err := st.AnchoredEntityIDs(ctx, taskID, []string{"fact"})
	if err != nil {
		t.Fatal(err)
	}
	if len(anchored) != len(factAnchored) {
		t.Fatalf("numerator = %v, want %v", anchored, factAnchored)
	}
	anchorSet := map[int64]bool{}
	for _, id := range anchored {
		anchorSet[id] = true
	}
	for _, id := range factAnchored {
		if !anchorSet[id] {
			t.Fatalf("entity %d anchored but not returned by AnchoredEntityIDs", id)
		}
	}
}

// --- Activity ----------------------------------------------------------

func TestActivitySearch(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	taskID := mustTask(t, st)
	target, _ := st.AddNode(ctx, taskID, "intent", nil, 0, "open", "planner")

	rows := []struct {
		nodeID  int64
		worker  string
		kind    string
		tool    string
		summary string
		detail  string
	}{
		{target, "w1", "thinking", "", "planning the scan", "internal reasoning"},
		{target, "w1", "tool_use", "nmap", "scanned 10.0.0.0/24", "nmap -sV output ..."},
		{target, "w1", "tool_use", "curl", "fetched login page", "HTTP 200, form at /login"},
		{target, "w2", "tool_use", "gobuster", "found /admin", "dirlist output"},
		{target, "w1", "usage", "", "tokens used", "ledger row"},
		{0, "w1", "note", "", "second admin output", "a note without node"},
	}
	for _, r := range rows {
		if _, err := st.AppendActivity(ctx, taskID, r.nodeID, r.worker, r.kind, r.tool, r.summary, r.detail); err != nil {
			t.Fatalf("AppendActivity: %v", err)
		}
	}

	// "output" matches detail of nmap + gobuster rows and the note summary.
	hits, err := st.SearchActivity(ctx, taskID, "output", 0, 10)
	if err != nil {
		t.Fatalf("SearchActivity: %v", err)
	}
	if len(hits) != 3 {
		t.Fatalf("hits = %+v, want 3", hits)
	}
	for _, h := range hits {
		if h.Kind == "thinking" || h.Kind == "usage" {
			t.Fatalf("excluded kind leaked: %+v", h)
		}
	}

	// ORDER BY id DESC.
	for i := 1; i < len(hits); i++ {
		if hits[i-1].ID <= hits[i].ID {
			t.Fatal("SearchActivity must be ordered by id DESC")
		}
	}

	// "scan" would match the thinking row's summary, but kind exclusion wins:
	// only the nmap tool_use row remains.
	hits, err = st.SearchActivity(ctx, taskID, "scan", 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].Tool != "nmap" {
		t.Fatalf("kind-excluded hits = %+v, want only the nmap row", hits)
	}

	// excludeNodeID drops that node's rows.
	hits, err = st.SearchActivity(ctx, taskID, "output", target, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 1 || hits[0].NodeID == target {
		t.Fatalf("excludeNodeID not honored: %+v", hits)
	}

	// Limit.
	hits, _ = st.SearchActivity(ctx, taskID, "", 0, 2)
	if len(hits) != 2 {
		t.Fatalf("limit = %d, want 2", len(hits))
	}

	// Task isolation + no-match.
	other := mustTask(t, st)
	if hits, _ := st.SearchActivity(ctx, other, "nmap", 0, 10); len(hits) != 0 {
		t.Fatalf("activity leaked across tasks: %+v", hits)
	}
	if hits, _ := st.SearchActivity(ctx, taskID, "zzz-not-there", 0, 10); len(hits) != 0 {
		t.Fatalf("expected no hits, got %+v", hits)
	}
}

// TestActivityHitTimestamps is the regression test for the dead `createAt`
// field: the sqlite implementation must populate ActivityHit.CreatedAt with
// the row's creation time (non-zero), and results ordered by id DESC must
// carry non-increasing timestamps. Without the fix, CreatedAt is the zero
// time for every hit.
func TestActivityHitTimestamps(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	taskID := mustTask(t, st)

	for i := 0; i < 3; i++ {
		if _, err := st.AppendActivity(ctx, taskID, 0, "w", "tool_use", "nmap",
			"run "+strconv.Itoa(i)+" output", "detail"); err != nil {
			t.Fatalf("AppendActivity: %v", err)
		}
		time.Sleep(2 * time.Millisecond) // created_at must strictly differ
	}

	hits, err := st.SearchActivity(ctx, taskID, "output", 0, 10)
	if err != nil {
		t.Fatalf("SearchActivity: %v", err)
	}
	if len(hits) != 3 {
		t.Fatalf("hits = %d, want 3", len(hits))
	}
	for i, h := range hits {
		if h.CreatedAt.IsZero() {
			t.Fatalf("hit %d (id %d) has zero CreatedAt", i, h.ID)
		}
		if i > 0 && h.CreatedAt.After(hits[i-1].CreatedAt) {
			t.Fatalf("hits ordered id DESC but CreatedAt increases: hit %d (%v) after hit %d (%v)",
				i, h.CreatedAt, i-1, hits[i-1].CreatedAt)
		}
	}
}

// --- Dedup index generation ---------------------------------------------

func TestDedupIndexesGenerated(t *testing.T) {
	st := newTestStore(t)

	// Exactly one unique index per hard-identity type (host, service);
	// soft-identity (segment) and keyless (note) types get none.
	rows, err := st.db.Query(`SELECT name FROM sqlite_master
		WHERE type='index' AND name LIKE 'uq_ent_%' ORDER BY name`)
	if err != nil {
		t.Fatalf("sqlite_master query: %v", err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(names) != 2 || names[0] != "uq_ent_host" || names[1] != "uq_ent_service" {
		t.Fatalf("dedup indexes = %v, want [uq_ent_host uq_ent_service]", names)
	}

	// The unique constraint is actually enforced at the SQL layer.
	seed := func(typ, payload string) error {
		_, err := st.db.Exec(`INSERT INTO entities(type, payload, task_ids, created_at, updated_at)
			VALUES (?, ?, '[1]', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, typ, payload)
		return err
	}
	if err := seed("host", `{"hostname":"dupe"}`); err != nil {
		t.Fatalf("seed insert: %v", err)
	}
	if err := seed("host", `{"hostname":"dupe","extra":true}`); err == nil {
		t.Fatal("duplicate dedupKey insert must violate the partial unique index")
	}
	// Soft-identity rows are unconstrained even with identical payloads.
	if err := seed("segment", `{"hostname":"dupe"}`); err != nil {
		t.Fatalf("soft-identity insert must not be constrained: %v", err)
	}
	if err := seed("segment", `{"hostname":"dupe"}`); err != nil {
		t.Fatalf("soft-identity duplicate insert must not be constrained: %v", err)
	}
}

// --- Open / DSN handling -------------------------------------------------

func TestOpenMemory(t *testing.T) {
	ctx := context.Background()
	st, err := Open(ctx, ":memory:", testPack())
	if err != nil {
		t.Fatalf("Open(:memory:): %v", err)
	}
	t.Cleanup(func() { st.(*Store).Close() })
	s := st.(*Store)
	taskID := mustTask(t, s)
	id, err := s.AddNode(ctx, taskID, "fact", map[string]any{"ok": true}, 0, "open", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetNode(ctx, taskID, id); err != nil {
		t.Fatalf("memory DB must persist for handle lifetime: %v", err)
	}

	// Two concurrent :memory: handles must be isolated (unique cache names).
	st2, err := Open(ctx, ":memory:", testPack())
	if err != nil {
		t.Fatalf("second Open(:memory:): %v", err)
	}
	t.Cleanup(func() { st2.(*Store).Close() })
	if _, err := st2.(*Store).GetNode(ctx, taskID, id); err == nil {
		t.Fatal("distinct :memory: handles must not share data")
	}
}

func TestOpenNilPack(t *testing.T) {
	if _, err := Open(context.Background(), filepath.Join(t.TempDir(), "x.db"), nil); err == nil {
		t.Fatal("Open with nil pack must error")
	}
}

func TestOpenFileURIPassthrough(t *testing.T) {
	dir := t.TempDir()
	uri := "file:" + filepath.ToSlash(filepath.Join(dir, "uri.db"))
	st, err := Open(context.Background(), uri, testPack())
	if err != nil {
		t.Fatalf("Open(file URI): %v", err)
	}
	st.(*Store).Close()
}

// Interface conformance guard: Open returns the frozen GraphStore.
var _ store.GraphStore = (*Store)(nil)

// --- Connection policy -----------------------------------------------------

// TestConnectionPolicy: :memory: stores keep exactly one connection
// (shared-cache memory semantics); file DBs get the bounded pool
// min(8, max(4, NumCPU)) so WAL can actually run readers concurrently.
// Regression guard for the old SetMaxOpenConns(1)-for-everything policy.
func TestConnectionPolicy(t *testing.T) {
	file := newTestStore(t)
	if got := file.db.Stats().MaxOpenConnections; got != filePoolSize() {
		t.Fatalf("file DB pool = %d, want %d (min(8, max(4, NumCPU)))", got, filePoolSize())
	}
	if filePoolSize() < 4 || filePoolSize() > 8 {
		t.Fatalf("filePoolSize() = %d, out of [4,8]", filePoolSize())
	}
	mem, err := Open(context.Background(), ":memory:", testPack())
	if err != nil {
		t.Fatalf("Open(:memory:): %v", err)
	}
	defer mem.(*Store).Close()
	if got := mem.(*Store).db.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf(":memory: pool = %d, want exactly 1 (shared-cache memory semantics)", got)
	}
}

// TestJournalModeEngaged: WAL must actually be on for file DSNs (the pool
// and busy-retry story is built on it); :memory: stays in memory journal.
func TestJournalModeEngaged(t *testing.T) {
	file := newTestStore(t)
	if mode := queryPragma(t, file.db, "journal_mode"); mode != "wal" {
		t.Fatalf("file DB journal_mode = %q, want wal", mode)
	}
	mem, err := Open(context.Background(), ":memory:", testPack())
	if err != nil {
		t.Fatalf("Open(:memory:): %v", err)
	}
	defer mem.(*Store).Close()
	if mode := queryPragma(t, mem.(*Store).db, "journal_mode"); mode != "memory" {
		t.Fatalf(":memory: journal_mode = %q, want memory", mode)
	}
	if bt := queryPragma(t, file.db, "busy_timeout"); bt != "10000" {
		t.Fatalf("file DB busy_timeout = %q, want 10000", bt)
	}
}

func queryPragma(t *testing.T, db *sql.DB, pragma string) string {
	t.Helper()
	var s string
	if err := db.QueryRow("PRAGMA " + pragma).Scan(&s); err != nil {
		t.Fatalf("PRAGMA %s: %v", pragma, err)
	}
	return s
}

// TestParallelWritersFileDB: N goroutines writing through ONE file-DB store
// handle must all succeed with zero errors, distinct ids, and every row
// present — correctness under concurrency (the old single-connection policy
// serialized all of this; with WAL + a bounded pool it runs parallel while
// staying correct via busy_timeout + busy-retry).
func TestParallelWritersFileDB(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	st := newTestStore(t)
	taskID := mustTask(t, st)

	const n = 8
	ids := make([]int64, n)
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			id, err := st.AddNode(ctx, taskID, "fact", map[string]any{"i": i}, 0, "open", "worker")
			if err != nil {
				errs[i] = fmt.Errorf("AddNode: %w", err)
				return
			}
			ids[i] = id
			if _, err := st.AppendActivity(ctx, taskID, id, "w", "tool_use", "probe",
				fmt.Sprintf("parallel row %d", i), ""); err != nil {
				errs[i] = fmt.Errorf("AppendActivity: %w", err)
			}
		}(i)
	}
	close(start)
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(45 * time.Second):
		t.Fatal("parallel writers deadlocked (generous bound exceeded)")
	}
	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d failed: %v", i, err)
		}
	}
	seen := map[int64]bool{}
	for i, id := range ids {
		if id == 0 {
			t.Fatalf("writer %d got no id", i)
		}
		if seen[id] {
			t.Fatalf("duplicate node id %d", id)
		}
		seen[id] = true
	}
	facts, err := st.ListByKind(ctx, taskID, "fact", 100)
	if err != nil {
		t.Fatalf("ListByKind: %v", err)
	}
	if len(facts) != n {
		t.Fatalf("nodes = %d, want %d (a concurrent write was lost)", len(facts), n)
	}
	rows, err := st.TailActivity(ctx, taskID, 0, 0)
	if err != nil {
		t.Fatalf("TailActivity: %v", err)
	}
	if len(rows) != n {
		t.Fatalf("activity rows = %d, want %d (a concurrent append was lost)", len(rows), n)
	}
}

// TestBusyRetryRecoversWhenLockReleased: a write that hits SQLITE_BUSY is
// retried instead of failed. Deterministic construction: handle A holds an
// uncommitted write transaction; handle B is opened with busy_timeout(1)
// (DSN passthrough) so the driver-level wait cannot mask the contention —
// only the store's bounded busy-retry can carry B's write past A's commit.
// Without the retry wrapper this test fails (B returns SQLITE_BUSY while A
// still holds the lock).
func TestBusyRetryRecoversWhenLockReleased(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "busy.db")
	sA, err := Open(ctx, dbPath, testPack())
	if err != nil {
		t.Fatalf("Open A: %v", err)
	}
	defer sA.Close()
	a := sA.(*Store)
	taskID := mustTask(t, a)

	// Handle B: identical file DB, but busy_timeout shrunk to 1ms so the
	// contention is surfaced to the store layer immediately.
	uri := "file:" + filepath.ToSlash(dbPath) +
		"?_pragma=busy_timeout(1)&_pragma=foreign_keys(ON)&_pragma=journal_mode(WAL)"
	sB, err := Open(ctx, uri, testPack())
	if err != nil {
		t.Fatalf("Open B: %v", err)
	}
	defer sB.Close()
	b := sB.(*Store)

	// Hold the write lock with an uncommitted transaction on A.
	txA, err := a.db.Begin()
	if err != nil {
		t.Fatalf("Begin A: %v", err)
	}
	if _, err := txA.Exec(`INSERT INTO nodes(task_id, kind, state, priority, payload, origin, owner, created_at, updated_at, content_version)
		VALUES (?, 'intent', 'open', 0, '{}', '', '', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z', 1)`, taskID); err != nil {
		t.Fatalf("hold lock: %v", err)
	}
	commitDone := make(chan error, 1)
	go func() {
		time.Sleep(100 * time.Millisecond)
		commitDone <- txA.Commit()
	}()

	opCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err = b.AddNode(opCtx, taskID, "fact", map[string]any{"under": "contention"}, 0, "open", "test")
	if cerr := <-commitDone; cerr != nil {
		t.Fatalf("commit A: %v", cerr)
	}
	if err != nil {
		t.Fatalf("B's write must succeed via busy-retry after A commits: %v", err)
	}
	// B's write must not have been dropped: it is visible to A.
	if _, gerr := a.GetNode(ctx, taskID, mustFindLatest(t, b, taskID)); gerr != nil {
		t.Fatalf("B's write not durable: %v", gerr)
	}
}

// mustFindLatest returns the id of the newest fact node in the task.
func mustFindLatest(t *testing.T, st *Store, taskID int64) int64 {
	t.Helper()
	facts, err := st.ListByKind(context.Background(), taskID, "fact", 100)
	if err != nil || len(facts) == 0 {
		t.Fatalf("ListByKind after retry: %v (%d rows)", err, len(facts))
	}
	return facts[len(facts)-1].ID
}

// --- Entity-type-name charset guard (DDL path defense in depth) ------------

// TestOpenRejectsBadEntityTypeName: a hand-built pack whose entity type name
// is outside ^[a-z][a-z0-9_]{0,63}$ must be rejected by Open (error naming
// the type) before any pack-derived DDL is generated.
func TestOpenRejectsBadEntityTypeName(t *testing.T) {
	p := testPack()
	p.Domain.Entities = append(p.Domain.Entities, pack.EntityType{
		Name: "weird-name!", DedupKey: []string{"hostname"},
	})
	if _, err := Open(context.Background(), filepath.Join(t.TempDir(), "bad.db"), p); err == nil {
		t.Fatal("Open with a bad entity type name must error")
	} else if !strings.Contains(err.Error(), "weird-name!") {
		t.Fatalf("error must name the offending type: %v", err)
	}
	// A valid extra type is accepted and gets its dedup index.
	ok := testPack()
	ok.Domain.Entities = append(ok.Domain.Entities, pack.EntityType{
		Name: "cert", DedupKey: []string{"fingerprint"},
	})
	st, err := Open(context.Background(), filepath.Join(t.TempDir(), "ok.db"), ok)
	if err != nil {
		t.Fatalf("Open with valid extra type: %v", err)
	}
	defer st.Close()
	var n int
	if err := st.(*Store).db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='uq_ent_cert'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("valid extra entity type must get its dedup index")
	}
}

// --- isUniqueViolation classification --------------------------------------

// sqliteError is a foreign error type without a Code() — exercises the
// string-fallback branch of isUniqueViolation.
type sqliteError string

func (e sqliteError) Error() string { return string(e) }

// TestIsUniqueViolationClassification: the dedup race path must classify
// real unique-constraint failures via the driver's typed error code
// (version-robust) and keep the string fallback for foreign error types.
func TestIsUniqueViolationClassification(t *testing.T) {
	st := newTestStore(t)
	seed := func(payload string) error {
		_, err := st.db.Exec(`INSERT INTO entities(type, payload, task_ids, created_at, updated_at)
			VALUES ('host', ?, '[1]', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`, payload)
		return err
	}
	if err := seed(`{"hostname":"typed-dupe"}`); err != nil {
		t.Fatalf("seed: %v", err)
	}
	err := seed(`{"hostname":"typed-dupe"}`) // violates uq_ent_host
	if err == nil {
		t.Fatal("duplicate dedupKey insert must violate the unique index")
	}
	// The driver surfaces a typed error with the SQLITE_CONSTRAINT_UNIQUE
	// extended code — the primary (non-string) classification path.
	var serr *sqlite3.Error
	if !errors.As(err, &serr) {
		t.Fatalf("driver error must be *sqlite.Error, got %T (%v)", err, err)
	}
	if serr.Code() != 2067 { // SQLITE_CONSTRAINT_UNIQUE
		t.Fatalf("code = %d, want 2067 (SQLITE_CONSTRAINT_UNIQUE)", serr.Code())
	}
	if !isUniqueViolation(err) {
		t.Fatalf("typed-code path failed to classify: %v", err)
	}
	if !isUniqueViolation(fmt.Errorf("sqlite store: UpsertEntity(host): %w", err)) {
		t.Fatal("wrapped driver error must still classify")
	}
	// String fallback (foreign error types).
	if !isUniqueViolation(sqliteError("UNIQUE constraint failed: entities.expr(1)")) {
		t.Fatal("string fallback must classify classic unique-violation text")
	}
	if isUniqueViolation(sqliteError("disk I/O error")) {
		t.Fatal("non-unique errors must not classify as unique violations")
	}
	if isUniqueViolation(nil) {
		t.Fatal("nil must not classify as a violation")
	}
}

// --- SearchActivity LIKE escaping ------------------------------------------

// TestSearchActivityEscapesLikeWildcards: user % and _ must be matched
// literally (ESCAPE clause), not silently treated as wildcards.
func TestSearchActivityEscapesLikeWildcards(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	taskID := mustTask(t, st)
	target, _ := st.AddNode(ctx, taskID, "intent", nil, 0, "open", "planner")
	for _, summary := range []string{"cost was 100%", "cost was 1000 units", "user_name here", "userName there"} {
		if _, err := st.AppendActivity(ctx, taskID, target, "w", "tool_use", "probe", summary, ""); err != nil {
			t.Fatalf("AppendActivity: %v", err)
		}
	}
	hitsFor := func(q string) map[string]bool {
		t.Helper()
		hits, err := st.SearchActivity(ctx, taskID, q, 0, 50)
		if err != nil {
			t.Fatalf("SearchActivity(%q): %v", q, err)
		}
		out := map[string]bool{}
		for _, h := range hits {
			out[h.Summary] = true
		}
		return out
	}

	got := hitsFor("100%")
	if len(got) != 1 || !got["cost was 100%"] {
		t.Fatalf(`q="100%%" must match only the literal percent row, got %v (wildcard silently injected)`, got)
	}
	got = hitsFor("100")
	if len(got) != 2 || !got["cost was 100%"] || !got["cost was 1000 units"] {
		t.Fatalf(`q="100" must keep substring semantics, got %v`, got)
	}
	got = hitsFor("user_name")
	if len(got) != 1 || !got["user_name here"] {
		t.Fatalf(`q="user_name" must not treat _ as a wildcard, got %v`, got)
	}
}

// --- Non-scalar dedupKey payload values -------------------------------------

// TestUpsertEntityNonScalarDedupKey: a map/slice under a dedupKey field
// cannot bind as a driver parameter — UpsertEntity must return an
// instructive error naming the field, not a raw driver bind error.
func TestUpsertEntityNonScalarDedupKey(t *testing.T) {
	p := testPack()
	p.Domain.Entities = append(p.Domain.Entities, pack.EntityType{
		Name: "tagged", DedupKey: []string{"tags"},
	})
	st, err := Open(context.Background(), filepath.Join(t.TempDir(), "tags.db"), p)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	s := st.(*Store)
	defer s.Close()
	taskID := mustTask(t, s)

	_, err = s.UpsertEntity(context.Background(), taskID, "tagged",
		map[string]any{"tags": map[string]any{"env": "prod"}})
	if err == nil {
		t.Fatal("non-scalar dedupKey value must error")
	}
	if !strings.Contains(err.Error(), `"tags"`) || !strings.Contains(err.Error(), "non-scalar") {
		t.Fatalf("error must name the dedupKey field and the problem, got: %v", err)
	}
	// Scalar dedupKey values on the same type still work end-to-end.
	id, err := s.UpsertEntity(context.Background(), taskID, "tagged",
		map[string]any{"tags": "prod"})
	if err != nil || id == 0 {
		t.Fatalf("scalar dedupKey value must work: id=%d err=%v", id, err)
	}
}

// --- Close / robustness ------------------------------------------------------

// TestWriteAfterCloseErrorsNotPanics: Close is idempotent, and writes after
// Close return a "store closed" error instead of panicking or leaking
// driver-level "database is closed" text.
func TestWriteAfterCloseErrorsNotPanics(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	taskID := mustTask(t, st)
	if err := st.Close(); err != nil {
		t.Fatalf("first Close: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatalf("second Close must be a no-op, got %v", err)
	}
	_, err := st.AppendActivity(ctx, taskID, 0, "w", "note", "", "after close", "")
	if err == nil || !strings.Contains(err.Error(), "store closed") {
		t.Fatalf("AppendActivity after Close = %v, want a 'store closed' error", err)
	}
}
