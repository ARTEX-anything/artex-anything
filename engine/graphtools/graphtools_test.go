package graphtools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// ---------------------------------------------------------------------------
// Store: the shared canonical in-memory GraphStore (engine/store/storetest).

// testTaskID is the single task every graphtools test runs against
// (newTestStore creates it first, so it always gets id 1).
const testTaskID = 1

// newTestStore returns the canonical fake store pre-seeded with the task
// graphtools.Build expects (task id 1, goal "make the tests pass").
func newTestStore(t *testing.T) *storetest.Store {
	t.Helper()
	st := storetest.New()
	if _, err := st.CreateTask(context.Background(), "test-pack", "make the tests pass", "a test task"); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return st
}

// ---------------------------------------------------------------------------
// fakeProver: ProverRunner recording its calls.

type proverCall struct {
	GoalID      int64
	EvidenceIDs []int64
}

type fakeProver struct {
	mu    sync.Mutex
	Calls []proverCall
	Fn    func(goal engine.Node, evidence []engine.Node) (bool, string, error)
}

func (p *fakeProver) Run(_ context.Context, _ int64, goal engine.Node, evidence []engine.Node) (bool, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	call := proverCall{GoalID: goal.ID}
	for _, e := range evidence {
		call.EvidenceIDs = append(call.EvidenceIDs, e.ID)
	}
	p.Calls = append(p.Calls, call)
	return p.Fn(goal, evidence)
}

// ---------------------------------------------------------------------------
// Test pack + helpers

func testPack() *pack.Pack {
	return &pack.Pack{
		Name: "test-pack", Version: "0.1.0",
		Provers: []pack.ProverSpec{
			{Name: "tests", Kind: "test-parser", Format: "go-test-json"},
		},
		Domain: pack.DomainSpec{
			Entities: []pack.EntityType{
				{Name: "repo", DedupKey: []string{"remote_url"}},
				{Name: "file", DedupKey: []string{"repo", "path"}},
			},
			Nodes: pack.NodeSpec{
				PayloadSchemas: map[string]map[string]any{
					"finding": {
						"type":     "object",
						"required": []any{"title"},
						"properties": map[string]any{
							"title":      map[string]any{"type": "string"},
							"root_cause": map[string]any{"type": "string"},
						},
					},
				},
				GoalTemplate: pack.GoalTemplate{
					Prover: "tests", AutoProve: true,
					Fields: []pack.GoalField{
						{Name: "criteria", Type: "string", Required: true},
						{Name: "quant", Type: "object"},
					},
				},
			},
		},
		Roles: []pack.RoleSpec{
			{Key: "planner", Kind: "planner", Tools: []string{
				"graph_overview", "set_goals", "add_intent", "prove_goal",
				"list_facts", "run_tests", "kill_work", "node_detail",
			}},
			{Key: "worker", Kind: "worker", Tools: []string{
				"edit_file", "run_tests", "record_fact", "report_finding",
				"insert_entities", "node_detail",
			}},
			{Key: "main", Kind: "main", Tools: []string{"node_detail", "graph_overview"}},
		},
	}
}

// testPackNoAutoProve: the ARTEX LLM-assert configuration.
func testPackNoAutoProve() *pack.Pack {
	p := testPack()
	p.Domain.Nodes.GoalTemplate = pack.GoalTemplate{}
	return p
}

// testPackNoFindingSchema: no payloadSchemas → {title} default required set.
func testPackNoFindingSchema() *pack.Pack {
	p := testPack()
	delete(p.Domain.Nodes.PayloadSchemas, "finding")
	return p
}

// testPackSmallCaps: small overview windows to exercise caps + totals.
func testPackSmallCaps() *pack.Pack {
	p := testPack()
	p.Tuning.OverviewCaps = pack.OverviewCap{OpenIntents: 2, RecentDone: 1, Facts: 2, Findings: 1}
	return p
}

func mustBuild(t *testing.T, p *pack.Pack, st store.GraphStore, deps Deps) *GraphTools {
	t.Helper()
	g, err := Build(p, st, 1, deps)
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	return g
}

func toolByName(t *testing.T, tools []tool.CoreTool, name string) tool.CoreTool {
	t.Helper()
	for _, tl := range tools {
		if tl.Name() == name {
			return tl
		}
	}
	t.Fatalf("tool %q not found among %d tools", name, len(tools))
	return nil
}

func callTool(t *testing.T, tl tool.CoreTool, input string) tool.Result {
	t.Helper()
	res, err := tl.Call(context.Background(), json.RawMessage(input), nil)
	if err != nil {
		t.Fatalf("tool %s returned Go error: %v", tl.Name(), err)
	}
	return res
}

func resultJSON(t *testing.T, res tool.Result) map[string]any {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected error result: %s", res.Flatten())
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(res.Flatten()), &m); err != nil {
		t.Fatalf("result is not JSON: %v (%s)", err, res.Flatten())
	}
	return m
}

func idAt(t *testing.T, m map[string]any, key string) []int64 {
	t.Helper()
	arr, ok := m[key].([]any)
	if !ok {
		t.Fatalf("key %q missing or not an array: %v", key, m)
	}
	out := make([]int64, 0, len(arr))
	for _, v := range arr {
		f, _ := v.(float64)
		out = append(out, int64(f))
	}
	return out
}

// asInt coerces a numeric overview value (int64 in-process, float64 via JSON).
func asInt(t *testing.T, m map[string]any, key string) int64 {
	t.Helper()
	switch v := m[key].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	}
	t.Fatalf("key %q not numeric: %#v", key, m[key])
	return 0
}

// idsFromResult extracts returned ids from either batch JSON ({"ids":[...]})
// or the single-form one-line confirmation ("...: N").
func idsFromResult(t *testing.T, res tool.Result) []int64 {
	t.Helper()
	if res.IsError {
		t.Fatalf("unexpected error result: %s", res.Flatten())
	}
	txt := strings.TrimSpace(res.Flatten())
	if strings.HasPrefix(txt, "{") {
		return idAt(t, resultJSON(t, res), "ids")
	}
	i := strings.LastIndex(txt, ":")
	if i < 0 {
		t.Fatalf("cannot parse id from %q", txt)
	}
	id, err := strconv.ParseInt(strings.TrimSpace(txt[i+1:]), 10, 64)
	if err != nil {
		t.Fatalf("cannot parse id from %q: %v", txt, err)
	}
	return []int64{id}
}

func errMsgAt(t *testing.T, m map[string]any, idx string) string {
	t.Helper()
	errs, ok := m["errors"].(map[string]any)
	if !ok {
		t.Fatalf("expected errors map in %v", m)
	}
	msg, _ := errs[idx].(string)
	return msg
}

func hasEdge(t *testing.T, st *storetest.Store, from int64, rel string, to int64) bool {
	t.Helper()
	for _, e := range st.Edges() {
		if e.From == from && e.Rel == rel && e.To == to {
			return true
		}
	}
	return false
}

func nodeByID(t *testing.T, st *storetest.Store, id int64) engine.Node {
	t.Helper()
	n, ok := st.Node(id)
	if !ok {
		t.Fatalf("node %d not found", id)
	}
	return n
}

func nodesByKind(t *testing.T, st *storetest.Store, kind string) []engine.Node {
	t.Helper()
	return st.NodesByKind(testTaskID, kind)
}

// originID returns the seeded origin fact's id.
func originID(t *testing.T, st *storetest.Store) int64 {
	t.Helper()
	for _, n := range nodesByKind(t, st, kindFact) {
		if n.State == stateOrigin {
			return n.ID
		}
	}
	t.Fatal("no origin fact seeded")
	return 0
}

// ---------------------------------------------------------------------------
// Build / origin fact

func TestBuildSeedsOriginFact(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, testPack(), st, Deps{})
	origin := originID(t, st)
	n := nodeByID(t, st, origin)
	if n.Kind != kindFact || n.State != stateOrigin || n.Origin != originOrigin {
		t.Fatalf("origin fact wrong shape: %+v", n)
	}
	if n.Payload["summary"] != "make the tests pass" {
		t.Fatalf("origin summary = %v, want task goal", n.Payload["summary"])
	}
	// Rebuild must not duplicate the origin fact.
	if _, err := Build(testPack(), st, 1, Deps{}); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if len(nodesByKind(t, st, kindFact)) != 1 {
		t.Fatalf("origin fact duplicated on rebuild")
	}
	_ = g
}

// ---------------------------------------------------------------------------
// set_goals

func TestSetGoalsBatchSingleAndSpawnsLink(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, testPack(), st, Deps{})
	planner := g.PlannerTools()
	origin := originID(t, st)

	// batch form
	res := callTool(t, toolByName(t, planner, "set_goals"),
		`{"goals":[{"criteria":"all tests pass","quant":{"pct":100}},{"criteria":"lint clean"}]}`)
	m := resultJSON(t, res)
	ids := idAt(t, m, "ids")
	if len(ids) != 2 || ids[0] == 0 || ids[1] == 0 {
		t.Fatalf("batch ids = %v", ids)
	}
	for _, gid := range ids {
		n := nodeByID(t, st, gid)
		if n.Kind != kindGoal || n.State != stateOpen {
			t.Fatalf("goal %d wrong kind/state: %+v", gid, n)
		}
		if !hasEdge(t, st, origin, relSpawns, gid) {
			t.Fatalf("goal %d not spawned from origin fact %d", gid, origin)
		}
	}
	if nodeByID(t, st, ids[0]).Payload["quant"].(map[string]any)["pct"] != float64(100) {
		t.Fatalf("quant payload not stored")
	}

	// single form
	res = callTool(t, toolByName(t, planner, "set_goals"), `{"criteria":"docs updated"}`)
	if !strings.Contains(res.Flatten(), "goal added") {
		t.Fatalf("single-form text = %q", res.Flatten())
	}

	// missing criteria fails without poisoning the graph
	res = callTool(t, toolByName(t, planner, "set_goals"), `{"goals":[{"quant":{}}]}`)
	m = resultJSON(t, res)
	if !strings.Contains(errMsgAt(t, m, "0"), "criteria is required") {
		t.Fatalf("missing-criteria error = %v", m)
	}
	res = callTool(t, toolByName(t, planner, "set_goals"), `{}`)
	if !res.IsError || !strings.Contains(res.Flatten(), "criteria is required") {
		t.Fatalf("single missing criteria: isErr=%v text=%q", res.IsError, res.Flatten())
	}
}

// ---------------------------------------------------------------------------
// add_intent

func TestAddIntentAnchorsAndFallback(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, testPack(), st, Deps{})
	planner := g.PlannerTools()
	origin := originID(t, st)

	// a fact to derive from
	fres := callTool(t, toolByName(t, planner, "set_goals"), `{"criteria":"goal one"}`)
	goalID := idsFromResult(t, fres)[0]
	_ = goalID
	ifres := callTool(t, toolByName(t, planner, "add_intent"), `{"intents":[{"summary":"probe auth"},{"summary":"top level","priority":9}]}`)
	iids := idsFromResult(t, ifres)
	if len(iids) != 2 || iids[0] == 0 || iids[1] == 0 {
		t.Fatalf("intent ids = %v", iids)
	}
	if n := nodeByID(t, st, iids[0]); n.Kind != kindIntent || n.State != stateOpen || n.Priority != defaultPriority {
		t.Fatalf("intent[0] = %+v", n)
	}
	if p := nodeByID(t, st, iids[1]); p.Priority != 9 {
		t.Fatalf("intent[1] priority = %d, want 9", p.Priority)
	}

	// parent validation: intent cannot derive from a goal
	res := callTool(t, toolByName(t, planner, "add_intent"), fmt.Sprintf(`{"summary":"bad","parent_ids":[%d]}`, goalID))
	if !res.IsError || !strings.Contains(res.Flatten(), "cannot anchor an intent") {
		t.Fatalf("parent-kind validation: isErr=%v text=%q", res.IsError, res.Flatten())
	}
	// nonexistent parent
	res = callTool(t, toolByName(t, planner, "add_intent"), `{"summary":"bad","parent_ids":[999]}`)
	if !res.IsError || !strings.Contains(res.Flatten(), "does not exist") {
		t.Fatalf("missing parent: %q", res.Flatten())
	}

	// batch with one invalid parent keeps the valid sibling
	res = callTool(t, toolByName(t, planner, "add_intent"),
		fmt.Sprintf(`{"intents":[{"summary":"ok"},{"summary":"bad","parent_ids":[%d]}]}`, goalID))
	m := resultJSON(t, res)
	ids := idAt(t, m, "ids")
	if ids[0] == 0 || ids[1] != 0 {
		t.Fatalf("partial batch ids = %v", ids)
	}
	if !strings.Contains(errMsgAt(t, m, "1"), "cannot anchor an intent") {
		t.Fatalf("per-item error = %v", m)
	}

	// entity anchoring
	eres := callTool(t, toolByName(t, g.WorkerTools(), "insert_entities"),
		`{"entities":[{"type":"repo","payload":{"remote_url":"git@x:y.git"}}]}`)
	entID := idsFromResult(t, eres)[0]
	res = callTool(t, toolByName(t, planner, "add_intent"),
		fmt.Sprintf(`{"summary":"anchored","entity_ids":[%d, 999]}`, entID))
	if !res.IsError || !strings.Contains(res.Flatten(), "999 does not exist") {
		t.Fatalf("bad anchor: %q", res.Flatten())
	}
	if got, _ := st.AnchoredEntityIDs(context.Background(), 1, []string{kindIntent}); len(got) != 0 {
		t.Fatalf("failed intent must not anchor: %v", got)
	}
	res = callTool(t, toolByName(t, planner, "add_intent"), fmt.Sprintf(`{"summary":"anchored","entity_ids":[%d]}`, entID))
	aID := idsFromResult(t, res)[0]
	if got, _ := st.AnchoredEntityIDs(context.Background(), 1, []string{kindIntent}); len(got) != 1 || got[0] != entID {
		t.Fatalf("anchored = %v, want [%d]", got, entID)
	}
	_ = aID

	// fallback: top-level intent derives from the origin fact
	if !hasEdge(t, st, origin, relDerivedFrom, iids[1]) {
		t.Fatalf("top-level intent %d not linked to origin fact %d", iids[1], origin)
	}
}

// ---------------------------------------------------------------------------
// record_fact

func TestRecordFactBatchPartialErrorsAndOwnerFallback(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, testPack(), st, Deps{})
	planner := g.PlannerTools()

	// an intent owned by the worker
	iid := idsFromResult(t, callTool(t, toolByName(t, planner, "add_intent"), `{"summary":"explore auth"}`))[0]

	// batch default intent via the worker-scoped view pinned to the intent
	worker := g.ForWorker(iid).WorkerTools()
	res := callTool(t, toolByName(t, worker, "record_fact"), `{
		"facts":[
			{"summary":"login form present","evidence":"curl /login -> <form>","confidence":"observed"},
			{"summary":"guessed too much","evidence":"","confidence":"guessed"},
			{"summary":"probably rate limited","evidence":"429 after 10 reqs","confidence":"inferred"}
		]}`)
	m := resultJSON(t, res)
	ids := idAt(t, m, "ids")
	if ids[0] == 0 || ids[1] != 0 || ids[2] == 0 {
		t.Fatalf("ids = %v (failures must not block siblings)", ids)
	}
	if !strings.Contains(errMsgAt(t, m, "1"), `confidence must be "observed" or "inferred"`) {
		t.Fatalf("error[1] = %v", m)
	}
	f1 := nodeByID(t, st, ids[0])
	if f1.Kind != kindFact || f1.State != stateConfirmed {
		t.Fatalf("fact node = %+v", f1)
	}
	if f1.Payload["confidence"] != "observed" || f1.Payload["evidence"] == "" {
		t.Fatalf("fact payload = %v", f1.Payload)
	}
	if !hasEdge(t, st, iid, relYields, ids[0]) {
		t.Fatalf("fact %d not yielded by owner intent %d", ids[0], iid)
	}
	if !hasEdge(t, st, iid, relYields, ids[2]) {
		t.Fatalf("fact %d not yielded by owner intent", ids[2])
	}
	if wc := g.WriteCounts(); wc.Facts != 2 {
		t.Fatalf("WriteCounts.Facts = %d, want 2", wc.Facts)
	}

	// missing evidence rejected
	res = callTool(t, toolByName(t, worker, "record_fact"), `{"summary":"x","confidence":"observed"}`)
	if !res.IsError || !strings.Contains(res.Flatten(), "evidence is required") {
		t.Fatalf("missing evidence: %q", res.Flatten())
	}
	// missing confidence rejected
	res = callTool(t, toolByName(t, worker, "record_fact"), `{"summary":"x","evidence":"y"}`)
	if !res.IsError || !strings.Contains(res.Flatten(), "confidence is required") {
		t.Fatalf("missing confidence: %q", res.Flatten())
	}
	// explicit intent_id wins over owner; wrong kind rejected
	goalID := idsFromResult(t, callTool(t, toolByName(t, planner, "set_goals"), `{"criteria":"g"}`))[0]
	res = callTool(t, toolByName(t, worker, "record_fact"),
		fmt.Sprintf(`{"summary":"x","evidence":"y","confidence":"observed","intent_id":%d}`, goalID))
	if !res.IsError || !strings.Contains(res.Flatten(), "must be an intent node") {
		t.Fatalf("wrong intent kind: %q", res.Flatten())
	}
	res = callTool(t, toolByName(t, worker, "record_fact"),
		fmt.Sprintf(`{"summary":"explicit","evidence":"y","confidence":"observed","intent_id":%d}`, iid))
	fid := idsFromResult(t, res)[0]
	if !hasEdge(t, st, iid, relYields, fid) {
		t.Fatalf("explicit intent_id not linked")
	}
}

// TestForWorkerScopedOwnerInterleaving is the regression test for the
// shared-owner race (SetOwnerNode on one shared GraphTools): two worker
// sessions interleave record_fact calls WITHOUT an explicit intent_id in a
// deterministic A,B,A,B order (no sleeps, no goroutines needed). With
// per-worker scoped toolsets every fact must yield from its own session's
// intent; under the old shared mutable owner field the last pinned owner
// won and both sessions' facts were misattributed to one intent.
func TestForWorkerScopedOwnerInterleaving(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, testPack(), st, Deps{})
	planner := g.PlannerTools()
	iidA := idsFromResult(t, callTool(t, toolByName(t, planner, "add_intent"), `{"summary":"intent A"}`))[0]
	iidB := idsFromResult(t, callTool(t, toolByName(t, planner, "add_intent"), `{"summary":"intent B"}`))[0]

	wa, wb := g.ForWorker(iidA), g.ForWorker(iidB)
	fact := func(w *GraphTools, summary string) int64 {
		t.Helper()
		return idsFromResult(t, callTool(t, toolByName(t, w.WorkerTools(), "record_fact"),
			fmt.Sprintf(`{"summary":%q,"evidence":"e","confidence":"observed"}`, summary)))[0]
	}
	// Interleaved, deterministic: A, B, A, B.
	fa1, fb1, fa2, fb2 := fact(wa, "a1"), fact(wb, "b1"), fact(wa, "a2"), fact(wb, "b2")

	for _, tc := range []struct {
		intent, id  int64
		wantYielded bool
	}{
		{iidA, fa1, true}, {iidA, fa2, true},
		{iidB, fb1, true}, {iidB, fb2, true},
		{iidA, fb1, false}, {iidA, fb2, false},
		{iidB, fa1, false}, {iidB, fa2, false},
	} {
		if got := hasEdge(t, st, tc.intent, relYields, tc.id); got != tc.wantYielded {
			t.Fatalf("edge %d --yields--> %d = %v, want %v (owner attribution crossed sessions)",
				tc.intent, tc.id, got, tc.wantYielded)
		}
	}

	// WriteCounts aggregation: scoped views count into the parent's shared
	// totals, so the task-wide summary is correct from any view.
	if wc := g.WriteCounts(); wc.Facts != 4 {
		t.Fatalf("parent WriteCounts.Facts = %d, want 4 (scoped views must feed the shared counters)", wc.Facts)
	}
	if wa.WriteCounts().Facts != 4 || wb.WriteCounts().Facts != 4 {
		t.Fatalf("scoped WriteCounts.Facts = %d/%d, want 4/4 (counters are shared by design)",
			wa.WriteCounts().Facts, wb.WriteCounts().Facts)
	}
}

// ---------------------------------------------------------------------------
// report_finding

func TestReportFinding(t *testing.T) {
	st := newTestStore(t)
	var notified []string
	g := mustBuild(t, testPack(), st, Deps{NotifyFinding: func(intentID int64, summary string) {
		notified = append(notified, fmt.Sprintf("%d:%s", intentID, summary))
	}})
	planner := g.PlannerTools()
	worker := g.WorkerTools()

	iid := idsFromResult(t, callTool(t, toolByName(t, planner, "add_intent"), `{"summary":"chase sql injection"}`))[0]

	// missing required title (per pack finding schema)
	res := callTool(t, toolByName(t, worker, "report_finding"), fmt.Sprintf(`{"root_cause":"unsanitized","intent_id":%d}`, iid))
	if !res.IsError || !strings.Contains(res.Flatten(), `"title" is required`) {
		t.Fatalf("missing title: %q", res.Flatten())
	}

	// valid single form
	res = callTool(t, toolByName(t, worker, "report_finding"),
		fmt.Sprintf(`{"title":"SQLi in /search","root_cause":"string concat","intent_id":%d}`, iid))
	fid := idsFromResult(t, res)[0]
	n := nodeByID(t, st, fid)
	if n.Kind != kindFinding || n.State != stateConfirmed {
		t.Fatalf("finding node = %+v", n)
	}
	if n.Payload["title"] != "SQLi in /search" || n.Payload["root_cause"] != "string concat" {
		t.Fatalf("finding payload = %v", n.Payload)
	}
	if !hasEdge(t, st, iid, relYields, fid) {
		t.Fatalf("finding not yielded by intent")
	}
	if wc := g.WriteCounts(); wc.Findings != 1 {
		t.Fatalf("WriteCounts.Findings = %d", wc.Findings)
	}
	if len(notified) != 1 || notified[0] != fmt.Sprintf("%d:SQLi in /search", iid) {
		t.Fatalf("NotifyFinding = %v", notified)
	}

	// batch form, owner-node fallback intent, second notification
	worker = g.ForWorker(iid).WorkerTools()
	res = callTool(t, toolByName(t, worker, "report_finding"),
		`{"findings":[{"title":"A"},{"title":"B","root_cause":"x"}]}`)
	ids := idsFromResult(t, res)
	if ids[0] == 0 || ids[1] == 0 {
		t.Fatalf("batch finding ids = %v", ids)
	}
	if len(notified) != 3 {
		t.Fatalf("NotifyFinding count = %d (%v)", len(notified), notified)
	}
}

func TestReportFindingDefaultRequiredTitle(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, testPackNoFindingSchema(), st, Deps{})
	worker := g.WorkerTools()
	res := callTool(t, toolByName(t, worker, "report_finding"), `{"root_cause":"x"}`)
	if !res.IsError || !strings.Contains(res.Flatten(), `"title" is required`) {
		t.Fatalf("default {title} requirement: %q", res.Flatten())
	}
	res = callTool(t, toolByName(t, worker, "report_finding"), `{"title":"t"}`)
	if res.IsError {
		t.Fatalf("valid default-schema finding rejected: %q", res.Flatten())
	}
}

// ---------------------------------------------------------------------------
// insert_entities

func TestInsertEntities(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, testPack(), st, Deps{})
	worker := g.WorkerTools()

	res := callTool(t, toolByName(t, worker, "insert_entities"), `{
		"entities":[
			{"type":"repo","payload":{"remote_url":"git@x:y.git"}},
			{"type":"file","payload":{"repo":"y","path":"cmd/main.go"}},
			{"type":"host","payload":{"name":"x"}},
			{"type":"file"}
		]}`)
	m := resultJSON(t, res)
	ids := idAt(t, m, "ids")
	if ids[0] == 0 || ids[1] == 0 || ids[2] != 0 || ids[3] != 0 {
		t.Fatalf("entity ids = %v", ids)
	}
	if !strings.Contains(errMsgAt(t, m, "2"), "unknown entity type") {
		t.Fatalf("unknown-type error = %v", m)
	}
	if !strings.Contains(errMsgAt(t, m, "3"), "payload is required") {
		t.Fatalf("missing-payload error = %v", m)
	}
	if wc := g.WriteCounts(); wc.Entities != 2 {
		t.Fatalf("WriteCounts.Entities = %d", wc.Entities)
	}
	// dedup: identical payload returns the same id without counting again
	res = callTool(t, toolByName(t, worker, "insert_entities"),
		`{"entities":[{"type":"repo","payload":{"remote_url":"git@x:y.git"}}]}`)
	dupID := idsFromResult(t, res)[0]
	if dupID != ids[0] {
		t.Fatalf("dedup: got %d, want %d", dupID, ids[0])
	}
	if wc := g.WriteCounts(); wc.Entities != 3 { // batch counted per item incl. dup
		t.Fatalf("WriteCounts.Entities after dedup = %d", wc.Entities)
	}
}

// ---------------------------------------------------------------------------
// prove_goal

func setupGoalAndFact(t *testing.T, g *GraphTools, st *storetest.Store) (goalID, factID int64) {
	t.Helper()
	planner := g.PlannerTools()
	goalID = idsFromResult(t, callTool(t, toolByName(t, planner, "set_goals"), `{"criteria":"all tests pass"}`))[0]
	iid := idsFromResult(t, callTool(t, toolByName(t, planner, "add_intent"), `{"summary":"fix tests","parent_ids":[]}`))[0]
	factID = idsFromResult(t, callTool(t, toolByName(t, g.ForWorker(iid).WorkerTools(), "record_fact"),
		`{"summary":"fixed flaky test","evidence":"go test ./... ok","confidence":"observed"}`))[0]
	return goalID, factID
}

func TestProveGoalLLMAssertPath(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, testPackNoAutoProve(), st, Deps{Provers: nil})
	goalID, factID := setupGoalAndFact(t, g, st)

	res := callTool(t, toolByName(t, g.PlannerTools(), "prove_goal"),
		fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d,"reason":"tests green"}`, goalID, factID))
	if res.IsError {
		t.Fatalf("prove_goal failed: %q", res.Flatten())
	}
	if !strings.Contains(res.Flatten(), fmt.Sprintf("goal %d marked met", goalID)) {
		t.Fatalf("text = %q", res.Flatten())
	}
	if !strings.Contains(res.Flatten(), "TASK COMPLETE: all 1 goals met") {
		t.Fatalf("completion line missing: %q", res.Flatten())
	}
	if nodeByID(t, st, goalID).State != stateMet {
		t.Fatalf("goal state = %s", nodeByID(t, st, goalID).State)
	}
	if !hasEdge(t, st, factID, relProves, goalID) {
		t.Fatalf("evidence not linked proves")
	}
	// LLM-assert path writes NO verdict fact: only origin + evidence fact exist.
	if got := len(nodesByKind(t, st, kindFact)); got != 2 {
		t.Fatalf("fact count = %d, want 2 (origin + evidence)", got)
	}
	met, goalsMet, total, err := g.GoalMet(context.Background())
	if err != nil || !met || goalsMet != 1 || total != 1 {
		t.Fatalf("GoalMet = %v, %d, %d, %v", met, goalsMet, total, err)
	}
}

func TestProveGoalAutoProvePass(t *testing.T) {
	st := newTestStore(t)
	prover := &fakeProver{Fn: func(engine.Node, []engine.Node) (bool, string, error) {
		return true, "42 tests passing, 0 failed", nil
	}}
	g := mustBuild(t, testPack(), st, Deps{Provers: prover})
	goalID, factID := setupGoalAndFact(t, g, st)

	// a second evidence node already proving the goal must join the run
	res := callTool(t, toolByName(t, g.PlannerTools(), "prove_goal"),
		fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d}`, goalID, factID))
	if res.IsError {
		t.Fatalf("prove_goal failed: %q", res.Flatten())
	}
	if !strings.Contains(res.Flatten(), "TASK COMPLETE: all 1 goals met") {
		t.Fatalf("completion line missing: %q", res.Flatten())
	}
	if nodeByID(t, st, goalID).State != stateMet {
		t.Fatalf("goal not met")
	}
	if len(prover.Calls) != 1 || prover.Calls[0].GoalID != goalID {
		t.Fatalf("prover calls = %+v", prover.Calls)
	}
	// verdict fact written and linked proves the goal
	facts := nodesByKind(t, st, kindFact)
	var verdict *engine.Node
	for i := range facts {
		if facts[i].Origin == originProver {
			v := facts[i]
			verdict = &v
		}
	}
	if verdict == nil {
		t.Fatalf("no verdict fact written")
	}
	want := "prover tests verdict: pass — 42 tests passing, 0 failed"
	if verdict.Payload["summary"] != want {
		t.Fatalf("verdict summary = %v, want %q", verdict.Payload["summary"], want)
	}
	if verdict.Payload["confidence"] != "observed" {
		t.Fatalf("verdict confidence = %v", verdict.Payload["confidence"])
	}
	if !hasEdge(t, st, verdict.ID, relProves, goalID) {
		t.Fatalf("verdict fact %d not linked proves goal", verdict.ID)
	}
	if wc := g.WriteCounts(); wc.Facts != 2 { // evidence fact + verdict fact (origin is seeded, not a tool write)
		t.Fatalf("WriteCounts.Facts = %d", wc.Facts)
	}
}

func TestProveGoalAutoProveFailStaysOpen(t *testing.T) {
	st := newTestStore(t)
	prover := &fakeProver{Fn: func(engine.Node, []engine.Node) (bool, string, error) {
		return false, "2 tests failed: TestA, TestB", nil
	}}
	g := mustBuild(t, testPack(), st, Deps{Provers: prover})
	goalID, factID := setupGoalAndFact(t, g, st)

	res := callTool(t, toolByName(t, g.PlannerTools(), "prove_goal"),
		fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d}`, goalID, factID))
	if !res.IsError {
		t.Fatalf("rejected prove must be an error result, got: %q", res.Flatten())
	}
	if !strings.Contains(res.Flatten(), "prover rejected: 2 tests failed: TestA, TestB") {
		t.Fatalf("rejection text = %q", res.Flatten())
	}
	if !strings.Contains(res.Flatten(), "stays open") {
		t.Fatalf("rejection must tell the model the goal stays open: %q", res.Flatten())
	}
	if nodeByID(t, st, goalID).State != stateOpen {
		t.Fatalf("goal must stay open, got %s", nodeByID(t, st, goalID).State)
	}
	// verdict fact still recorded
	var verdict *engine.Node
	for _, f := range nodesByKind(t, st, kindFact) {
		if f.Origin == originProver {
			v := f
			verdict = &v
		}
	}
	if verdict == nil || !strings.Contains(verdict.Payload["summary"].(string), "verdict: fail") {
		t.Fatalf("fail verdict fact = %+v", verdict)
	}
	if !hasEdge(t, st, verdict.ID, relProves, goalID) {
		t.Fatalf("fail verdict not linked proves goal")
	}
	if met, _, _, _ := g.GoalMet(context.Background()); met {
		t.Fatal("GoalMet must be false")
	}
	// prover error (not pass) also leaves the goal open
	prover.Fn = func(engine.Node, []engine.Node) (bool, string, error) {
		return false, "", fmt.Errorf("prover binary missing")
	}
	res = callTool(t, toolByName(t, g.PlannerTools(), "prove_goal"),
		fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d}`, goalID, factID))
	if !res.IsError || !strings.Contains(res.Flatten(), "prover binary missing") {
		t.Fatalf("prover-error path: %q", res.Flatten())
	}
	if nodeByID(t, st, goalID).State != stateOpen {
		t.Fatalf("goal must stay open after prover error")
	}
}

func TestProveGoalValidation(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, testPackNoAutoProve(), st, Deps{})
	planner := g.PlannerTools()
	goalID, factID := setupGoalAndFact(t, g, st)

	for _, tc := range []struct{ input, want string }{
		{`{}`, "goal_id and evidence_id are required"},
		{fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d}`, factID, factID), "goal_id must be a goal node"},
		{fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d}`, goalID, goalID), "evidence_id must be a fact or finding node"},
		{fmt.Sprintf(`{"goal_id":%d,"evidence_id":42}`, goalID), "evidence_id must be a fact or finding node"},
	} {
		res := callTool(t, toolByName(t, planner, "prove_goal"), tc.input)
		if !res.IsError || !strings.Contains(res.Flatten(), tc.want) {
			t.Fatalf("input %s: isErr=%v text=%q want %q", tc.input, res.IsError, res.Flatten(), tc.want)
		}
	}
	if nodeByID(t, st, goalID).State != stateOpen {
		t.Fatal("validation failures must not flip the goal")
	}
}

func TestGoalMetCounts(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, testPackNoAutoProve(), st, Deps{})
	planner := g.PlannerTools()
	ids := idsFromResult(t, callTool(t, toolByName(t, planner, "set_goals"),
		`{"goals":[{"criteria":"a"},{"criteria":"b"}]}`))
	factID := idsFromResult(t, callTool(t, toolByName(t, g.WorkerTools(), "record_fact"),
		`{"summary":"s","evidence":"e","confidence":"observed"}`))[0]

	if met, m, tot, _ := g.GoalMet(context.Background()); met || m != 0 || tot != 2 {
		t.Fatalf("GoalMet initial = %v %d %d", met, m, tot)
	}
	callTool(t, toolByName(t, planner, "prove_goal"), fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d}`, ids[0], factID))
	if met, m, tot, _ := g.GoalMet(context.Background()); met || m != 1 || tot != 2 {
		t.Fatalf("GoalMet half = %v %d %d", met, m, tot)
	}
	callTool(t, toolByName(t, planner, "prove_goal"), fmt.Sprintf(`{"goal_id":%d,"evidence_id":%d}`, ids[1], factID))
	if met, m, tot, _ := g.GoalMet(context.Background()); !met || m != 2 || tot != 2 {
		t.Fatalf("GoalMet full = %v %d %d", met, m, tot)
	}
}

// ---------------------------------------------------------------------------
// graph_overview

func TestOverviewWindowsTotalsAndCoverage(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, testPackSmallCaps(), st, Deps{})
	planner := g.PlannerTools()
	origin := originID(t, st)

	// 1 goal met + 1 open
	goals := idsFromResult(t, callTool(t, toolByName(t, planner, "set_goals"),
		`{"goals":[{"criteria":"a"},{"criteria":"b"}]}`))
	// entities: 4 scoped, 1 anchored by a fact
	entIDs := idsFromResult(t, callTool(t, toolByName(t, g.WorkerTools(), "insert_entities"),
		`{"entities":[
			{"type":"repo","payload":{"remote_url":"r1"}},
			{"type":"file","payload":{"repo":"r1","path":"a.go"}},
			{"type":"file","payload":{"repo":"r1","path":"b.go"}},
			{"type":"file","payload":{"repo":"r1","path":"c.go"}}]}`))
	// intents: 3 open (priorities 1,5,9), 1 running, 2 done
	iids := idsFromResult(t, callTool(t, toolByName(t, planner, "add_intent"),
		`{"intents":[
			{"summary":"low","priority":1},
			{"summary":"mid","priority":5},
			{"summary":"high","priority":9},
			{"summary":"working","priority":5},
			{"summary":"done1"},
			{"summary":"done2"}]}`))
	_, _ = st.ClaimIntent(context.Background(), 1, iids[3], "w1")
	_, _ = st.CompareAndSetIntentState(context.Background(), 1, iids[4], stateOpen, "done")
	_, _ = st.CompareAndSetIntentState(context.Background(), 1, iids[5], stateOpen, "exhausted")

	worker := g.ForWorker(iids[4]).WorkerTools()
	facts := idsFromResult(t, callTool(t, toolByName(t, worker, "record_fact"),
		fmt.Sprintf(`{"facts":[
			{"summary":"fact1","evidence":"e","confidence":"observed","entity_ids":[%d]},
			{"summary":"fact2","evidence":"e","confidence":"inferred"},
			{"summary":"fact3","evidence":"e","confidence":"observed"}]}`, entIDs[1])))
	findings := idsFromResult(t, callTool(t, toolByName(t, worker, "report_finding"),
		`{"findings":[{"title":"F1"},{"title":"F2"}]}`))

	// prove one goal (no autoProve? this pack HAS autoProve; use a passing prover)
	prover := &fakeProver{Fn: func(engine.Node, []engine.Node) (bool, string, error) { return true, "ok", nil }}
	g2deps := Deps{Provers: prover}
	_ = g2deps
	// simpler: flip state directly via store to model a met goal
	if err := st.SetNodeState(context.Background(), 1, goals[0], stateMet); err != nil {
		t.Fatal(err)
	}

	ov, err := g.OverviewJSON(context.Background())
	if err != nil {
		t.Fatalf("OverviewJSON: %v", err)
	}
	if task, ok := ov["task"].(map[string]any); !ok || task["goal"] != "make the tests pass" {
		t.Fatalf("task block = %v", ov["task"])
	}
	goalList := ov["goals"].([]map[string]any)
	if len(goalList) != 2 {
		t.Fatalf("goals = %+v", goalList)
	}
	// newest first: goals[0]="b" (open), goals[1]="a" (met)
	if goalList[1]["criteria"] != "a" || goalList[1]["state"] != stateMet {
		t.Fatalf("goals = %+v", goalList)
	}
	if ov["frontier_open"] != 3 {
		t.Fatalf("frontier_open = %v, want 3", ov["frontier_open"])
	}
	openList := ov["open_intents"].([]map[string]any)
	if len(openList) != 2 { // cap 2
		t.Fatalf("open_intents window = %d, want cap 2", len(openList))
	}
	if openList[0]["summary"] != "high" { // priority DESC first
		t.Fatalf("frontier order wrong: %+v", openList)
	}
	if ov["running_intents"] == nil {
		t.Fatal("running_intents missing")
	}
	if len(ov["running_intents"].([]map[string]any)) != 1 {
		t.Fatalf("running_intents = %v", ov["running_intents"])
	}
	if ov["done_intents_total"] != 2 {
		t.Fatalf("done_intents_total = %v", ov["done_intents_total"])
	}
	if len(ov["recent_done_intents"].([]map[string]any)) != 1 { // cap 1
		t.Fatalf("recent_done_intents window = %v", ov["recent_done_intents"])
	}
	if ov["facts_total"] != 3 {
		t.Fatalf("facts_total = %v (origin fact excluded)", ov["facts_total"])
	}
	recentFacts := ov["recent_facts"].([]map[string]any)
	if len(recentFacts) != 2 { // cap 2 of 3
		t.Fatalf("recent_facts = %d, want cap 2", len(recentFacts))
	}
	// newest first, with from_intent + confidence (OverviewJSON returns Go
	// native types: ids are int64, not JSON float64)
	// Summaries are quoted untrusted (worker-authored injection defense).
	if !strings.Contains(recentFacts[0]["summary"].(string), "> fact3") ||
		asInt(t, recentFacts[0], "from_intent") != iids[4] {
		t.Fatalf("recent_facts[0] = %+v", recentFacts[0])
	}
	if !strings.Contains(recentFacts[0]["summary"].(string), WorkerAuthoredSummaryHeader) {
		t.Errorf("summary not demoted: %+v", recentFacts[0])
	}
	if recentFacts[1]["confidence"] != "inferred" {
		t.Fatalf("recent_facts[1] = %+v", recentFacts[1])
	}
	if ov["findings_total"] != 2 || len(ov["findings"].([]map[string]any)) != 1 {
		t.Fatalf("findings window/total = %v / %v", ov["findings"], ov["findings_total"])
	}
	f0 := ov["findings"].([]map[string]any)[0]
	if !strings.Contains(f0["title"].(string), "> F2") || asInt(t, f0, "from_intent") != iids[4] {
		t.Fatalf("findings[0] = %+v", f0)
	}
	metrics := ov["metrics"].(map[string]any)["coverage"].(map[string]any)
	if metrics["scoped"] != 4 || metrics["anchored"] != 1 || metrics["pct"] != 25.0 {
		t.Fatalf("coverage = %v", metrics)
	}
	_ = origin
	_ = facts
	_ = findings
}

func TestOverviewZeroCoverage(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, testPack(), st, Deps{})
	ov, err := g.OverviewJSON(context.Background())
	if err != nil {
		t.Fatalf("OverviewJSON: %v", err)
	}
	metrics := ov["metrics"].(map[string]any)["coverage"].(map[string]any)
	if metrics["pct"] != nil || metrics["scoped"] != 0 {
		t.Fatalf("empty-scope coverage = %v", metrics)
	}
}

// ---------------------------------------------------------------------------
// node_detail

func TestNodeDetail(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, testPack(), st, Deps{})
	planner := g.PlannerTools()

	goalID := idsFromResult(t, callTool(t, toolByName(t, planner, "set_goals"), `{"criteria":"a"}`))[0]
	iid := idsFromResult(t, callTool(t, toolByName(t, planner, "add_intent"), `{"summary":"i"}`))[0]
	worker := g.ForWorker(iid).WorkerTools()
	factID := idsFromResult(t, callTool(t, toolByName(t, worker, "record_fact"),
		`{"summary":"s","detail":"d","evidence":"e","confidence":"observed"}`))[0]

	res := callTool(t, toolByName(t, worker, "node_detail"), fmt.Sprintf(`{"id":%d}`, factID))
	m := resultJSON(t, res)
	if m["kind"] != kindFact || m["state"] != stateConfirmed {
		t.Fatalf("node_detail = %v", m)
	}
	payload := m["payload"].(map[string]any)
	if payload["evidence"] != "e" || payload["detail"] != "d" {
		t.Fatalf("payload = %v", payload)
	}
	kids := m["children"].([]any)
	if len(kids) != 0 {
		t.Fatalf("fact children = %v", kids)
	}
	parents := m["parents"].([]any)
	if len(parents) != 1 || parents[0].(map[string]any)["rel"] != relYields {
		t.Fatalf("fact parents = %v", parents)
	}

	res = callTool(t, toolByName(t, planner, "node_detail"), fmt.Sprintf(`{"id":%d}`, iid))
	m = resultJSON(t, res)
	if len(m["children"].([]any)) != 1 { // yields fact
		t.Fatalf("intent children = %v", m["children"])
	}

	res = callTool(t, toolByName(t, planner, "node_detail"), `{"id":4242}`)
	if !res.IsError || !strings.Contains(res.Flatten(), "not found") {
		t.Fatalf("missing node: %q", res.Flatten())
	}
	_ = goalID
}

// ---------------------------------------------------------------------------
// role binding

func toolNames(tools []tool.CoreTool) []string {
	out := make([]string, 0, len(tools))
	for _, tl := range tools {
		out = append(out, tl.Name())
	}
	return out
}

func TestRoleFiltering(t *testing.T) {
	g := mustBuild(t, testPack(), newTestStore(t), Deps{})

	planner := toolNames(g.PlannerTools())
	wantPlanner := []string{"graph_overview", "set_goals", "add_intent", "prove_goal", "list_facts", "node_detail"}
	if strings.Join(planner, ",") != strings.Join(wantPlanner, ",") {
		t.Fatalf("planner tools = %v, want %v (registered graph tools bound in role order; non-graph names skipped, order preserved)", planner, wantPlanner)
	}
	worker := toolNames(g.WorkerTools())
	wantWorker := []string{"record_fact", "report_finding", "insert_entities", "node_detail"}
	if strings.Join(worker, ",") != strings.Join(wantWorker, ",") {
		t.Fatalf("worker tools = %v, want %v", worker, wantWorker)
	}
	main := toolNames(g.MainTools())
	wantMain := []string{"node_detail", "graph_overview"}
	if strings.Join(main, ",") != strings.Join(wantMain, ",") {
		t.Fatalf("main tools = %v, want %v", main, wantMain)
	}

	// behavioral flags: read tools read-only + concurrency-safe; writes neither.
	ov := toolByName(t, g.PlannerTools(), "graph_overview")
	if !ov.IsReadOnly(nil) || !ov.IsConcurrencySafe(nil) {
		t.Fatal("graph_overview must be read-only + concurrency-safe")
	}
	rf := toolByName(t, g.WorkerTools(), "record_fact")
	if rf.IsReadOnly(nil) || rf.IsConcurrencySafe(nil) {
		t.Fatal("record_fact must be a gated write tool")
	}
	if d := rf.CheckPermissions(context.Background(), nil, permission.Context{}); d.Behavior != permission.Allow {
		t.Fatal("graph tools must self-allow (guard layer governs real actions)")
	}
}

// TestMainToolsBaselineWhenPackDeclaresNone: a pack whose main role binds no
// tools still yields the chat baseline (read tools + set_goals/add_intent) —
// the resume contract requires the main agent to write new work into the
// graph. Packs that declare explicit main bindings are honored as-is.
func TestMainToolsBaselineWhenPackDeclaresNone(t *testing.T) {
	st := newTestStore(t)
	p := testPack()
	for i := range p.Roles {
		if p.Roles[i].Key == "main" {
			p.Roles[i].Tools = nil
		}
	}
	g := mustBuild(t, p, st, Deps{})
	names := map[string]bool{}
	for _, tl := range g.MainTools() {
		names[tl.Name()] = true
	}
	for _, want := range []string{"graph_overview", "list_facts", "node_detail", "set_goals", "add_intent"} {
		if !names[want] {
			t.Errorf("baseline MainTools missing %q: %v", want, names)
		}
	}
	if names["prove_goal"] {
		t.Errorf("baseline MainTools should not carry prove_goal (planner-owned)")
	}

	// Explicit bindings win over the baseline.
	g2 := mustBuild(t, testPack(), st, Deps{})
	names2 := map[string]bool{}
	for _, tl := range g2.MainTools() {
		names2[tl.Name()] = true
	}
	if names2["set_goals"] || !names2["node_detail"] {
		t.Errorf("explicit main bindings not honored: %v", names2)
	}
}

// Regression (v1.0.0 self-audit observation): findings all landed at
// priority 5 with the real severity buried in the payload — the overview
// window ranked by recency alone, so a HIGH finding scrolled out behind
// fresh INFO ones. Severity now maps onto node priority at report time and
// the window ranks by priority desc, then newest.
func TestFindingSeverityDrivesWindowRanking(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	g := mustBuild(t, testPack(), st, Deps{})
	intent, err := st.AddNode(ctx, 1, "intent", map[string]any{"summary": "sweep"}, 5, "done", "worker")
	if err != nil {
		t.Fatal(err)
	}
	// Older HIGH finding, newer INFO finding.
	hiID, err := g.reportOneFinding(ctx, map[string]any{
		"title": "hardcoded credential", "severity": "high",
		"intent_id": intent,
	}, intent, "worker")
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	loID, err := g.reportOneFinding(ctx, map[string]any{
		"title": "typo in comment", "severity": "info",
		"intent_id": intent,
	}, intent, "worker")
	if err != nil {
		t.Fatal(err)
	}
	hi, err := st.GetNode(ctx, 1, hiID)
	if err != nil {
		t.Fatal(err)
	}
	lo, err := st.GetNode(ctx, 1, loID)
	if err != nil {
		t.Fatal(err)
	}
	if hi.Priority <= lo.Priority {
		t.Fatalf("priorities: high=%d info=%d — severity must map onto priority", hi.Priority, lo.Priority)
	}

	ov, err := g.OverviewJSON(ctx)
	if err != nil {
		t.Fatal(err)
	}
	fw := ov["findings"].([]map[string]any)
	if len(fw) != 2 {
		t.Fatalf("findings window = %d, want 2", len(fw))
	}
	if fw[0]["severity"] != "high" {
		t.Fatalf("window[0] = %v, want the HIGH finding first", fw[0])
	}
	if fw[0]["priority"].(int) <= fw[1]["priority"].(int) {
		t.Errorf("window not ranked by priority: %v then %v", fw[0]["priority"], fw[1]["priority"])
	}

	// Unknown severity → neutral default, not a panic and not ranked high.
	if _, err := g.reportOneFinding(ctx, map[string]any{
		"title": "no severity declared", "intent_id": intent,
	}, intent, "worker"); err != nil {
		t.Fatal(err)
	}
}
