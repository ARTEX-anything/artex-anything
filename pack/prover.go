package pack

import (
	"context"
	"time"
)

// Prover verifies a goal against evidence. This is the most important
// runtime interface in ARTEX-anything: ARTEX's implicit prover was the
// planner LLM asserting met-state (quantitative checks lived in prompt
// prose, agent/planner.go:315); here verification is a first-class,
// pluggable operation (decision D8).
//
// Builtin implementations are constructed from ProverSpec templates
// (command, test-parser, judge, manual, scheduled); kind:custom resolves
// to a host-registered Go Prover.
type Prover interface {
	// Spec returns the pack declaration this instance was built from.
	Spec() ProverSpec
	// Verify runs the acceptance check. Implementations must be
	// idempotent per (goal, evidence-set) and safe to re-run.
	Verify(ctx context.Context, req VerifyRequest) (Verdict, error)
}

// VerifyRequest carries the goal and its linked evidence.
type VerifyRequest struct {
	TaskID       int64
	Goal         Node   // goal node incl. payload (acceptance criteria)
	Evidence     []Node // fact/finding nodes linked via `proves`
	ArtifactsDir string // prover may spill artifacts here
	Timeout      time.Duration
}

// VerdictResult is the terminal classification of a verification run.
type VerdictResult string

const (
	VerdictPass         VerdictResult = "pass"
	VerdictFail         VerdictResult = "fail"
	VerdictError        VerdictResult = "error"
	VerdictInconclusive VerdictResult = "inconclusive"
)

// Verdict is the typed result of a Verify run. Typed structure (not just an
// exit code) is required for: per-test baseline diffs (fail-to-pass /
// pass-to-pass, SWE-bench semantics), judge partial credit, and
// metric extraction for the planner's acceptance evidence.
type Verdict struct {
	Result    VerdictResult
	Score     *float64           // partial credit; nil = binary
	Items     []ItemVerdict      // per-test / per-criterion breakdown
	Artifacts []ArtifactRef      // diffs, logs, reports → engine evidence store
	Summary   string             // one paragraph, planner-readable
	Metrics   map[string]float64 // e.g. {"coverage_pct": 87.5} measured by this run
}

type ItemVerdict struct {
	Name   string // test name, criterion id, check label
	Pass   bool
	Detail string // failure message / criterion commentary
}

// ArtifactRef points at content the engine will promote into the
// content-addressed evidence store (sha256 of content; ARTEX evidence/store.go
// mechanism, generalized from traffic snapshots to any artifact kind).
type ArtifactRef struct {
	Path   string
	SHA256 string // filled by the engine on promotion, not by the prover
	Kind   string // "diff" | "log" | "report" | "screenshot" | pack-defined
}

// Node is the engine-side minimal view of a graph node handed to provers.
// (Full definition lands with the engine storage layer in Phase 2.)
type Node struct {
	ID      int64
	Kind    string
	State   string
	Payload map[string]any
}
