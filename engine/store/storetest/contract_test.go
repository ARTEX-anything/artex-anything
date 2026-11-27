package storetest

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/artex-anything/artex-anything/engine/store"

	_ "github.com/artex-anything/artex-anything/engine/store/sqlite" // register the sqlite driver
	"github.com/artex-anything/artex-anything/pack"
)

// contract_test.go: the Stage-A store contract regressions (ListTasks,
// DeleteTask, TailActivity, usage ledger, approvals) run against EVERY
// GraphStore implementation — the in-memory fake above and the real sqlite
// store — so the two can never drift. A new implementation joins by being
// added to newContractStores.

// contractPack is the minimal pack the sqlite store needs (one hard-identity
// entity type for the DeleteTask entity-unref assertions).
func contractPack() *pack.Pack {
	return &pack.Pack{
		Name:    "contract-test",
		Version: "0.1.0",
		Domain: pack.DomainSpec{
			Entities: []pack.EntityType{
				{Name: "host", DedupKey: []string{"hostname"}},
			},
		},
	}
}

// newContractStores returns every GraphStore implementation under test.
func newContractStores(t *testing.T) map[string]store.GraphStore {
	t.Helper()
	st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "contract.db"), contractPack())
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return map[string]store.GraphStore{
		"fake":   New(),
		"sqlite": st,
	}
}

// mustTask creates a task and fails the test on error.
func mustTask(t *testing.T, ctx context.Context, s store.GraphStore, goal string) int64 {
	t.Helper()
	task, err := s.CreateTask(ctx, "contract-test", goal, "")
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	return task.ID
}

// TestContractListTasks covers the status filter, id DESC order, and limit.
func TestContractListTasks(t *testing.T) {
	ctx := context.Background()
	for name, s := range newContractStores(t) {
		t.Run(name, func(t *testing.T) {
			ids := []int64{
				mustTask(t, ctx, s, "one"),
				mustTask(t, ctx, s, "two"),
				mustTask(t, ctx, s, "three"),
			}
			if err := s.SetTaskStatus(ctx, ids[1], "running"); err != nil {
				t.Fatal(err)
			}
			if err := s.SetTaskStatus(ctx, ids[2], "done"); err != nil {
				t.Fatal(err)
			}

			// All tasks, newest first (id DESC).
			all, err := s.ListTasks(ctx, "", 0)
			if err != nil {
				t.Fatalf("ListTasks(all): %v", err)
			}
			if len(all) != 3 {
				t.Fatalf("ListTasks(all) = %d tasks, want 3", len(all))
			}
			for i := 1; i < len(all); i++ {
				if all[i-1].ID <= all[i].ID {
					t.Fatalf("ListTasks order = %v, want id DESC", all)
				}
			}

			// Status filter.
			running, err := s.ListTasks(ctx, "running", 0)
			if err != nil {
				t.Fatalf("ListTasks(running): %v", err)
			}
			if len(running) != 1 || running[0].ID != ids[1] {
				t.Fatalf("ListTasks(running) = %+v, want only task %d", running, ids[1])
			}

			// Limit keeps the newest.
			top, err := s.ListTasks(ctx, "", 1)
			if err != nil {
				t.Fatalf("ListTasks(limit): %v", err)
			}
			if len(top) != 1 || top[0].ID != ids[2] {
				t.Fatalf("ListTasks(limit 1) = %+v, want newest task %d", top, ids[2])
			}

			// No task matches an unused status.
			if none, _ := s.ListTasks(ctx, "failed", 0); len(none) != 0 {
				t.Fatalf("ListTasks(failed) = %+v, want empty", none)
			}
		})
	}
}

// TestContractDeleteTaskCascade: after DeleteTask the task and everything
// hanging off it is gone (nodes, edges, activity, anchors, approvals), a
// shared entity survives with the task removed from its scope, and an
// entity scoped only to the deleted task is deleted with it.
func TestContractDeleteTaskCascade(t *testing.T) {
	ctx := context.Background()
	for name, s := range newContractStores(t) {
		t.Run(name, func(t *testing.T) {
			doomed := mustTask(t, ctx, s, "delete me")
			keeper := mustTask(t, ctx, s, "keep me")

			// Nodes on both tasks.
			doomedNode, err := s.AddNode(ctx, doomed, "intent", map[string]any{"summary": "doomed work"}, 0, "open", "planner")
			if err != nil {
				t.Fatal(err)
			}
			doomedNode2, err := s.AddNode(ctx, doomed, "intent", map[string]any{"summary": "more doomed work"}, 0, "open", "planner")
			if err != nil {
				t.Fatal(err)
			}
			keeperNode, err := s.AddNode(ctx, keeper, "intent", map[string]any{"summary": "kept work"}, 0, "open", "planner")
			if err != nil {
				t.Fatal(err)
			}
			// Edge + anchor + activity + approval on the doomed task.
			if err := s.Link(ctx, doomed, doomedNode, "spawns", doomedNode2); err != nil {
				t.Fatal(err)
			}
			shared, err := s.UpsertEntity(ctx, doomed, "host", map[string]any{"hostname": "shared.example"})
			if err != nil {
				t.Fatal(err)
			}
			orphan, err := s.UpsertEntity(ctx, doomed, "host", map[string]any{"hostname": "orphan.example"})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Anchor(ctx, doomed, doomedNode, shared); err != nil {
				t.Fatal(err)
			}
			if err := s.Anchor(ctx, doomed, doomedNode, orphan); err != nil {
				t.Fatal(err)
			}
			if _, err := s.AppendActivity(ctx, doomed, doomedNode, "w", "round", "", "doomed round", ""); err != nil {
				t.Fatal(err)
			}
			approvalID, err := s.CreateApproval(ctx, doomed, "deploy", "{}", time.Now().Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			// The shared entity is also scoped into the keeper task (dedup
			// returns the same id; the upsert re-scopes it into keeper).
			gotSame, err := s.UpsertEntity(ctx, keeper, "host", map[string]any{"hostname": "shared.example"})
			if err != nil {
				t.Fatal(err)
			}
			if gotSame != shared {
				t.Fatalf("shared entity dedup broke: %d != %d", gotSame, shared)
			}

			if err := s.DeleteTask(ctx, doomed); err != nil {
				t.Fatalf("DeleteTask: %v", err)
			}

			// Task gone.
			if _, err := s.GetTask(ctx, doomed); err == nil {
				t.Fatal("GetTask(deleted) must error")
			}
			// Nodes gone.
			if _, err := s.GetNode(ctx, doomed, doomedNode); err == nil {
				t.Fatal("GetNode(deleted task) must error")
			}
			if _, err := s.GetNode(ctx, keeper, keeperNode); err != nil {
				t.Fatalf("keeper node must survive: %v", err)
			}
			// Edges gone (zero orphans) on the deleted task; keeper untouched.
			if edges, _ := s.EdgesTouching(ctx, doomed, doomedNode); len(edges) != 0 {
				t.Fatalf("edges of deleted task survived: %+v", edges)
			}
			if edges, _ := s.EdgesTouching(ctx, keeper, keeperNode); len(edges) != 0 {
				t.Fatalf("keeper task has stray edges: %+v", edges)
			}
			// Activity gone (replay from start yields nothing).
			if rows, _ := s.TailActivity(ctx, doomed, 0, 0); len(rows) != 0 {
				t.Fatalf("activity of deleted task survived: %+v", rows)
			}
			// Anchors gone.
			if anchors, _ := s.AnchoredEntityIDs(ctx, doomed, []string{"fact"}); len(anchors) != 0 {
				t.Fatalf("anchors of deleted task survived: %v", anchors)
			}
			// Approvals gone.
			if pending, _ := s.PendingApprovals(ctx, doomed); len(pending) != 0 {
				t.Fatalf("approvals of deleted task survived: %+v", pending)
			}
			if _, err := s.ApprovalResult(ctx, doomed, approvalID); err == nil {
				t.Fatal("ApprovalResult on deleted task must error")
			}
			// Entities: the orphan is deleted, the shared entity survives and
			// stays scoped to the keeper.
			if _, err := s.GetEntity(ctx, orphan); err == nil {
				t.Fatal("entity scoped only to the deleted task must be deleted")
			}
			kept, err := s.GetEntity(ctx, shared)
			if err != nil {
				t.Fatalf("shared entity must survive: %v", err)
			}
			if kept.Payload["hostname"] != "shared.example" {
				t.Fatalf("shared entity payload corrupted: %+v", kept.Payload)
			}
			inScope, err := s.ListEntitiesInScope(ctx, keeper)
			if err != nil {
				t.Fatal(err)
			}
			if len(inScope) != 1 || inScope[0].ID != shared {
				t.Fatalf("keeper scope = %+v, want only entity %d", inScope, shared)
			}

			// Deleting a missing task errors.
			if err := s.DeleteTask(ctx, 99999); err == nil {
				t.Fatal("DeleteTask(missing) must error")
			}
		})
	}
}

// TestContractTailActivity covers id ASC ordering, afterID resume (SSE
// backlog semantics), the limit, and task isolation.
func TestContractTailActivity(t *testing.T) {
	ctx := context.Background()
	for name, s := range newContractStores(t) {
		t.Run(name, func(t *testing.T) {
			taskID := mustTask(t, ctx, s, "tail me")
			other := mustTask(t, ctx, s, "other task")
			var ids []int64
			for i := 0; i < 5; i++ {
				id, err := s.AppendActivity(ctx, taskID, 0, "w", "round", "", "row", "")
				if err != nil {
					t.Fatal(err)
				}
				ids = append(ids, id)
			}
			if _, err := s.AppendActivity(ctx, other, 0, "w", "round", "", "other", ""); err != nil {
				t.Fatal(err)
			}

			// From the start: all five, ascending.
			rows, err := s.TailActivity(ctx, taskID, 0, 0)
			if err != nil {
				t.Fatalf("TailActivity(from start): %v", err)
			}
			if len(rows) != 5 {
				t.Fatalf("TailActivity(from start) = %d rows, want 5", len(rows))
			}
			for i, r := range rows {
				if r.ID != ids[i] {
					t.Fatalf("row %d id = %d, want %d (must be id ASC)", i, r.ID, ids[i])
				}
				if r.Kind != "round" || r.Worker != "w" || r.Summary != "row" {
					t.Fatalf("row %d = %+v, want the appended row", i, r)
				}
				if r.CreatedAt.IsZero() {
					t.Fatalf("row %d has zero CreatedAt", i)
				}
			}

			// Last-Event-ID resume: strictly after ids[1].
			rows, err = s.TailActivity(ctx, taskID, ids[1], 0)
			if err != nil {
				t.Fatalf("TailActivity(after %d): %v", ids[1], err)
			}
			if len(rows) != 3 || rows[0].ID != ids[2] {
				t.Fatalf("TailActivity(after) = %+v, want rows %v", rows, ids[2:])
			}

			// Limit.
			rows, _ = s.TailActivity(ctx, taskID, 0, 2)
			if len(rows) != 2 || rows[0].ID != ids[0] || rows[1].ID != ids[1] {
				t.Fatalf("TailActivity(limit 2) = %+v, want first two rows", rows)
			}

			// Task isolation: exactly the other task's single row.
			rows, _ = s.TailActivity(ctx, other, 0, 0)
			if len(rows) != 1 {
				t.Fatalf("TailActivity(other) = %+v, want exactly 1 row", rows)
			}

			// Unknown task → no rows, no error.
			if rows, err := s.TailActivity(ctx, 99999, 0, 0); err != nil || len(rows) != 0 {
				t.Fatalf("TailActivity(unknown task) = %+v, %v", rows, err)
			}
		})
	}
}

// TestContractUsageLedger: AppendUsage writes kind="usage" activity rows
// (one ledger, one replay path) and UsageTotals aggregates tokens,
// per-worker and per-model, the per-role input/output splits, and the count
// of rows whose provider reported no input count.
func TestContractUsageLedger(t *testing.T) {
	ctx := context.Background()
	for name, s := range newContractStores(t) {
		t.Run(name, func(t *testing.T) {
			taskID := mustTask(t, ctx, s, "spend tokens")

			if err := s.AppendUsage(ctx, taskID, 0, "worker-0", "model-a", 100, 40, 10); err != nil {
				t.Fatalf("AppendUsage: %v", err)
			}
			if err := s.AppendUsage(ctx, taskID, 0, "worker-0", "model-a", 200, 60, 0); err != nil {
				t.Fatalf("AppendUsage: %v", err)
			}
			if err := s.AppendUsage(ctx, taskID, 0, "worker-1", "model-b", 50, 20, 5); err != nil {
				t.Fatalf("AppendUsage: %v", err)
			}

			totals, err := s.UsageTotals(ctx, taskID)
			if err != nil {
				t.Fatalf("UsageTotals: %v", err)
			}
			if totals.InputTokens != 350 || totals.OutputTokens != 120 || totals.CacheReadTokens != 15 {
				t.Fatalf("totals = %+v, want in=350 out=120 cache=15", totals)
			}
			if totals.ByWorker["worker-0"] != 400 || totals.ByWorker["worker-1"] != 70 {
				t.Fatalf("ByWorker = %+v, want worker-0=400 worker-1=70", totals.ByWorker)
			}
			if totals.ByModel["model-a"] != 400 || totals.ByModel["model-b"] != 70 {
				t.Fatalf("ByModel = %+v, want model-a=400 model-b=70", totals.ByModel)
			}
			// Per-role splits: input/output/cache-read per worker.
			w0, w1 := totals.ByWorkerSplit["worker-0"], totals.ByWorkerSplit["worker-1"]
			if w0.Input != 300 || w0.Output != 100 || w0.CacheRead != 10 {
				t.Fatalf("ByWorkerSplit[worker-0] = %+v, want in=300 out=100 cache=10", w0)
			}
			if w1.Input != 50 || w1.Output != 20 || w1.CacheRead != 5 {
				t.Fatalf("ByWorkerSplit[worker-1] = %+v, want in=50 out=20 cache=5", w1)
			}
			// AppendUsage rows carry no input-reported attestation, so every
			// legacy row counts as input-unreported (honest: unknown, not free).
			if totals.InputUnreported != 3 {
				t.Fatalf("InputUnreported = %d, want 3 (AppendUsage rows attest nothing)", totals.InputUnreported)
			}

			// The ledger is the activity log: usage rows replay through
			// TailActivity with kind "usage".
			rows, err := s.TailActivity(ctx, taskID, 0, 0)
			if err != nil || len(rows) != 3 {
				t.Fatalf("usage rows via TailActivity = %d rows, err %v; want 3", len(rows), err)
			}
			for _, r := range rows {
				if r.Kind != "usage" {
					t.Fatalf("row kind = %q, want usage", r.Kind)
				}
			}

			// Usage on another task does not leak in; a task with no usage
			// reports zero totals.
			other := mustTask(t, ctx, s, "no usage")
			zero, err := s.UsageTotals(ctx, other)
			if err != nil {
				t.Fatalf("UsageTotals(other): %v", err)
			}
			if zero.InputTokens != 0 || zero.OutputTokens != 0 || zero.CacheReadTokens != 0 ||
				len(zero.ByWorker) != 0 || len(zero.ByModel) != 0 ||
				len(zero.ByWorkerSplit) != 0 || zero.InputUnreported != 0 {
				t.Fatalf("zero task totals = %+v, want all zero", zero)
			}
		})
	}
}

// TestContractApprovalsStateMachine: create pending → visible in
// PendingApprovals → DecideApproval CASes pending→approved with the reason
// → visible in ApprovalResult → deciding again errors → a denied decision
// round-trips too, and the timeout field survives the round-trip.
func TestContractApprovalsStateMachine(t *testing.T) {
	ctx := context.Background()
	for name, s := range newContractStores(t) {
		t.Run(name, func(t *testing.T) {
			taskID := mustTask(t, ctx, s, "needs approval")
			other := mustTask(t, ctx, s, "other task")

			timeoutAt := time.Now().Add(5 * time.Minute).Truncate(time.Second)
			id, err := s.CreateApproval(ctx, taskID, "deploy", `{"env":"prod"}`, timeoutAt)
			if err != nil {
				t.Fatalf("CreateApproval: %v", err)
			}
			if id <= 0 {
				t.Fatalf("CreateApproval id = %d, want > 0", id)
			}

			// Pending list shows it, with the timeout round-tripped.
			pending, err := s.PendingApprovals(ctx, taskID)
			if err != nil {
				t.Fatalf("PendingApprovals: %v", err)
			}
			if len(pending) != 1 || pending[0].ID != id {
				t.Fatalf("PendingApprovals = %+v, want only approval %d", pending, id)
			}
			if pending[0].Status != "pending" || pending[0].Tool != "deploy" || pending[0].Input != `{"env":"prod"}` {
				t.Fatalf("pending approval = %+v", pending[0])
			}
			if !pending[0].TimeoutAt.Equal(timeoutAt) {
				t.Fatalf("TimeoutAt = %v, want %v (must round-trip)", pending[0].TimeoutAt, timeoutAt)
			}
			if pending[0].CreatedAt.IsZero() {
				t.Fatal("CreatedAt must be set")
			}

			// Approval approval.
			if err := s.DecideApproval(ctx, id, true, "ship it"); err != nil {
				t.Fatalf("DecideApproval(approve): %v", err)
			}
			res, err := s.ApprovalResult(ctx, taskID, id)
			if err != nil {
				t.Fatalf("ApprovalResult: %v", err)
			}
			if res.Status != "approved" || res.Reason != "ship it" {
				t.Fatalf("result = %+v, want approved with reason", res)
			}

			// Decided is final: deciding again errors, the pending list is
			// empty, and the outcome stays.
			if err := s.DecideApproval(ctx, id, false, "too late"); err == nil {
				t.Fatal("DecideApproval on a decided approval must error")
			}
			if pending, _ := s.PendingApprovals(ctx, taskID); len(pending) != 0 {
				t.Fatalf("PendingApprovals after decision = %+v, want empty", pending)
			}
			if res, _ := s.ApprovalResult(ctx, taskID, id); res.Status != "approved" {
				t.Fatalf("second decision overwrote the first: %+v", res)
			}

			// Denial round-trips the same way.
			denyID, err := s.CreateApproval(ctx, taskID, "drop_db", "{}", time.Now().Add(time.Minute))
			if err != nil {
				t.Fatal(err)
			}
			if err := s.DecideApproval(ctx, denyID, false, "never"); err != nil {
				t.Fatalf("DecideApproval(deny): %v", err)
			}
			if res, _ := s.ApprovalResult(ctx, taskID, denyID); res.Status != "denied" || res.Reason != "never" {
				t.Fatalf("denied result = %+v, want denied/never", res)
			}

			// Task isolation and missing ids error.
			if _, err := s.ApprovalResult(ctx, other, id); err == nil {
				t.Fatal("ApprovalResult from another task must error")
			}
			if _, err := s.ApprovalResult(ctx, taskID, 99999); err == nil {
				t.Fatal("ApprovalResult(missing) must error")
			}
			if err := s.DecideApproval(ctx, 99999, true, ""); err == nil {
				t.Fatal("DecideApproval(missing) must error")
			}
		})
	}
}

// TestContractIntentPauseLifecycle covers the `paused` supervision side-state
// (ported from ARTEX's intent FSM): the CAS matrix around paused, the
// HasActiveIntent semantics (a paused intent keeps the task active), and
// Frontier exclusion (a paused intent is not claimable). Runs against every
// implementation so the SQL and the fake can never drift.
func TestContractIntentPauseLifecycle(t *testing.T) {
	ctx := context.Background()
	for name, s := range newContractStores(t) {
		t.Run(name, func(t *testing.T) {
			taskID := mustTask(t, ctx, s, "pause me")
			iid, err := s.AddNode(ctx, taskID, "intent", map[string]any{"summary": "long work"}, 0, "open", "planner")
			if err != nil {
				t.Fatal(err)
			}

			// open → running (claim) → paused.
			if ok, err := s.ClaimIntent(ctx, taskID, iid, "worker-0"); err != nil || !ok {
				t.Fatalf("claim: ok=%v err=%v", ok, err)
			}
			if ok, err := s.CompareAndSetIntentState(ctx, taskID, iid, "running", "paused"); err != nil || !ok {
				t.Fatalf("CAS running→paused: ok=%v err=%v", ok, err)
			}
			// A stale running→paused loses.
			if ok, _ := s.CompareAndSetIntentState(ctx, taskID, iid, "running", "paused"); ok {
				t.Fatal("stale CAS running→paused must lose")
			}
			// A paused intent alone keeps the task active (no goalless settle).
			if active, err := s.HasActiveIntent(ctx, taskID); err != nil || !active {
				t.Fatalf("HasActiveIntent with only a paused intent = %v (err %v), want true", active, err)
			}
			// Frontier never serves paused intents.
			if front, err := s.Frontier(ctx, taskID, 10); err != nil || len(front) != 0 {
				t.Fatalf("Frontier with a paused intent = %d nodes (err %v), want 0", len(front), err)
			}

			// paused → open (resume to the frontier) → claimable again.
			if ok, err := s.CompareAndSetIntentState(ctx, taskID, iid, "paused", "open"); err != nil || !ok {
				t.Fatalf("CAS paused→open: ok=%v err=%v", ok, err)
			}
			if front, err := s.Frontier(ctx, taskID, 10); err != nil || len(front) != 1 || front[0].ID != iid {
				t.Fatalf("Frontier after resume = %+v (err %v), want the resumed intent", front, err)
			}
			if ok, _ := s.ClaimIntent(ctx, taskID, iid, "worker-1"); !ok {
				t.Fatal("resumed intent must be claimable")
			}

			// paused → running (detached chat resume; never through open).
			if ok, err := s.CompareAndSetIntentState(ctx, taskID, iid, "running", "paused"); err != nil || !ok {
				t.Fatalf("re-pause: ok=%v err=%v", ok, err)
			}
			if ok, err := s.CompareAndSetIntentState(ctx, taskID, iid, "paused", "running"); err != nil || !ok {
				t.Fatalf("CAS paused→running: ok=%v err=%v", ok, err)
			}

			// running → paused → stopped (task settle sweep) leaves the task
			// inactive; a stale paused→stopped loses.
			if ok, _ := s.CompareAndSetIntentState(ctx, taskID, iid, "running", "paused"); !ok {
				t.Fatal("pause again")
			}
			if ok, err := s.CompareAndSetIntentState(ctx, taskID, iid, "paused", "stopped"); err != nil || !ok {
				t.Fatalf("CAS paused→stopped: ok=%v err=%v", ok, err)
			}
			if ok, _ := s.CompareAndSetIntentState(ctx, taskID, iid, "paused", "stopped"); ok {
				t.Fatal("stale CAS paused→stopped must lose")
			}
			if active, _ := s.HasActiveIntent(ctx, taskID); active {
				t.Fatal("stopped intent → HasActiveIntent=false")
			}
		})
	}
}

// TestContractCloseIdempotent: Close is safe to call more than once and on
// every implementation.
func TestContractCloseIdempotent(t *testing.T) {
	for name, s := range newContractStores(t) {
		t.Run(name, func(t *testing.T) {
			if err := s.Close(); err != nil {
				t.Fatalf("first Close: %v", err)
			}
			if err := s.Close(); err != nil {
				t.Fatalf("second Close: %v", err)
			}
		})
	}
}

// TestContractAppendAfterClose: writes after Close return a "store closed"
// error on every implementation — never a panic, never a silent success.
func TestContractAppendAfterClose(t *testing.T) {
	for name, s := range newContractStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			taskID := mustTask(t, ctx, s, "close me")
			if err := s.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if _, err := s.AppendActivity(ctx, taskID, 0, "w", "note", "", "after close", ""); err == nil {
				t.Fatal("AppendActivity after Close must error")
			} else if !strings.Contains(err.Error(), "store closed") {
				t.Fatalf("AppendActivity after Close = %v, want a 'store closed' error", err)
			}
		})
	}
}

// TestContractSearchActivityLiteral: search matches user text literally —
// % and _ in the query are not silently treated as wildcards (the sqlite
// side escapes via LIKE ... ESCAPE '\'; the fake is literal by nature).
func TestContractSearchActivityLiteral(t *testing.T) {
	for name, s := range newContractStores(t) {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			taskID := mustTask(t, ctx, s, "literal search")
			nodeID, err := s.AddNode(ctx, taskID, "intent", nil, 0, "open", "planner")
			if err != nil {
				t.Fatal(err)
			}
			for _, summary := range []string{"cost was 100%", "cost was 1000 units"} {
				if _, err := s.AppendActivity(ctx, taskID, nodeID, "w", "tool_use", "probe", summary, ""); err != nil {
					t.Fatal(err)
				}
			}
			hits, err := s.SearchActivity(ctx, taskID, "100%", 0, 50)
			if err != nil {
				t.Fatalf("SearchActivity(100%%): %v", err)
			}
			if len(hits) != 1 || hits[0].Summary != "cost was 100%" {
				t.Fatalf("SearchActivity(100%%) = %+v, want only the literal row (wildcard must not be injected)", hits)
			}
			if hits, _ := s.SearchActivity(ctx, taskID, "100", 0, 50); len(hits) != 2 {
				t.Fatalf("SearchActivity(100) = %+v, want substring semantics over both rows", hits)
			}
		})
	}
}
