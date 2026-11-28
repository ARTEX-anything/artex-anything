// Package engine holds the core types shared across the ARTEX-anything
// engine. FROZEN in Phase 2: these types are the contract between the
// store, graphtools, provers, and agent-loop packages. Change only with
// all consumers in mind.
package engine

import "time"

// Node is one reasoning-graph node (kind ∈ pack vocabulary; the six
// reserved kinds: goal intent fact finding hint digest).
type Node struct {
	ID        int64
	TaskID    int64
	Kind      string
	State     string
	Priority  int
	Payload   map[string]any
	Origin    string // who/what created it ("origin", "human", role key)
	Owner     string // for intents: worker currently executing
	CreatedAt time.Time
	UpdatedAt time.Time
}

// Edge is one lineage edge (rel ∈ reserved + pack extras).
type Edge struct {
	From int64
	Rel  string
	To   int64
}

// Entity is one ground-truth side-graph entity (pack-declared types).
type Entity struct {
	ID      int64
	Type    string
	Payload map[string]any
}

// Task is one exploration run over a pack.
type Task struct {
	ID          int64
	Pack        string
	Goal        string // free-text task goal (becomes the origin context)
	Description string
	Status      string // open | running | done | failed | stopped
	CreatedAt   time.Time
}

// DoneEvent is emitted when a worker finishes an intent. The planner wake
// consumes these as trigger events (ARTEX event-carried state transfer:
// the delta is inlined into the planner prompt, not re-scanned).
type DoneEvent struct {
	IntentID      int64
	IntentSummary string
	Conclusion    string  // worker's final text, truncated by the emitter
	FactIDs       []int64 // facts yielded by this intent
	FindingIDs    []int64
	IsError       bool
}

// HintEvent carries a human/planner hint injected mid-run.
type HintEvent struct {
	Text string
}

// TerminalReason classifies why the engine stopped (subset of ARTEX's
// taxonomy needed for Phase 2; extend as the engine grows).
type TerminalReason string

const (
	TerminalGoalMet  TerminalReason = "goal_met" // all goals met (possibly via autoProve)
	TerminalMaxTurns TerminalReason = "max_turns"
	TerminalTimeout  TerminalReason = "timeout"
	TerminalError    TerminalReason = "error"
	TerminalStopped  TerminalReason = "stopped"
	// TerminalBudgetExhausted fires when the run hit its pack-declared token
	// budget (tuning.budgetTokens) and nothing is running anymore: running
	// intents settle naturally, no new claims are taken, the planner gets a
	// prove-or-wrap-up round, and the run then settles with this reason
	// instead of goal_met/max_turns/stopped. Task status maps to "stopped".
	TerminalBudgetExhausted TerminalReason = "budget_exhausted"
	// TerminalInterrupted: the host cancelled the run context without a
	// named AbortCause (a bare context.Canceled). Distinct from "stopped"
	// so an externally-interrupted campaign is never recorded as a
	// completed "done" (repo-audit self-campaign finding #180).
	TerminalInterrupted TerminalReason = "interrupted"
)

// WriteCounts summarizes agent write-back volume (ARTEX ToolSet.WriteCounts
// generalization: Facts/Assets/Findings → Facts/Entities/Findings).
type WriteCounts struct {
	Facts    int
	Entities int
	Findings int
}

// EngineResult is what a completed task run returns.
type EngineResult struct {
	TaskID        int64
	Reason        TerminalReason
	GoalsMet      int
	GoalsTotal    int
	IntentsDone   int
	IntentsFailed int
	Facts         int
	Findings      int
	Duration      time.Duration
}
