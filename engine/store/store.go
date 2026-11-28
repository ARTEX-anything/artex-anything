package store

import (
	"context"
	"fmt"
	"time"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/pack"
)

// GraphStore is the persistence contract for the reasoning graph +
// entity side-graph + activity log. Phase 2 ships a SQLite implementation
// (modernc.org/sqlite, CGO-free) sufficient for the golden task; a
// PostgreSQL implementation follows the same interface later.
//
// FROZEN in Phase 2. Design notes:
//   - Node/entity payloads are map[string]any, stored as JSONB/JSON.
//   - Entity dedup is materialized by the implementation from
//     EntityType.DedupKey (unique index or, for softIdentity, advisory
//     match) — see docs/design/00-domainpack.md D9.
//   - Intent claiming is CAS open→running (ARTEX db/exploration.go:1172).
//   - Frontier ordering: priority DESC, id ASC over open intents.
type GraphStore interface {
	// Tasks
	CreateTask(ctx context.Context, packName, goal, description string) (engine.Task, error)
	GetTask(ctx context.Context, id int64) (engine.Task, error)
	SetTaskStatus(ctx context.Context, id int64, status string) error

	// Nodes
	AddNode(ctx context.Context, taskID int64, kind string, payload map[string]any,
		priority int, state, origin string) (int64, error)
	SetNodeState(ctx context.Context, taskID, id int64, state string) error
	GetNode(ctx context.Context, taskID, id int64) (engine.Node, error)
	ListByKind(ctx context.Context, taskID int64, kind string, limit int) ([]engine.Node, error)
	UpdateNodePayload(ctx context.Context, taskID, id int64, payload map[string]any) error

	// Edges (idempotent; rel from pack vocabulary)
	Link(ctx context.Context, taskID int64, from int64, rel string, to int64) error
	EdgesTouching(ctx context.Context, taskID int64, nodeID int64) ([]engine.Edge, error)

	// Frontier / intent lifecycle
	Frontier(ctx context.Context, taskID int64, limit int) ([]engine.Node, error)
	ClaimIntent(ctx context.Context, taskID, id int64, owner string) (bool, error)
	CompareAndSetIntentState(ctx context.Context, taskID, id int64, expected, next string) (bool, error)
	HasActiveIntent(ctx context.Context, taskID int64) (bool, error) // any open|running|paused intent (paused keeps the task unsettled until resumed or swept)
	HasOpenGoal(ctx context.Context, taskID int64) (bool, error)

	// Anchors: link a reasoning node to a side-graph entity (provenance).
	Anchor(ctx context.Context, taskID, nodeID, entityID int64) error
	// AnchoredEntityIDs returns entity ids anchored by nodes of the given kinds.
	AnchoredEntityIDs(ctx context.Context, taskID int64, kinds []string) ([]int64, error)

	// Entities (ground-truth side-graph). UpsertEntity dedups per the
	// pack's DedupKey for the type and auto-scopes the entity into the
	// task (ARTEX AddAutoScope semantics: worker-inserted entities widen
	// the coverage denominator). Returns the entity id.
	UpsertEntity(ctx context.Context, taskID int64, entityType string,
		payload map[string]any) (int64, error)
	GetEntity(ctx context.Context, id int64) (engine.Entity, error)
	ListEntitiesInScope(ctx context.Context, taskID int64) ([]engine.Entity, error)

	// Activity log (worker execution trace; the planner consumes DoneEvents,
	// not raw traces). AppendActivity assigns and returns the row id so the
	// engine can hand the same id to its event stream (SSE ids never diverge
	// from persisted ids).
	AppendActivity(ctx context.Context, taskID, nodeID int64, worker, kind, toolName, summary, detail string) (int64, error)
	SearchActivity(ctx context.Context, taskID int64, q string, excludeNodeID int64, limit int) ([]ActivityHit, error)

	// Close releases the store's underlying resources (database handles).
	// Safe to call more than once.
	Close() error

	// --- Stage-A additions (unfrozen surface) ---

	// SetIntentOwner re-attributes an intent's owner (nodes.owner) — used by
	// the detached chat path, which resumes a paused intent outside the
	// pool under owner "chat" (ClaimIntent is the pool-side owner setter).
	// Missing task or node → error; does NOT touch state (the caller's CAS
	// owns the transition).
	SetIntentOwner(ctx context.Context, taskID, id int64, owner string) error

	// ListTasks lists tasks newest-first (id DESC). status "" lists every
	// status; otherwise only tasks in that status are returned. limit <= 0
	// means no limit.
	ListTasks(ctx context.Context, status string, limit int) ([]engine.Task, error)

	// DeleteTask removes a task and everything hanging off it — nodes,
	// edges, activity, anchors, approvals — in one transaction. Entities
	// lose the task from their task_ids scope; entities left with an empty
	// scope are deleted with it. Missing task → error.
	DeleteTask(ctx context.Context, id int64) error

	// TailActivity replays activity rows for a task with id > afterID in id
	// ASC order (SSE backlog semantics: afterID 0 = from the start, a
	// client's Last-Event-ID resumes exactly after it). At most limit rows;
	// limit <= 0 means no limit.
	TailActivity(ctx context.Context, taskID, afterID int64, limit int) ([]ActivityRow, error)

	// AppendUsage records one token-usage entry as an activity row of kind
	// "usage" (one ledger, one replay path); the per-call detail carries the
	// structured token counts as JSON
	// ({"model","input_tokens","output_tokens","cache_read_tokens"}).
	AppendUsage(ctx context.Context, taskID, nodeID int64, worker, model string, inTok, outTok, cacheRead int64) error

	// UsageTotals aggregates a task's usage rows: token sums plus
	// per-worker and per-model breakdowns parsed from the usage detail.
	UsageTotals(ctx context.Context, taskID int64) (UsageTotals, error)

	// Approvals: persisted human-in-the-loop decisions for guard "ask"
	// rules. CreateApproval inserts a pending row (TimeoutAt is advisory
	// state the caller enforces); DecideApproval is a CAS pending →
	// approved|denied and errors when the row is missing or already decided;
	// PendingApprovals lists undecided rows for a task (id ASC);
	// ApprovalResult reads one row (missing or wrong task → error).
	CreateApproval(ctx context.Context, taskID int64, tool, input string, timeoutAt time.Time) (int64, error)
	DecideApproval(ctx context.Context, id int64, approve bool, reason string) error
	PendingApprovals(ctx context.Context, taskID int64) ([]Approval, error)
	ApprovalResult(ctx context.Context, taskID, id int64) (Approval, error)
}

// ActivityRow is one full activity-log row (TailActivity replay shape —
// ActivityHit is the search-result summary shape).
type ActivityRow struct {
	ID        int64
	NodeID    int64
	Worker    string
	Kind      string
	Tool      string
	Summary   string
	Detail    string
	IsError   bool
	CreatedAt time.Time
}

// TokenSplit is one bucket's input/output/cache-read breakdown (usage-ledger
// detail counts; input INCLUDES cache-read on every provider format, so
// input >= cache-read by construction).
type TokenSplit struct {
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	CacheRead int64 `json:"cache_read"`
}

// UsageTotals aggregates the token ledger of one task.
type UsageTotals struct {
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	ByWorker        map[string]int64 // worker → total input+output tokens
	ByModel         map[string]int64 // model  → total input+output tokens
	// ByWorkerSplit carries the per-role input/output/cache-read splits (the
	// role-level cost attribution: workers are the bulk of campaign spend).
	ByWorkerSplit map[string]TokenSplit
	// InputUnreported counts usage rows whose provider reported no input
	// count (input_tokens_reported:false in the row detail). Their
	// input_tokens:0 means UNKNOWN, not free — cost estimates built from
	// these totals understate spend by that many calls' worth of input.
	InputUnreported int64
}

// Approval is one persisted ask-rule decision. Status is pending, approved
// or denied; a decided row keeps its Reason and both timestamps.
type Approval struct {
	ID        int64
	TaskID    int64
	Tool      string
	Input     string
	Status    string // pending | approved | denied
	Reason    string
	CreatedAt time.Time
	TimeoutAt time.Time
}

// ActivityHit is one activity-search result (summary only; detail by id).
type ActivityHit struct {
	ID        int64
	NodeID    int64
	Worker    string
	Kind      string
	Tool      string
	IsError   bool
	Summary   string
	CreatedAt time.Time
}

// Driver registration (standard Go driver pattern): implementations
// register via RegisterDriver, callers blank-import the implementation
// package (engine/store/sqlite) and call Open. Avoids an import cycle
// (store cannot import its own implementations).
var sqliteDriver func(ctx context.Context, path string, p *pack.Pack) (GraphStore, error)

// RegisterDriver registers an implementation. Only "sqlite" is known today.
func RegisterDriver(name string, open func(ctx context.Context, path string, p *pack.Pack) (GraphStore, error)) {
	if name == "sqlite" {
		sqliteDriver = open
	}
}

// Open opens a GraphStore at path (file path, "file:" URI, or ":memory:"),
// generating the schema (including per-entity-type dedup indexes) from the
// pack. Requires the sqlite driver to have been registered by a blank
// import of engine/store/sqlite.
func Open(ctx context.Context, path string, p *pack.Pack) (GraphStore, error) {
	if sqliteDriver == nil {
		return nil, fmt.Errorf("store: no driver registered; blank-import engine/store/sqlite first")
	}
	return sqliteDriver(ctx, path, p)
}
