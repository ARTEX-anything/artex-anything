// digest.go: cold-graph digesting (wave-2 port of ARTEX agent/coldgraph.go,
// clean-room, deterministic V1).
//
// The planner's overview is O(1) in breadth only because every list is a
// capped window — but capping alone means facts older than the window
// silently vanish from the planner's view on long campaigns. Digesting
// closes that gap: when facts exceed the window, the OLDEST facts beyond it
// are folded into a digest node (one digest per fold batch, up to
// DigestBatchSize facts). The overview then lists the digest — with its
// covered id range — instead of the individual old facts, and
// expand_digest(digest_id) restores the covered facts on demand.
//
// Deliberate deviations from ARTEX (design decision, wave-2 brief): ARTEX
// folds subgraphs by LLM summarization; here a fold is DETERMINISTIC — the
// digest payload is a condensed list of the covered facts' summary lines.
// No model call, same output every run, testable without a provider. The
// raw fact nodes REMAIN in the graph as evidence (state `archived`, never
// deleted): node_detail keeps working, coverage still counts them, and
// prove_goal evidence links are untouched.
//
// Folding WRITES state, so it never runs at overview-build time. The loop
// calls FoldColdFacts once per planner round (loop.go, after the round);
// below the fold threshold (facts_total <= window + batch) it is a no-op,
// so small graphs are byte-for-byte untouched.
package graphtools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Autumn-27/norma/tool"

	"github.com/artex-anything/artex-anything/engine"
)

// Fold thresholds and bounds. The window itself is the pack's
// tuning.overviewCaps.facts (graphtools caps(), ARTEX default); the batch
// size below is the engine constant.
const (
	// DigestBatchSize caps one fold step: at most this many of the OLDEST
	// facts beyond the window fold into ONE digest node per call (ARTEX
	// cold-digest block bound). A graph far over the threshold converges
	// across consecutive fold steps — one digest per planner round — so a
	// single step stays cheap and the newest facts always keep their window.
	DigestBatchSize = 50
	// DigestsWindowCap is the overview's digests window when the pack
	// declares no tuning.overviewCaps.digests. Older digests beyond the
	// window stay reachable via expand_digest by id (honest total alongside).
	DigestsWindowCap = 12
	// DigestLineRunes bounds one fact's condensed line inside a digest
	// summary; DigestPreviewRunes bounds the digest's summary preview in the
	// overview. Both keep the digest payload bounded (~5KB worst case at 50
	// covered facts) even when the underlying summaries were long.
	DigestLineRunes    = 100
	DigestPreviewRunes = 200
)

// Digest vocabulary. `digest` is reserved node-kind vocabulary
// (pack.ReservedNodeKinds) and digest payloads are ENGINE-reserved — packs
// declare payloads for their own kinds, never for digest — so the payload
// schema below is the engine's contract:
//
//	{
//	  "summary":       string // deterministic condensed list of the covered facts
//	  "covered_ids":   []int64   // every folded fact id, ascending
//	  "covered_from":  int64     // min covered id (== covered_ids[0])
//	  "covered_to":    int64     // max covered id (== covered_ids[last])
//	  "covered_count": int       // len(covered_ids)
//	  "created_round": int       // planner round that ran the fold (0 = folded outside the loop)
//	}
//
// Each covered fact additionally gets a digest --covers--> fact edge
// (`covers` is a reserved edge rel) so lineage queries see the fold.
const (
	kindDigest    = "digest"
	relCovers     = "covers"
	stateArchived = "archived" // folded fact: evidence kept, hidden from windows
	originDigest  = "engine"   // digest nodes are engine-written state
	// factScanLimit bounds the fact listing a fold/overview pass uses — the
	// same window the overview totals have always listed through (a graph
	// beyond it predates this mechanism and is a separate scaling fix).
	factScanLimit = 1000
)

// FoldResult reports one fold step. DigestID 0 / Folded 0 means nothing was
// folded (below the threshold, or the cold tail is already fully digested).
type FoldResult struct {
	DigestID int64
	Folded   int
	FromID   int64 // oldest covered fact id
	ToID     int64 // newest covered fact id
}

// FoldColdFacts runs one deterministic cold-graph fold step: when the
// task's facts exceed the overview's fact window by more than one batch,
// the oldest facts beyond the window fold into ONE digest node and are
// marked `archived`. The origin fact is never folded or archived. Safe to
// call every planner round: below the threshold it is a no-op, and once the
// beyond-window tail is fully digested it stays a no-op.
func (g *GraphTools) FoldColdFacts(ctx context.Context, round int64) (FoldResult, error) {
	window := g.caps().facts
	facts, err := g.st.ListByKind(ctx, g.taskID, kindFact, factScanLimit)
	if err != nil {
		return FoldResult{}, fmt.Errorf("digest fold: listing facts: %w", err)
	}
	sortNodesDesc(facts) // newest first

	var active []engine.Node // unfolded, non-origin facts (foldable + window material)
	factsTotal := 0
	for _, n := range facts {
		if n.State == stateOrigin || n.Origin == originOrigin {
			continue // the origin fact is structural; never folded, never archived
		}
		factsTotal++
		if n.State != stateArchived {
			active = append(active, n)
		}
	}

	// Below the threshold the overview's window still shows every recent
	// fact with slack to spare — folding would churn state for nothing
	// (behavior identical to the pre-digest engine).
	if factsTotal <= window+DigestBatchSize || len(active) <= window {
		return FoldResult{}, nil
	}

	// The oldest facts the window does not show, ascending by id (batch[0]
	// is the oldest fact in the graph's unfolded tail).
	beyond := active[window:]
	n := len(beyond)
	if n > DigestBatchSize {
		n = DigestBatchSize
	}
	batch := make([]engine.Node, n)
	for i := 0; i < n; i++ {
		batch[i] = beyond[len(beyond)-1-i]
	}

	ids := make([]int64, n)
	var b strings.Builder
	fmt.Fprintf(&b, "archived facts #%d–#%d (%d)", batch[0].ID, batch[n-1].ID, n)
	for i, f := range batch {
		ids[i] = f.ID
		if i > 0 && i%10 == 0 {
			b.WriteString("\n") // wrap every 10 facts: one digest, readable JSON
		}
		fmt.Fprintf(&b, "; #%d: %s", f.ID, digestLine(factSummaryLine(f)))
	}

	payload := map[string]any{
		"summary":       b.String(),
		"covered_ids":   ids,
		"covered_from":  batch[0].ID,
		"covered_to":    batch[n-1].ID,
		"covered_count": n,
		"created_round": round,
	}
	digestID, err := g.st.AddNode(ctx, g.taskID, kindDigest, payload, defaultPriority, stateConfirmed, originDigest)
	if err != nil {
		return FoldResult{}, fmt.Errorf("digest fold: writing digest node: %w", err)
	}
	// Evidence integrity: the raw facts stay in the graph (archived, never
	// deleted) and each gets a covers edge back from the digest.
	for _, f := range batch {
		if err := g.st.SetNodeState(ctx, g.taskID, f.ID, stateArchived); err != nil {
			return FoldResult{DigestID: digestID}, fmt.Errorf("digest fold: archiving fact #%d: %w", f.ID, err)
		}
		_ = g.st.Link(ctx, g.taskID, digestID, relCovers, f.ID)
	}
	return FoldResult{DigestID: digestID, Folded: n, FromID: batch[0].ID, ToID: batch[n-1].ID}, nil
}

// factSummaryLine extracts a fact's one-line summary from its payload
// (summary, else title, else a compact JSON fallback — same precedence the
// loop's nodeSummary uses for intents).
func factSummaryLine(n engine.Node) string {
	if s, ok := n.Payload["summary"].(string); ok && strings.TrimSpace(s) != "" {
		return s
	}
	if s, ok := n.Payload["title"].(string); ok && strings.TrimSpace(s) != "" {
		return s
	}
	if len(n.Payload) > 0 {
		if raw, err := json.Marshal(n.Payload); err == nil {
			return string(raw)
		}
	}
	return "?"
}

// digestLine condenses one fact into a digest list line: first line only,
// rune-bounded so a verbose fact cannot blow up the digest payload.
func digestLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) > DigestLineRunes {
		return string(r[:DigestLineRunes]) + "…"
	}
	return s
}

// digestPreview bounds a digest's summary for the overview window.
func digestPreview(s string) string {
	r := []rune(s)
	if len(r) > DigestPreviewRunes {
		return string(r[:DigestPreviewRunes]) + "…"
	}
	return s
}

// ---------------------------------------------------------------------------
// expand_digest

// listUnarchivedFacts backs list_facts: up to `limit` facts that are NOT
// folded into a digest, in store order. Archived facts are skipped, so the
// window widens its fetch until it fills the limit or the fact list is
// exhausted (bounded by factScanLimit — the same window the overview's
// totals read through).
func (g *GraphTools) listUnarchivedFacts(ctx context.Context, limit int) ([]engine.Node, error) {
	fetch := limit
	for {
		raw, err := g.st.ListByKind(ctx, g.taskID, kindFact, fetch)
		if err != nil {
			return nil, err
		}
		out := make([]engine.Node, 0, len(raw))
		for _, f := range raw {
			if f.State == stateArchived {
				continue // folded facts live behind expand_digest
			}
			out = append(out, f)
		}
		// Done when the window is full, the fact list is exhausted, or the
		// scan ceiling is reached (the last widening's result is returned —
		// a short page at the ceiling is honest, never an empty one).
		if len(out) >= limit || len(raw) < fetch || fetch >= factScanLimit {
			return out, nil
		}
		fetch *= 2
	}
}

func (g *GraphTools) expandDigestTool() tool.CoreTool {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"digest_id": map[string]any{"type": "integer", "description": "The digest node id (from graph_overview's digests window)."},
		},
	}
	return tool.Build(tool.Spec{
		Name: "expand_digest",
		Description: "Expand one digest: the full list of facts it covers (id, summary, evidence, state). " +
			"Old facts beyond graph_overview's recent-facts window are folded into digests; the covered facts REMAIN in the " +
			"graph as archived evidence — node_detail(id) still returns any of them in full.",
		Schema:      schema,
		ReadOnly:    alwaysReadOnly,
		Concurrent:  alwaysReadOnly,
		Permissions: allowAll,
		Run: func(ctx context.Context, in json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
			var a struct {
				DigestID json.RawMessage `json:"digest_id"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return errResult("invalid input: %v", err), nil
			}
			id := rawID(a.DigestID)
			if id <= 0 {
				return tool.Errorf("digest_id is required"), nil
			}
			n, err := g.st.GetNode(ctx, g.taskID, id)
			if err != nil {
				return errResult("digest %d not found in this task", id), nil
			}
			if n.Kind != kindDigest {
				return errResult("node %d is a %q node, not a digest — expand_digest takes a digest id from the overview's digests window", id, n.Kind), nil
			}
			covered := anyIDs(n.Payload["covered_ids"])
			facts := make([]map[string]any, 0, len(covered))
			for _, fid := range covered {
				f, err := g.st.GetNode(ctx, g.taskID, fid)
				if err != nil {
					facts = append(facts, map[string]any{"id": fid, "missing": true})
					continue
				}
				m := map[string]any{"id": f.ID, "state": f.State}
				if s, ok := f.Payload["summary"].(string); ok {
					m["summary"] = s
				}
				if e, ok := f.Payload["evidence"].(string); ok {
					m["evidence"] = e
				}
				if c, ok := f.Payload["confidence"].(string); ok {
					m["confidence"] = c
				}
				facts = append(facts, m)
			}
			out := map[string]any{
				"digest_id":     id,
				"covered_count": len(facts),
				"facts":         facts,
				"note":          "covered facts remain in the graph as archived evidence; node_detail(id) returns any of them in full",
			}
			if s, ok := n.Payload["summary"].(string); ok {
				out["summary"] = s
			}
			return jsonResult(out), nil
		},
	})
}
