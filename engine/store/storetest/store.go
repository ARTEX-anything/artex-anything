// Package storetest provides the canonical in-memory fake implementing the
// frozen store.GraphStore contract, shared by every engine test suite that
// needs a store (graphtools, loop, and future packages) — one implementation
// instead of a hand-rolled copy per package.
//
// It is TEST INFRASTRUCTURE, not product code: it is deliberately outside
// the frozen Phase-2 surface and may evolve as tests need, without touching
// the store contract. Production code must never import it.
//
// Semantics modeled honestly (mirroring the sqlite implementation):
//   - Id namespaces are per-kind monotonic counters (tasks, nodes, entities,
//     activity records each count from 1; ids across kinds may coincide).
//   - Payloads are deep-copied on write and on read (JSON round-trip), the
//     same isolation a serialization store gives: callers can never alias
//     maps into or out of the store.
//   - CAS is honest: ClaimIntent and CompareAndSetIntentState succeed only
//     on the expected current state; anything else reports (false, nil),
//     unknown ids report an error.
//   - Ordering is deterministic: ListByKind / NodesByKind / frontier order
//     by id ASC; Frontier orders priority DESC then id ASC (the frozen
//     contract); AnchoredEntityIDs returns deduped, ascending ids.
//   - Link is idempotent; Anchor is idempotent and requires the entity to
//     exist; UpsertEntity dedups on equal type + equal payload (the
//     advisory soft-identity match) and (re)scopes the entity into the task
//     on every upsert, matching the AddAutoScope contract in store.go.
//
// Scripted behavior (fail-injection) goes through Hooks; leave the struct
// zero to get the honest defaults above.
package storetest

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store"
)

// Hooks inject scripted behavior for specific tests. All fields optional;
// nil keeps the honest default behavior.
type Hooks struct {
	// ClaimConflict, when non-nil, is consulted before the default claim
	// CAS; returning true forces the claim to LOSE the race ((false, nil)),
	// e.g. to test first-writer-wins under contention.
	ClaimConflict func(id int64, owner string) bool
	// SetIntentStateConflict, when non-nil, is consulted before the default
	// intent-state CAS; returning true forces the CAS to report (false, nil)
	// without applying the transition.
	SetIntentStateConflict func(id int64, expected, next string) bool
	// SetTaskStatus, when non-nil, is consulted before the default task-status
	// write; a non-nil error is returned verbatim (fail injection for the
	// loop's SetTaskStatus sites), a nil error falls through to the default
	// write.
	SetTaskStatus func(id int64, status string) error
}

// ActivityRecord is one persisted activity-log entry (exported so tests can
// assert on the log without reaching into internals).
type ActivityRecord struct {
	ID      int64
	TaskID  int64
	NodeID  int64
	Worker  string
	Kind    string
	Tool    string
	Summary string
	Detail  string
	IsError bool
	At      time.Time
}

// Store is the in-memory GraphStore fake. Construct with New. Safe for
// concurrent use (every method takes the store mutex), matching the
// concurrent worker/planner access pattern of the real engine.
type Store struct {
	mu     sync.Mutex
	hooks  Hooks
	closed bool

	nextTask     int64
	nextNode     int64
	nextEntity   int64
	nextActivity int64
	nextApproval int64

	tasks     map[int64]engine.Task
	nodes     map[int64]engine.Node
	edges     []engine.Edge
	entities  map[int64]engine.Entity
	scoped    map[int64]map[int64]bool // taskID -> entity ids in scope
	anchors   map[[3]int64]bool        // {taskID, nodeID, entityID}
	activity  []ActivityRecord
	approvals map[int64]store.Approval
}

// Compile-time proof this fake implements the frozen contract.
var _ store.GraphStore = (*Store)(nil)

// New returns an empty Store with default (honest) behavior.
func New() *Store {
	return &Store{
		tasks:     map[int64]engine.Task{},
		nodes:     map[int64]engine.Node{},
		entities:  map[int64]engine.Entity{},
		scoped:    map[int64]map[int64]bool{},
		anchors:   map[[3]int64]bool{},
		approvals: map[int64]store.Approval{},
	}
}

// NewWithHooks returns an empty Store running the given scripted hooks.
func NewWithHooks(h Hooks) *Store {
	s := New()
	s.hooks = h
	return s
}

// clonePayload deep-copies a payload map via JSON round-trip, the same
// isolation a serializing store provides. Falls back to a shallow copy for
// payloads JSON cannot represent (tests should not produce those).
func clonePayload(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		out := make(map[string]any, len(m))
		for k, v := range m {
			out[k] = v
		}
		return out
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		out = make(map[string]any, len(m))
		for k, v := range m {
			out[k] = v
		}
	}
	return out
}

func cloneNodes(nodes map[int64]engine.Node) map[int64]engine.Node {
	out := make(map[int64]engine.Node, len(nodes))
	for id, n := range nodes {
		n.Payload = clonePayload(n.Payload)
		out[id] = n
	}
	return out
}

func cloneEdges(edges []engine.Edge) []engine.Edge {
	out := make([]engine.Edge, len(edges))
	copy(out, edges)
	return out
}

// --- tasks ---------------------------------------------------------------------

func (s *Store) CreateTask(_ context.Context, packName, goal, description string) (engine.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextTask++
	t := engine.Task{
		ID: s.nextTask, Pack: packName, Goal: goal, Description: description,
		Status: "open", CreatedAt: time.Now(),
	}
	s.tasks[t.ID] = t
	return t, nil
}

func (s *Store) GetTask(_ context.Context, id int64) (engine.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return engine.Task{}, fmt.Errorf("task %d not found", id)
	}
	return t, nil
}

func (s *Store) SetTaskStatus(_ context.Context, id int64, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hooks.SetTaskStatus != nil {
		if err := s.hooks.SetTaskStatus(id, status); err != nil {
			return err
		}
	}
	t, ok := s.tasks[id]
	if !ok {
		return fmt.Errorf("task %d not found", id)
	}
	t.Status = status
	s.tasks[id] = t
	return nil
}

// --- nodes ---------------------------------------------------------------------

func (s *Store) AddNode(_ context.Context, taskID int64, kind string, payload map[string]any, priority int, state, origin string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tasks[taskID]; !ok {
		return 0, fmt.Errorf("task %d not found", taskID)
	}
	s.nextNode++
	now := time.Now()
	s.nodes[s.nextNode] = engine.Node{
		ID: s.nextNode, TaskID: taskID, Kind: kind, State: state, Priority: priority,
		Payload: clonePayload(payload), Origin: origin, CreatedAt: now, UpdatedAt: now,
	}
	return s.nextNode, nil
}

func (s *Store) SetNodeState(_ context.Context, taskID, id int64, state string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.nodes[id]
	if !ok {
		return fmt.Errorf("node %d not found", id)
	}
	n.State = state
	n.UpdatedAt = time.Now()
	s.nodes[id] = n
	return nil
}

func (s *Store) GetNode(_ context.Context, taskID, id int64) (engine.Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.nodes[id]
	if !ok {
		return engine.Node{}, fmt.Errorf("node %d not found", id)
	}
	n.Payload = clonePayload(n.Payload)
	return n, nil
}

func (s *Store) ListByKind(_ context.Context, taskID int64, kind string, limit int) ([]engine.Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.nodesByKindLocked(taskID, kind)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *Store) UpdateNodePayload(_ context.Context, taskID, id int64, payload map[string]any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.nodes[id]
	if !ok {
		return fmt.Errorf("node %d not found", id)
	}
	n.Payload = clonePayload(payload)
	n.UpdatedAt = time.Now()
	s.nodes[id] = n
	return nil
}

// nodesByKindLocked collects a task's nodes of one kind ordered by id ASC.
// Caller holds s.mu; returned nodes carry cloned payloads.
func (s *Store) nodesByKindLocked(taskID int64, kind string) []engine.Node {
	var out []engine.Node
	for _, n := range s.nodes {
		if n.TaskID == taskID && n.Kind == kind {
			n.Payload = clonePayload(n.Payload)
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// --- edges ---------------------------------------------------------------------

func (s *Store) Link(_ context.Context, taskID int64, from int64, rel string, to int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.edges { // idempotent per the frozen contract
		if e.From == from && e.Rel == rel && e.To == to {
			return nil
		}
	}
	s.edges = append(s.edges, engine.Edge{From: from, Rel: rel, To: to})
	return nil
}

func (s *Store) EdgesTouching(_ context.Context, taskID int64, nodeID int64) ([]engine.Edge, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []engine.Edge
	for _, e := range s.edges {
		if e.From == nodeID || e.To == nodeID {
			out = append(out, e)
		}
	}
	return out, nil
}

// --- frontier / intent lifecycle -------------------------------------------------

// Frontier lists claimable intents: kind=intent AND state=open only —
// `paused` is never claimable (see CompareAndSetIntentState for the FSM).
func (s *Store) Frontier(_ context.Context, taskID int64, limit int) ([]engine.Node, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []engine.Node
	for _, n := range s.nodes {
		if n.TaskID == taskID && n.Kind == "intent" && n.State == "open" {
			n.Payload = clonePayload(n.Payload)
			out = append(out, n)
		}
	}
	// priority DESC, id ASC (frozen GraphStore contract).
	sort.Slice(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		return out[i].ID < out[j].ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// ClaimIntent atomically moves an open intent to running with the given
// owner. Intent FSM: open → running → done|blocked|exhausted|stopped, plus
// the supervision side-states running ⇄ paused, paused → stopped (settle
// sweep), paused → running (detached chat resume). Every transition is a
// CAS; nothing pins the state vocabulary.
func (s *Store) ClaimIntent(_ context.Context, taskID, id int64, owner string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hooks.ClaimConflict != nil && s.hooks.ClaimConflict(id, owner) {
		return false, nil // scripted CAS conflict
	}
	n, ok := s.nodes[id]
	if !ok {
		return false, fmt.Errorf("node %d not found", id)
	}
	if n.Kind != "intent" || n.State != "open" {
		return false, nil // lost the CAS race
	}
	n.State = "running"
	n.Owner = owner
	n.UpdatedAt = time.Now()
	s.nodes[id] = n
	return true, nil
}

// CompareAndSetIntentState is the generic intent-state CAS behind every FSM
// transition (claim is the open→running case that also sets owner).
// `paused` is a legal next value: HasActiveIntent counts it, so a paused
// intent keeps the task from settling goalless until resumed or swept.
func (s *Store) CompareAndSetIntentState(_ context.Context, taskID, id int64, expected, next string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hooks.SetIntentStateConflict != nil && s.hooks.SetIntentStateConflict(id, expected, next) {
		return false, nil // scripted CAS conflict
	}
	n, ok := s.nodes[id]
	if !ok {
		return false, fmt.Errorf("node %d not found", id)
	}
	if n.State != expected {
		return false, nil
	}
	n.State = next
	n.UpdatedAt = time.Now()
	s.nodes[id] = n
	return true, nil
}

// SetIntentOwner re-attributes an intent's owner without touching its state
// (mirrors the sqlite implementation; missing ids error).
func (s *Store) SetIntentOwner(_ context.Context, taskID, id int64, owner string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.nodes[id]
	if !ok || n.TaskID != taskID || n.Kind != "intent" {
		return fmt.Errorf("intent %d not found in task %d", id, taskID)
	}
	n.Owner = owner
	n.UpdatedAt = time.Now()
	s.nodes[id] = n
	return nil
}

func (s *Store) HasActiveIntent(_ context.Context, taskID int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.nodes {
		if n.TaskID == taskID && n.Kind == "intent" && (n.State == "open" || n.State == "running" || n.State == "paused") {
			return true, nil
		}
	}
	return false, nil
}

func (s *Store) HasOpenGoal(_ context.Context, taskID int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.nodes {
		if n.TaskID == taskID && n.Kind == "goal" && n.State == "open" {
			return true, nil
		}
	}
	return false, nil
}

// --- anchors / entities ----------------------------------------------------------

func (s *Store) Anchor(_ context.Context, taskID, nodeID, entityID int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.entities[entityID]; !ok {
		return fmt.Errorf("entity %d not found", entityID)
	}
	s.anchors[[3]int64{taskID, nodeID, entityID}] = true // idempotent
	return nil
}

func (s *Store) AnchoredEntityIDs(_ context.Context, taskID int64, kinds []string) ([]int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	kindSet := map[string]bool{}
	for _, k := range kinds {
		kindSet[k] = true
	}
	seen := map[int64]bool{}
	var out []int64
	for key := range s.anchors {
		if key[0] != taskID {
			continue
		}
		n, ok := s.nodes[key[1]]
		if !ok || !kindSet[n.Kind] || seen[key[2]] {
			continue
		}
		seen[key[2]] = true
		out = append(out, key[2])
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

func (s *Store) UpsertEntity(_ context.Context, taskID int64, entityType string, payload map[string]any) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.scoped[taskID] == nil {
		s.scoped[taskID] = map[int64]bool{}
	}
	// Advisory dedup: equal type + equal payload reuses the entity (soft
	// identity); the id is (re)scoped into the task either way (AddAutoScope).
	stored := clonePayload(payload)
	for _, e := range s.entities {
		if e.Type == entityType && fmt.Sprint(e.Payload) == fmt.Sprint(stored) {
			s.scoped[taskID][e.ID] = true
			return e.ID, nil
		}
	}
	s.nextEntity++
	s.entities[s.nextEntity] = engine.Entity{ID: s.nextEntity, Type: entityType, Payload: stored}
	s.scoped[taskID][s.nextEntity] = true
	return s.nextEntity, nil
}

func (s *Store) GetEntity(_ context.Context, id int64) (engine.Entity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.entities[id]
	if !ok {
		return engine.Entity{}, fmt.Errorf("entity %d not found", id)
	}
	e.Payload = clonePayload(e.Payload)
	return e, nil
}

func (s *Store) ListEntitiesInScope(_ context.Context, taskID int64) ([]engine.Entity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]engine.Entity, 0, len(s.scoped[taskID]))
	for id := range s.scoped[taskID] {
		e := s.entities[id]
		e.Payload = clonePayload(e.Payload)
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// --- activity log ----------------------------------------------------------------

func (s *Store) AppendActivity(_ context.Context, taskID, nodeID int64, worker, kind, toolName, summary, detail string) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, err := s.appendActivityLocked(taskID, nodeID, worker, kind, toolName, summary, detail, false)
	return id, err
}

// appendActivityLocked is the shared append path (AppendActivity and
// AppendUsage); caller holds s.mu.
func (s *Store) appendActivityLocked(taskID, nodeID int64, worker, kind, toolName, summary, detail string, isError bool) (int64, error) {
	if s.closed {
		return 0, fmt.Errorf("storetest: store closed")
	}
	if _, ok := s.tasks[taskID]; !ok {
		return 0, fmt.Errorf("task %d not found", taskID)
	}
	s.nextActivity++
	s.activity = append(s.activity, ActivityRecord{
		ID: s.nextActivity, TaskID: taskID, NodeID: nodeID, Worker: worker, Kind: kind,
		Tool: toolName, Summary: summary, Detail: detail, IsError: isError, At: time.Now(),
	})
	return s.nextActivity, nil
}

// Close releases resources (the fake holds none); idempotent. Writes after
// Close error with "store closed", matching the sqlite implementation.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

// ListTasks lists tasks newest-first (id DESC); status "" lists every
// status; limit <= 0 means no limit.
func (s *Store) ListTasks(_ context.Context, status string, limit int) ([]engine.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []engine.Task
	for _, t := range s.tasks {
		if status != "" && t.Status != status {
			continue
		}
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// DeleteTask removes the task, its nodes, edges touching those nodes,
// anchors, activity rows, approvals, and the task's entity scope; entities
// left scoped to no task are deleted with it. Missing task → error.
func (s *Store) DeleteTask(_ context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tasks[id]; !ok {
		return fmt.Errorf("task %d not found", id)
	}
	delete(s.tasks, id)
	delete(s.scoped, id)
	for key := range s.anchors {
		if key[0] == id {
			delete(s.anchors, key)
		}
	}
	// Edges are task-scoped in the sqlite store; in the fake (no task field
	// on engine.Edge) the equivalent cascade is: drop edges touching any of
	// the task's nodes.
	nodeIDs := map[int64]bool{}
	keptEdges := s.edges[:0]
	for _, n := range s.nodes {
		if n.TaskID == id {
			nodeIDs[n.ID] = true
		}
	}
	for _, e := range s.edges {
		if !nodeIDs[e.From] && !nodeIDs[e.To] {
			keptEdges = append(keptEdges, e)
		}
	}
	s.edges = keptEdges
	for nid := range s.nodes {
		if s.nodes[nid].TaskID == id {
			delete(s.nodes, nid)
		}
	}
	keptActivity := s.activity[:0]
	for _, a := range s.activity {
		if a.TaskID != id {
			keptActivity = append(keptActivity, a)
		}
	}
	s.activity = keptActivity
	for aid, ap := range s.approvals {
		if ap.TaskID == id {
			delete(s.approvals, aid)
		}
	}
	// Entity unref: entities scoped only to the deleted task are deleted.
	for eid := range s.entities {
		if !s.entityScopedAnywhere(eid, id) {
			delete(s.entities, eid)
		}
	}
	return nil
}

// entityScopedAnywhere reports whether entity eid is still scoped to some
// task other than exclude. Caller holds s.mu.
func (s *Store) entityScopedAnywhere(eid, exclude int64) bool {
	for taskID, ids := range s.scoped {
		if taskID == exclude {
			continue
		}
		if ids[eid] {
			return true
		}
	}
	return false
}

// TailActivity replays activity rows for a task with id > afterID in id ASC
// order; limit <= 0 means no limit.
func (s *Store) TailActivity(_ context.Context, taskID, afterID int64, limit int) ([]store.ActivityRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.ActivityRow
	for _, a := range s.activity {
		if a.TaskID != taskID || a.ID <= afterID {
			continue
		}
		out = append(out, store.ActivityRow{
			ID: a.ID, NodeID: a.NodeID, Worker: a.Worker, Kind: a.Kind,
			Tool: a.Tool, Summary: a.Summary, Detail: a.Detail, IsError: a.IsError,
			CreatedAt: a.At,
		})
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

// AppendUsage records one token-usage entry as an activity row of kind
// "usage" with the structured counts as detail JSON (same ledger, same
// replay path as the execution trace).
func (s *Store) AppendUsage(_ context.Context, taskID, nodeID int64, worker, model string, inTok, outTok, cacheRead int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	detail, err := json.Marshal(map[string]any{
		"model":             model,
		"input_tokens":      inTok,
		"output_tokens":     outTok,
		"cache_read_tokens": cacheRead,
	})
	if err != nil {
		return fmt.Errorf("storetest: AppendUsage marshal: %w", err)
	}
	_, err = s.appendActivityLocked(taskID, nodeID, worker, "usage", "", "", string(detail), false)
	return err
}

// UsageTotals sums the task's usage rows; ByWorker/ByModel count
// input+output tokens per worker and per model (from the detail JSON);
// ByWorkerSplit carries the per-role input/output/cache-read breakdown and
// InputUnreported counts rows whose provider reported no input count.
// Rows with unparsable detail are tolerated (counted as zero).
func (s *Store) UsageTotals(_ context.Context, taskID int64) (store.UsageTotals, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	totals := store.UsageTotals{ByWorker: map[string]int64{}, ByModel: map[string]int64{}, ByWorkerSplit: map[string]store.TokenSplit{}}
	for _, a := range s.activity {
		if a.TaskID != taskID || a.Kind != "usage" {
			continue
		}
		var d struct {
			Model           string `json:"model"`
			InputTokens     int64  `json:"input_tokens"`
			OutputTokens    int64  `json:"output_tokens"`
			CacheReadTokens int64  `json:"cache_read_tokens"`
			InputReported   bool   `json:"input_tokens_reported"`
		}
		if err := json.Unmarshal([]byte(a.Detail), &d); err != nil {
			continue // corrupt detail row: counted as zero, never fatal
		}
		totals.InputTokens += d.InputTokens
		totals.OutputTokens += d.OutputTokens
		totals.CacheReadTokens += d.CacheReadTokens
		totals.ByWorker[a.Worker] += d.InputTokens + d.OutputTokens
		totals.ByModel[d.Model] += d.InputTokens + d.OutputTokens
		split := totals.ByWorkerSplit[a.Worker]
		split.Input += d.InputTokens
		split.Output += d.OutputTokens
		split.CacheRead += d.CacheReadTokens
		totals.ByWorkerSplit[a.Worker] = split
		if !d.InputReported {
			totals.InputUnreported++
		}
	}
	return totals, nil
}

// CreateApproval inserts a pending approval row and returns its id.
func (s *Store) CreateApproval(_ context.Context, taskID int64, tool, input string, timeoutAt time.Time) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tasks[taskID]; !ok {
		return 0, fmt.Errorf("task %d not found", taskID)
	}
	s.nextApproval++
	s.approvals[s.nextApproval] = store.Approval{
		ID: s.nextApproval, TaskID: taskID, Tool: tool, Input: input,
		Status: "pending", CreatedAt: time.Now(), TimeoutAt: timeoutAt,
	}
	return s.nextApproval, nil
}

// DecideApproval CASes pending → approved|denied; deciding a missing or
// already-decided approval errors.
func (s *Store) DecideApproval(_ context.Context, id int64, approve bool, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.approvals[id]
	if !ok {
		return fmt.Errorf("approval %d not found", id)
	}
	if a.Status != "pending" {
		return fmt.Errorf("approval %d already decided", id)
	}
	a.Status = "denied"
	if approve {
		a.Status = "approved"
	}
	a.Reason = reason
	s.approvals[id] = a
	return nil
}

// PendingApprovals lists undecided approvals for a task, oldest first.
func (s *Store) PendingApprovals(_ context.Context, taskID int64) ([]store.Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.Approval
	for _, a := range s.approvals {
		if a.TaskID == taskID && a.Status == "pending" {
			out = append(out, a)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// ApprovalResult reads one approval; missing or wrong-task ids error.
func (s *Store) ApprovalResult(_ context.Context, taskID, id int64) (store.Approval, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	a, ok := s.approvals[id]
	if !ok || a.TaskID != taskID {
		return store.Approval{}, fmt.Errorf("approval %d not found in task %d", id, taskID)
	}
	return a, nil
}

func (s *Store) SearchActivity(_ context.Context, taskID int64, q string, excludeNodeID int64, limit int) ([]store.ActivityHit, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []store.ActivityHit
	for i := len(s.activity) - 1; i >= 0 && (limit <= 0 || len(out) < limit); i-- {
		a := s.activity[i]
		if a.NodeID == excludeNodeID {
			continue
		}
		// Mirror the sqlite contract: usage/thinking ledger rows are not
		// search results (they are queryable via TailActivity/UsageTotals).
		if a.Kind == "thinking" || a.Kind == "usage" {
			continue
		}
		if q != "" && !strings.Contains(a.Summary, q) && !strings.Contains(a.Detail, q) {
			continue
		}
		out = append(out, store.ActivityHit{
			ID: a.ID, NodeID: a.NodeID, Worker: a.Worker, Kind: a.Kind,
			Tool: a.Tool, Summary: a.Summary,
		})
	}
	return out, nil
}

// --- test-facing inspection helpers ----------------------------------------------
//
// Read-only views over the fake's state so tests can assert without poking
// unexported fields. All return copies.

// Node returns a copy of one node; ok=false when the id is unknown.
func (s *Store) Node(id int64) (engine.Node, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.nodes[id]
	if !ok {
		return engine.Node{}, false
	}
	n.Payload = clonePayload(n.Payload)
	return n, true
}

// NodesByKind returns the task's nodes of one kind, ordered by id ASC.
func (s *Store) NodesByKind(taskID int64, kind string) []engine.Node {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nodesByKindLocked(taskID, kind)
}

// Edges returns a copy of every edge ever linked (insertion order).
func (s *Store) Edges() []engine.Edge {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneEdges(s.edges)
}

// Nodes returns a copy of every node in the store, keyed by id.
func (s *Store) Nodes() map[int64]engine.Node {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneNodes(s.nodes)
}

// Activity returns a copy of the activity log in insertion order.
func (s *Store) Activity() []ActivityRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]ActivityRecord, len(s.activity))
	copy(out, s.activity)
	return out
}
