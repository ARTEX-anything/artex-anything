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
	"strings"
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
const emptyTurnNudge = "【空转提醒】你上一轮只输出了思考过程，既没有给出正文回复，也没有调用任何工具，" +
	"这一轮等于没有产出。请直接执行你刚才想好的下一步：要么调用工具，要么给出结论文字。不要重复思考。"

// steerPrefix frames a drained steering message handed back to the model
// (ARTEX's 【规划者实时纠偏】, which matches this codebase's Chinese prompt
// style).
const steerPrefix = "【规划者实时纠偏】"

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
			"\n（这是规划者对本意图的即时指令；本次工具调用未执行，请据此调整下一步。若与你当前打算冲突，以此为准。）", nil
	}
	if h.inner != nil {
		return h.inner.PreToolUse(ctx, name, input)
	}
	return false, "", nil
}

func (h steerHooks) PostToolUse(ctx context.Context, name string, input, result []byte, isErr bool) {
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
