package provers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/pack"
)

// MemoRegistry wraps a Registry with the judge dedup memo (decision D4): a
// verdict is cached per (prover name, goal id, sha256 of the sorted evidence
// node ids), so re-proving a goal with an IDENTICAL evidence set reuses the
// cached verdict and makes zero model calls, while any evidence growth (any
// new node id) produces a new key and a fresh run.
//
// Evidence sets grow monotonically within a task (collectEvidence unions the
// linked facts/findings), so there is no invalidation machinery: a cached
// verdict can never go stale within a registry's lifetime, which is one
// engine Run. Errors are NOT cached — a prover that could not run (command
// failed to start, judge could not reach the model) must retry on the next
// prove attempt; a completed verdict (pass, fail, or inconclusive) is a real
// result and is cached.
type MemoRegistry struct {
	reg *Registry

	mu    sync.Mutex
	cache map[string]memoEntry
}

type memoEntry struct {
	passed  bool
	summary string
}

// Memoize wraps reg with the verdict memo. The returned value satisfies the
// same call shapes as *Registry (Run with a prover name; Runner for the
// structural graphtools.ProverRunner view), so it slots into the loop's
// proverResolver unchanged.
func Memoize(reg *Registry) *MemoRegistry {
	return &MemoRegistry{reg: reg, cache: make(map[string]memoEntry)}
}

// memoKey derives the cache key: prover name, goal id, sha256 of the sorted
// evidence node ids. Only ids — identical summaries under new node ids are
// new evidence (a fresh record_fact) and must re-judge.
func memoKey(name string, goalID int64, evidence []engine.Node) string {
	ids := make([]int64, 0, len(evidence))
	for _, ev := range evidence {
		ids = append(ids, ev.ID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.FormatInt(id, 10)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, ",")))
	return fmt.Sprintf("%s/%d/%s", name, goalID, hex.EncodeToString(sum[:]))
}

// Run resolves the named prover and executes it against (goal, evidence),
// returning the cached verdict for a repeated identical evidence set.
func (m *MemoRegistry) Run(ctx context.Context, name string, taskID int64, goal engine.Node, evidence []engine.Node) (bool, string, error) {
	key := memoKey(name, goal.ID, evidence)
	m.mu.Lock()
	if hit, ok := m.cache[key]; ok {
		m.mu.Unlock()
		return hit.passed, hit.summary, nil
	}
	m.mu.Unlock()

	passed, summary, err := m.reg.Run(ctx, name, taskID, goal, evidence)
	if err != nil {
		return passed, summary, err // infra failures retry on the next attempt
	}
	m.mu.Lock()
	m.cache[key] = memoEntry{passed: passed, summary: summary}
	m.mu.Unlock()
	return passed, summary, nil
}

// Runner returns the named prover wrapped so its Run goes through the memo.
func (m *MemoRegistry) Runner(name string) (Prover, error) {
	inner, err := m.reg.Runner(name)
	if err != nil {
		return nil, err
	}
	return &memoProver{memo: m, inner: inner, name: name}, nil
}

// memoProver adapts one memoized prover to the Prover interface (its Run
// signature is structurally identical to graphtools.ProverRunner's).
type memoProver struct {
	memo  *MemoRegistry
	inner Prover
	name  string
}

func (p *memoProver) Spec() pack.ProverSpec { return p.inner.Spec() }

// Run implements Prover via the memo.
func (p *memoProver) Run(ctx context.Context, taskID int64, goal engine.Node, evidence []engine.Node) (bool, string, error) {
	return p.memo.Run(ctx, p.name, taskID, goal, evidence)
}
