// steer.go: the per-intent hook wrapper.
// Ported from ARTEX server/engine.go:526-620 steerHooks (AGPL-3.0); adapted: the
// empty-turn nudge limit is the fixed default (no empty-response-retry
// config knob in this engine), inner is nil today (this engine wires no
// other hooks yet — the short-circuit seam is kept for the guard-hook
// stage), and the message texts follow this codebase's Chinese prompt house
// style, which is also ARTEX's.
//
// The harness has no mid-stream injection: steering lands at the next
// PreToolUse boundary, where the PENDING tool call is blocked and the
// drained message is handed back to the model, which re-plans its next step
// with all gathered context intact. Stop adds the empty-turn continuation
// nudge: a thinking-only turn would otherwise end the run with an empty
// summary — the SDK's empty-RESPONSE retry never fires for it, because
// thinking deltas are events.
package loop

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
)

// steerHooks wraps nothing today (inner is nil) so a run without queued
// steering behaves exactly as before.
type steerHooks struct {
	inner harness.HookRunner
	drain func() (string, bool)
	// nudges counts the empty-turn continuation nudges already injected for
	// THIS intent, capped at limit. A pointer: the harness holds a value
	// copy of steerHooks, so the counter must be shared.
	nudges *atomic.Int64
	// limit caps the empty-turn nudges per intent; <=0 disables the layer.
	limit int
	// loop, when non-nil, is this intent's stuck detector (item: OpenHands-
	// style deterministic loop breaker). A pointer: steerHooks is copied by
	// value into the session options, so the detector's window and counter
	// must be shared.
	loop *loopDetector
	// label identifies the intent in logs ("worker-0 #42").
	label string
	logf  func(format string, args ...any)
}

// defaultEmptyTurnNudges is the per-intent cap on empty-turn continuation
// nudges. This counts the TOTAL per intent, not consecutive: the harness's
// stopHookActive already caps a consecutive thinking-only streak at one, and
// the quota only refreshes after a real tool round — this gate exists for the
// pathological "tool → thinking-only → nudge → tool → thinking-only" loop
// that would otherwise burn the intent's budget.
const defaultEmptyTurnNudges = 2

// emptyTurnNudge is the continuation instruction injected on a thinking-only
// turn: the model produced neither text nor a tool call, so the harness sees
// a natural end. The input must CHANGE for the behavior to change — telling
// the model to act on the thinking it already produced is the only lever.
const emptyTurnNudge = "[empty-turn reminder] Your previous turn produced only thinking — no reply text and no tool call, so the round had no output. " +
	"Act on the step you just reasoned out: either call a tool or write your conclusion. Do not re-think it."

// steerPrefix frames a drained steering message handed back to the model
// (ARTEX's planner-real-time-steer framing, translated to this engine's
// English prompt house style).
const steerPrefix = "[planner steer — real-time correction]"

// isThinkingOnlyTurn reports whether the latest assistant turn produced
// neither text nor a tool call — i.e. the model spent the whole round
// thinking.
func isThinkingOnlyTurn(messages []llm.Message) bool {
	for i := len(messages) - 1; i >= 0; i-- {
		m := messages[i]
		if m.Role != llm.RoleAssistant {
			continue
		}
		return strings.TrimSpace(m.Text()) == "" && len(m.ToolUses()) == 0
	}
	return false
}

func (h steerHooks) PreToolUse(ctx context.Context, name string, input []byte) (bool, string, []byte) {
	if msg, ok := h.drain(); ok {
		return true, steerPrefix + msg +
			"\n(This is the planner's immediate instruction for this intent; the pending tool call was NOT executed. Adjust your next step accordingly — where it conflicts with your current plan, this wins.)", nil
	}
	if h.loop != nil {
		if msg, blocked := h.loop.check(name, input); blocked {
			return true, msg, nil
		}
	}
	if h.inner != nil {
		return h.inner.PreToolUse(ctx, name, input)
	}
	return false, "", nil
}

func (h steerHooks) PostToolUse(ctx context.Context, name string, input, result []byte, isErr bool) {
	if h.loop != nil {
		// Only EXECUTED calls reach PostToolUse (the harness returns before
		// it for hook-blocked calls), so a blocked call never enters the
		// window — the blocked attempt itself cannot fabricate a "different"
		// history entry.
		h.loop.record(name, input, result)
	}
	if h.inner != nil {
		h.inner.PostToolUse(ctx, name, input, result, isErr)
	}
}

// Stop layers the empty-turn continuation over inner's semantics: a
// thinking-only turn is not a completed intent, so inject a continuation
// instruction — unless inner already decided to hard-stop or inject its own
// message, the per-intent quota is exhausted, or the layer is disabled
// (limit <= 0).
func (h steerHooks) Stop(ctx context.Context, messages []llm.Message) (bool, []string, string) {
	var (
		prevent  bool
		blocking []string
		msg      string
	)
	if h.inner != nil {
		prevent, blocking, msg = h.inner.Stop(ctx, messages)
	}
	if prevent || len(blocking) > 0 || h.nudges == nil || h.limit <= 0 || !isThinkingOnlyTurn(messages) {
		return prevent, blocking, msg
	}
	n := h.nudges.Add(1)
	if n > int64(h.limit) {
		h.log("empty turn (thinking-only, no text/tool call) reached the nudge cap %d for %s; letting the run finish", h.limit, h.label)
		return prevent, blocking, msg
	}
	h.log("empty turn (thinking-only, no text/tool call) for %s; injecting continuation nudge (%d/%d)", h.label, n, h.limit)
	return false, []string{emptyTurnNudge}, ""
}

// log is nil-tolerant (steerHooks is copied by value into the session
// options; logf travels with the closure that built it).
func (h steerHooks) log(format string, args ...any) {
	if h.logf != nil {
		h.logf(format, args...)
	}
}

// ---------------------------------------------------------------------------
// Stuck detector (OpenHands-style deterministic loop breaker)
//
// Every EXECUTED tool call is recorded as a (tool name + normalized input
// hash → result hash) pair in a rolling window of the last loopWindow calls.
// Before a pending call executes, if the IDENTICAL (input → result) pair has
// occurred loopRepeatThreshold times in the window, the call is blocked with
// a loop-break message (change approach, or record what you have as a fact
// and stop). Separate budget: at most defaultLoopInterventions blocks per
// intent — its own counter, never shared with the empty-turn nudge quota.
//
// Design choice (documented per the fix round): we use the simpler of the
// two candidate trip conditions — "≥3 identical pairs anywhere in the
// rolling window" — NOT the stricter "consecutively with no intervening
// distinct call". Rationale: a legitimate alternating pattern
// (A,B,A,B,A,B) is progress, and the window itself (8 calls) already keeps
// the detector local; the consecutive variant adds state for little gain,
// while identical input yielding an identical result 3 times in 8 calls is
// never new information regardless of interleaving.
//
// Read-only seam (re-reading a file between edits legitimately repeats):
// with the ≥3-in-window rule, at most two intervening distinct calls are
// tolerated before the block — enough for the edit-between-reads pattern
// (read, edit, read is A,B,A = 2 identical), while a truly stuck retry
// loop (read, read, read) trips on the third. Hits the spec's intent with
// zero extra bookkeeping.

const (
	// loopWindow is the rolling window size (last N executed calls).
	loopWindow = 8
	// loopRepeatThreshold is how many identical (input → result) pairs in
	// the window trip the block.
	loopRepeatThreshold = 3
	// defaultLoopInterventions is the per-intent cap on loop-break blocks.
	defaultLoopInterventions = 2
)

// loopRecord is one executed call: identity (tool + normalized input) and
// the hash of the result it produced.
type loopRecord struct {
	key    string
	result string
}

// loopDetector maintains the rolling window and the intervention budget for
// ONE intent's session. All methods are safe for concurrent use (the harness
// executes tool calls serially, but the budget counter is atomic anyway to
// match the nudges pattern).
type loopDetector struct {
	mu     sync.Mutex
	window []loopRecord
	// interventions counts loop-break blocks already issued for this intent.
	interventions *atomic.Int64
	label         string
	logf          func(format string, args ...any)
}

// loopKey is the call identity: tool name + hash of the normalized input
// (JSON re-marshal, so key order and whitespace never mask a repeat).
func loopKey(name string, input []byte) string {
	var v any
	if err := json.Unmarshal(input, &v); err == nil {
		if b, err := json.Marshal(v); err == nil {
			input = b
		}
	}
	sum := sha256.Sum256(append([]byte(name+"\x1f"), input...))
	return hex.EncodeToString(sum[:8])
}

func loopResultHash(result []byte) string {
	sum := sha256.Sum256(result)
	return hex.EncodeToString(sum[:8])
}

// check decides whether the pending (name, input) call is a stuck repeat.
// It matches against the result the most recent identical call produced; the
// pending call is blocked when that exact pair already filled the threshold
// in the window. Returns (message, true) when blocked.
func (d *loopDetector) check(name string, input []byte) (string, bool) {
	key := loopKey(name, input)
	d.mu.Lock()
	defer d.mu.Unlock()
	last := ""
	found := false
	for _, r := range d.window {
		if r.key == key {
			last = r.result
			found = true
		}
	}
	if !found {
		return "", false
	}
	n := 0
	for _, r := range d.window {
		if r.key == key && r.result == last {
			n++
		}
	}
	if n < loopRepeatThreshold {
		return "", false
	}
	if d.interventions == nil || d.interventions.Load() >= int64(defaultLoopInterventions) {
		d.logf("stuck-detector budget exhausted for %s; letting the repeated call through", d.label)
		return "", false
	}
	d.interventions.Add(1)
	d.logf("loop detected for %s: tool %s produced the identical result %d times (intervention %d/%d)",
		d.label, name, n, d.interventions.Load(), defaultLoopInterventions)
	msg := fmt.Sprintf("[loop detected] Tool %s has now been called %d times with byte-identical input, returning the identical result each time (this call was blocked). Repetition yields no new information. Change approach immediately: use a different input/tool/idea, or write back what you already know via record_fact and end this intent.",
		name, n)
	return msg, true
}

// record appends one executed call to the rolling window.
func (d *loopDetector) record(name string, input, result []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.window = append(d.window, loopRecord{key: loopKey(name, input), result: loopResultHash(result)})
	if len(d.window) > loopWindow {
		d.window = d.window[len(d.window)-loopWindow:]
	}
}
