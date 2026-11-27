// Package graphtools derives the LLM graph tools (add_intent, record_fact,
// set_goals, prove_goal, insert_entities, graph_overview, …) from a pack's
// vocabulary over a GraphStore. FROZEN Phase-2 API: the agent-loop package
// and golden runner code against these signatures.
//
// Semantics per docs/design/00-domainpack.md:
//   - Graph write tools reduce to store.AddNode + Link (verified: every
//     ARTEX handler does exactly this).
//   - Batch-first shapes with per-item errors; single-item top-level form.
//   - Windows with honest totals in graph_overview (never bare lists).
//   - prove_goal links evidence --proves--> goal; if the goal carries a
//     prover + autoProve, the engine verifies (verdict written back as a
//     fact) instead of trusting the LLM's assertion.
package graphtools

import (
	"context"
	"fmt"
	"sync/atomic"

	"github.com/Autumn-27/norma/tool"
	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/pack"
)

// ProverRunner executes a named prover against (goal, evidence). Implemented
// by the engine's prover registry; injected here so prove_goal can autoProve.
type ProverRunner interface {
	// Run returns (passed, verdictSummary, err). The verdict is recorded as
	// a fact by graphtools before the goal state flips.
	Run(ctx context.Context, taskID int64, goal engine.Node, evidence []engine.Node) (bool, string, error)
}

// Deps are the loop callbacks graphtools needs.
type Deps struct {
	// NotifyDone fires when the planner should wake (worker finished an
	// intent, or a finding/hint was recorded).
	NotifyDone func(engine.DoneEvent)
	// NotifyFinding fires for finding push notifications (Phase 2: may log).
	NotifyFinding func(intentID int64, summary string)
	// Provers resolves a prover by name; nil disables autoProve.
	Provers ProverRunner
	// Warn receives role-binding diagnostics (bug 3 fix: a role.Tools entry
	// naming no registered graph tool is warned per name at binding time
	// instead of being dropped silently). nil = diagnostics are dropped.
	Warn func(format string, args ...any)
}

// writeCounters are the shared write tallies (Facts/Entities/Findings).
// They live behind a pointer so every worker-scoped view (ForWorker) counts
// into the same totals. DESIGN CHOICE — shared atomic counters, not
// per-instance counts the loop aggregates: WriteCounts on the parent is
// then correct at ANY observation point (mid-session crash, heartbeat, or
// completion), not only at session boundaries where the loop would have to
// remember to sum, and there is no extra bookkeeping state to get wrong.
type writeCounters struct {
	facts    atomic.Int64
	entities atomic.Int64
	findings atomic.Int64
}

// GraphTools is the pack-derived toolset. Construct once per task with
// Build; worker sessions get their own scoped view via ForWorker and never
// mutate the parent. All struct fields are immutable after construction
// (the counters are atomics), so no mutex is needed.
type GraphTools struct {
	pack   *pack.Pack
	st     store.GraphStore
	taskID int64
	deps   Deps

	// ownerNode is the intent node this view's write tools attribute
	// yields/anchors to: 0 on the parent, pinned on ForWorker views.
	ownerNode int64
	counts    *writeCounters
}

// Build assembles the toolset from the pack + store, seeding the origin fact
// (kind=fact, state="origin", payload {"summary": task goal}) if absent.
func Build(p *pack.Pack, st store.GraphStore, taskID int64, deps Deps) (*GraphTools, error) {
	if p == nil {
		return nil, fmt.Errorf("graphtools: pack is required")
	}
	if st == nil {
		return nil, fmt.Errorf("graphtools: store is required")
	}
	g := &GraphTools{pack: p, st: st, taskID: taskID, deps: deps, counts: &writeCounters{}}
	if _, err := g.ensureOriginFact(context.Background()); err != nil {
		return nil, fmt.Errorf("graphtools: seeding origin fact: %w", err)
	}
	return g, nil
}

// PlannerTools returns tools bound to the planner role (overview, add_intent,
// prove_goal, list_facts, node_detail, …) per pack role bindings.
func (g *GraphTools) PlannerTools() []tool.CoreTool { return g.toolsForRole("planner") }

// WorkerTools returns tools bound to the worker role (insert_entities,
// record_fact, report_finding, node_detail, …).
func (g *GraphTools) WorkerTools() []tool.CoreTool { return g.toolsForRole("worker") }

// MainTools returns tools bound to the main (HITL) role. When the pack
// declares no main bindings, an engine baseline applies — read tools plus
// set_goals/add_intent — because the chat resume contract needs the main
// agent to write new work into the graph even on packs that never modeled
// chat (ARTEX's main agent carries the same baseline regardless of pack).
func (g *GraphTools) MainTools() []tool.CoreTool {
	if role, ok := g.pack.RoleByKey("main"); ok && len(role.Tools) > 0 {
		return g.toolsForRole("main")
	}
	all := g.allTools("main")
	out := make([]tool.CoreTool, 0, 5)
	for _, name := range []string{"graph_overview", "list_facts", "node_detail", "set_goals", "add_intent"} {
		if t, ok := all[name]; ok {
			out = append(out, t)
		}
	}
	return out
}

// GoalMet reports whether every goal node is in a met state, with counts.
func (g *GraphTools) GoalMet(ctx context.Context) (met bool, goalsMet, goalsTotal int, err error) {
	goals, err := g.st.ListByKind(ctx, g.taskID, kindGoal, 1000)
	if err != nil {
		return false, 0, 0, err
	}
	for _, n := range goals {
		if n.State == stateMet {
			goalsMet++
		}
	}
	return len(goals) > 0 && goalsMet == len(goals), goalsMet, len(goals), nil
}

// WriteCounts summarizes what agents wrote (for run summaries). Counts are
// shared atomics across the parent and all its ForWorker views, so this
// always reports the task-wide total. Safe for concurrent use.
func (g *GraphTools) WriteCounts() engine.WriteCounts {
	return engine.WriteCounts{
		Facts:    int(g.counts.facts.Load()),
		Entities: int(g.counts.entities.Load()),
		Findings: int(g.counts.findings.Load()),
	}
}

// ForWorker returns a worker-scoped view of the toolset with the owner
// intent pinned: write tools without an explicit intent_id attribute their
// yields/anchors to intentID. The view shares the pack, store, deps, and
// write counters with the parent but owns its owner field, so N concurrent
// worker sessions each hold a distinct immutable owner instead of mutating
// one shared field (the ARTEX per-worker toolset pattern; SetOwnerNode was
// removed because a shared mutable owner raced across workers and
// misattributed facts — worker A's record_fact could land on worker B's
// intent). Build one view per claim and never share it across sessions.
func (g *GraphTools) ForWorker(intentID int64) *GraphTools {
	return &GraphTools{
		pack:      g.pack,
		st:        g.st,
		taskID:    g.taskID,
		deps:      g.deps,
		ownerNode: intentID,
		counts:    g.counts,
	}
}

// OverviewJSON returns the graph_overview payload (windows with honest
// totals; coverage under "metrics"). Used by the loop to pre-inject planner
// context and by the UI later.
func (g *GraphTools) OverviewJSON(ctx context.Context) (map[string]any, error) {
	return g.overviewJSON(ctx)
}
