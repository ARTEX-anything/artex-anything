package graphtools

import (
	"context"
	"math"
	"sort"

	"github.com/artex-anything/artex-anything/engine"
)

// Overview caps, from the pack's tuning block with ARTEX defaults. Every list
// in the overview is a capped WINDOW paired with an honest total key — a short
// list must never read as "nothing else exists".
type overviewCaps struct {
	openIntents int
	recentDone  int
	facts       int
	findings    int
	digests     int
}

func (g *GraphTools) caps() overviewCaps {
	c := overviewCaps{openIntents: 30, recentDone: 12, facts: 20, findings: 10, digests: DigestsWindowCap}
	oc := g.pack.Tuning.OverviewCaps
	if oc.OpenIntents > 0 {
		c.openIntents = oc.OpenIntents
	}
	if oc.RecentDone > 0 {
		c.recentDone = oc.RecentDone
	}
	if oc.Facts > 0 {
		c.facts = oc.Facts
	}
	if oc.Findings > 0 {
		c.findings = oc.Findings
	}
	if oc.Digests > 0 {
		c.digests = oc.Digests
	}
	return c
}

// overviewJSON assembles the graph_overview payload: windows with totals
// (never bare lists), lineage folded in, coverage under "metrics". Exposed
// publicly by (*GraphTools).OverviewJSON in api.go.
func (g *GraphTools) overviewJSON(ctx context.Context) (map[string]any, error) {
	out := map[string]any{}
	caps := g.caps()

	if task, err := g.st.GetTask(ctx, g.taskID); err == nil {
		out["task"] = map[string]any{
			"id": task.ID, "pack": task.Pack, "goal": task.Goal,
			"description": task.Description, "status": task.Status,
		}
	}

	// goals: folded in so the planner needn't call node_detail each round.
	goals, err := g.st.ListByKind(ctx, g.taskID, kindGoal, 1000)
	if err != nil {
		return nil, err
	}
	sortNodesDesc(goals)
	gsum := make([]map[string]any, 0, len(goals))
	for _, n := range goals {
		gi := map[string]any{"id": n.ID, "state": n.State}
		if c, ok := n.Payload["criteria"].(string); ok {
			gi["criteria"] = c
		}
		if q, ok := n.Payload["quant"]; ok && q != nil {
			gi["quant"] = q
		}
		gsum = append(gsum, gi)
	}
	out["goals"] = gsum

	// Intents: Frontier gives the priority-ordered open window; the state
	// listing (cap 200, id desc) supplies the honest totals + running/done
	// partitions.
	intents, err := g.st.ListByKind(ctx, g.taskID, kindIntent, 200)
	if err != nil {
		return nil, err
	}
	sortNodesDesc(intents)
	frontier, err := g.st.Frontier(ctx, g.taskID, caps.openIntents)
	if err != nil {
		return nil, err
	}
	out["open_intents"] = g.intentItems(ctx, frontier)
	out["frontier_open"] = countState(intents, stateOpen)

	var running, done []engine.Node
	for _, n := range intents {
		switch n.State {
		case "running":
			running = append(running, n)
		case "done", "blocked", "exhausted":
			done = append(done, n) // newest first (id desc)
		}
	}
	// Cap running like every other window: breadth is bounded by pool size in
	// practice, but the planner input must not grow with it (the O(1)-wake
	// soak pins the wake size; an uncapped window is the one way to leak).
	out["running_intents"] = g.intentItems(ctx, head(running, caps.recentDone))
	out["recent_done_intents"] = g.intentItems(ctx, head(done, caps.recentDone))
	out["done_intents_total"] = len(done)

	// Facts: newest window; the origin fact is structural (it is shown under
	// "task") and stays out of the fact window and total. Facts folded into
	// digests (state archived — cold-graph digesting, digest.go) leave the
	// individual window but STAY in the honest total: they exist as evidence,
	// and the digests window below is their listing.
	facts, err := g.st.ListByKind(ctx, g.taskID, kindFact, factScanLimit)
	if err != nil {
		return nil, err
	}
	sortNodesDesc(facts)
	var recentFacts []engine.Node
	factsTotal, archivedFacts := 0, 0
	for _, n := range facts {
		if n.State == stateOrigin || n.Origin == originOrigin {
			continue
		}
		factsTotal++
		if n.State == stateArchived {
			archivedFacts++
			continue
		}
		if len(recentFacts) < caps.facts {
			recentFacts = append(recentFacts, n)
		}
	}
	fItems := make([]map[string]any, 0, len(recentFacts))
	for _, n := range recentFacts {
		fItems = append(fItems, g.factItem(ctx, n))
	}
	out["recent_facts"] = fItems
	out["facts_total"] = factsTotal
	out["facts_archived_in_digests"] = archivedFacts

	// Digests: the cold-graph fold's listing (one entry per digest node with
	// its covered id range, replacing the archived facts it covers). Capped
	// window + honest total like every other section; digests beyond the
	// window stay reachable via expand_digest by id.
	digests, err := g.st.ListByKind(ctx, g.taskID, kindDigest, factScanLimit)
	if err != nil {
		return nil, err
	}
	sortNodesDesc(digests)
	dItems := make([]map[string]any, 0, caps.digests)
	for _, n := range head(digests, caps.digests) {
		m := map[string]any{"id": n.ID}
		if from, ok := n.Payload["covered_from"]; ok {
			m["covered_from"] = from
		}
		if to, ok := n.Payload["covered_to"]; ok {
			m["covered_to"] = to
		}
		if c, ok := n.Payload["covered_count"]; ok {
			m["covered_count"] = c
		}
		if s, ok := n.Payload["summary"].(string); ok {
			// Digest summaries condense worker-authored facts — still
			// worker-derived content.
			m["summary"] = QuoteUntrusted(WorkerAuthoredSummaryHeader, digestPreview(s))
		}
		dItems = append(dItems, m)
	}
	out["digests"] = dItems
	out["digests_total"] = len(digests)

	// Findings: highest-value products — newest window with total.
	findings, err := g.st.ListByKind(ctx, g.taskID, kindFinding, 1000)
	if err != nil {
		return nil, err
	}
	// Rank the window by priority (severity-derived at report time) desc,
	// then newest: with more findings than window slots, HIGH findings must
	// not scroll out behind fresh INFO ones — severity, not recency alone,
	// decides what the planner sees. Legacy findings (all priority 5) keep
	// the old recency order by construction.
	sort.SliceStable(findings, func(i, j int) bool {
		if findings[i].Priority != findings[j].Priority {
			return findings[i].Priority > findings[j].Priority
		}
		return findings[i].ID > findings[j].ID
	})
	fItems = make([]map[string]any, 0, caps.findings)
	for _, n := range head(findings, caps.findings) {
		m := map[string]any{"id": n.ID, "state": n.State, "priority": n.Priority}
		if sev, ok := n.Payload["severity"].(string); ok {
			m["severity"] = sev
		}
		if t, ok := n.Payload["title"].(string); ok {
			m["title"] = QuoteUntrusted(WorkerAuthoredSummaryHeader, t)
		}
		if s, ok := n.Payload["summary"].(string); ok {
			m["summary"] = QuoteUntrusted(WorkerAuthoredSummaryHeader, s)
		}
		if fi := g.yieldedByIntent(ctx, n.ID); fi > 0 {
			m["from_intent"] = fi
		}
		fItems = append(fItems, m)
	}
	out["findings"] = fItems
	out["findings_total"] = len(findings)

	out["metrics"] = map[string]any{"coverage": g.coverage(ctx)}
	return out, nil
}

// coverage is the builtin metric feed: share of scoped entities anchored to
// at least one fact (ARTEX formula, domain-neutral; decision D10).
func (g *GraphTools) coverage(ctx context.Context) map[string]any {
	scoped, _ := g.st.ListEntitiesInScope(ctx, g.taskID)
	anchored, _ := g.st.AnchoredEntityIDs(ctx, g.taskID, []string{kindFact})
	m := map[string]any{
		"scoped":   len(scoped),
		"anchored": len(anchored),
		"note":     "coverage: share of scoped entities anchored to at least one fact; advisory only — container/enum-heavy entity types depress it, it is not a completeness measure",
	}
	if len(scoped) == 0 {
		m["pct"] = nil // scope not anchored yet
	} else {
		m["pct"] = math.Round(float64(len(anchored))/float64(len(scoped))*1000) / 10
	}
	return m
}

func countState(nodes []engine.Node, state string) int {
	n := 0
	for _, x := range nodes {
		if x.State == state {
			n++
		}
	}
	return n
}

func head(nodes []engine.Node, cap int) []engine.Node {
	if len(nodes) > cap {
		return nodes[:cap]
	}
	return nodes
}

// intentItems renders a compact intent window with lineage folded in.
func (g *GraphTools) intentItems(ctx context.Context, nodes []engine.Node) []map[string]any {
	out := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		m := map[string]any{"id": n.ID, "state": n.State, "priority": n.Priority}
		if s, ok := n.Payload["summary"].(string); ok {
			m["summary"] = s
		}
		parents, yields := g.intentLineage(ctx, n.ID)
		if len(parents) > 0 {
			m["parents"] = parents
		}
		if len(yields) > 0 {
			m["yields"] = yields
		}
		out = append(out, m)
	}
	return out
}

// intentLineage: parents (derived_from/spawns into this intent) and the
// fact/finding ids it yielded.
func (g *GraphTools) intentLineage(ctx context.Context, id int64) (parents, yields []int64) {
	edges, err := g.st.EdgesTouching(ctx, g.taskID, id)
	if err != nil {
		return nil, nil
	}
	for _, e := range edges {
		switch {
		case e.To == id && (e.Rel == relDerivedFrom || e.Rel == relSpawns):
			parents = append(parents, e.From)
		case e.From == id && e.Rel == relYields:
			yields = append(yields, e.To)
		}
	}
	return parents, yields
}

// yieldedByIntent finds the intent that yielded a fact/finding node.
func (g *GraphTools) yieldedByIntent(ctx context.Context, nodeID int64) int64 {
	edges, err := g.st.EdgesTouching(ctx, g.taskID, nodeID)
	if err != nil {
		return 0
	}
	for _, e := range edges {
		if e.Rel == relYields && e.To == nodeID {
			return e.From
		}
	}
	return 0
}

func (g *GraphTools) factItem(ctx context.Context, n engine.Node) map[string]any {
	m := map[string]any{"id": n.ID, "state": n.State}
	if s, ok := n.Payload["summary"].(string); ok {
		// Worker-authored text reaching the planner's highest-traffic
		// window: quoted untrusted like every other render surface (the
		// overview is prefetched into EVERY planner wake — the primary
		// context-injection surface, repo-audit finding + v1.0 review).
		m["summary"] = QuoteUntrusted(WorkerAuthoredSummaryHeader, s)
	}
	if c, ok := n.Payload["confidence"].(string); ok {
		m["confidence"] = c
	}
	if fi := g.yieldedByIntent(ctx, n.ID); fi > 0 {
		m["from_intent"] = fi
	}
	return m
}

// sortNodesDesc keeps "newest first" guaranteed regardless of store ordering.
func sortNodesDesc(nodes []engine.Node) {
	sort.Slice(nodes, func(i, j int) bool { return nodes[i].ID > nodes[j].ID })
}
