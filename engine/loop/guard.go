// guard.go: enforcement of pack.GuardSpec decisions inside the engine loop.
//
// The evaluator (engine/guard) decides allow | deny | ask; this file turns
// those decisions into norma permission.Decisions (allow→Allowed, deny→
// Denied with the reason, ask→the AskPolicy flow documented on decide).
// The evaluator is consulted for every non-graph tool call: pack CLI tools
// (via their Spec.Permissions) and the norma built-ins (Bash, Write, … via
// a wrapping CoreTool). Graph tools keep their own self-allow — they are
// the agent's structured write-back into the reasoning graph, not actions
// on the world.
package loop

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"

	"github.com/artex-anything/artex-anything/engine/guard"
)

// guardPolicy carries everything one tool call's permission check needs.
// One instance per run; immutable after construction and safe for
// concurrent use (the Evaluator is, and ApprovalSink implementations are
// store-backed).
type guardPolicy struct {
	eval      *guard.Evaluator
	ask       AskPolicy
	approvals ApprovalSink
	taskID    int64
	logf      func(format string, args ...any)
}

// guardDecision converts an evaluator Decision into a permission.Decision,
// running the ask flow (queue or deny) when needed.
func (g *guardPolicy) decide(ctx context.Context, toolName string, input json.RawMessage) permission.Decision {
	if g == nil || g.eval == nil {
		return permission.Allowed() // no guard configured: allow-all
	}
	d := g.eval.Evaluate(toolName, input)
	switch d.Action {
	case guard.ActionAllow:
		return permission.Allowed()
	case guard.ActionDeny:
		return permission.Denied(denyMessage(d.Reason))
	case guard.ActionAsk:
		// fall through to the ask flow below
	}

	if g.ask == AskQueue {
		if g.approvals == nil {
			// AskQueue without a sink: queue mode was wired with no approval
			// ledger. Fail CLOSED — an ask rule exists precisely because the
			// call is sensitive, and silently allowing it on a wiring mistake
			// turns the guard into decoration (repo-audit self-campaign
			// finding #127). Deny with the rule's reason; the run proceeds
			// without the call.
			g.logf("guard: AskQueue wired without an ApprovalSink; denying %s (fail closed)", toolName)
			return permission.Denied(denyMessage(d.Reason))
		}
		timeout := d.Timeout
		if timeout <= 0 {
			timeout = DefaultAskTimeout
		}
		id, err := g.approvals.Create(ctx, g.taskID, toolName, guard.SerializeInput(input), timeout)
		if err != nil {
			g.logf("guard: creating approval for %s: %v (denying)", toolName, err)
			return permission.Denied(denyMessage(d.Reason))
		}
		approved, reason := g.pollApproval(ctx, id, timeout)
		if approved {
			return permission.Allowed()
		}
		return permission.Denied(denyMessage(d.Reason) + " (ask not approved" + reasonSuffix(reason) + ")")
	}
	// AskDeny (headless default).
	return permission.Denied("blocked by guard policy (ask, headless): " + d.Reason)
}

// pollApproval blocks until the approval is decided, the window expires
// (deny), or the run context is cancelled (deny). Polls every 500ms.
func (g *guardPolicy) pollApproval(ctx context.Context, id int64, timeout time.Duration) (bool, string) {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(askPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, ""
		case <-deadline.C:
			return false, "timed out"
		case <-ticker.C:
			approved, decided, reason, err := g.approvals.Result(ctx, g.taskID, id)
			if err != nil {
				g.logf("guard: polling approval #%d: %v", id, err)
				continue
			}
			if decided {
				return approved, reason
			}
		}
	}
}

func denyMessage(reason string) string {
	if reason == "" {
		return "denied by guard"
	}
	return "denied by guard: " + reason
}

func reasonSuffix(reason string) string {
	if reason == "" {
		return ")"
	}
	return ", " + reason + ")"
}

// runPolicy builds the run's guardPolicy from the Config.
func (s *state) runPolicy() *guardPolicy {
	return &guardPolicy{
		eval:      s.cfg.Guard,
		ask:       s.askPolicy,
		approvals: s.cfg.Approvals,
		taskID:    s.cfg.TaskID,
		logf:      s.logf,
	}
}

// GuardPolicy is the exported handle on a guard policy for hosts outside the
// loop (the manager chat path). One instance per chat turn, built fresh with
// NewGuardPolicy; nil eval = allow-all.
type GuardPolicy struct{ inner *guardPolicy }

// NewGuardPolicy builds a policy over a compiled guard evaluator (guard.New
// of the pack's GuardSpec). eval may be nil (allow-all). The remaining
// parameters mirror the loop's Config: ask flow, approval sink, task id, log.
func NewGuardPolicy(eval *guard.Evaluator, ask AskPolicy, approvals ApprovalSink, taskID int64, logf func(format string, args ...any)) *GuardPolicy {
	return &GuardPolicy{inner: &guardPolicy{
		eval:      eval,
		ask:       ask,
		approvals: approvals,
		taskID:    taskID,
		logf:      logf,
	}}
}

// Decide routes one (tool, input) call through the guard rules.
func (p *GuardPolicy) Decide(ctx context.Context, toolName string, input json.RawMessage) permission.Decision {
	return p.inner.decide(ctx, toolName, input)
}

// WrapDefaults routes every tool's permission self-check through this policy
// (the norma built-ins' own Specs know nothing of pack guard rules).
func (p *GuardPolicy) WrapDefaults(tools []tool.CoreTool) []tool.CoreTool {
	return guardTools(tools, p.inner)
}

// guardedTool wraps a CoreTool, routing its permission self-check through
// the run's guard policy (used for the norma built-ins, whose own Specs
// ask-then-deny under ModeDefault and know nothing of pack guard rules).
type guardedTool struct {
	tool.CoreTool
	policy *guardPolicy
}

func (t guardedTool) CheckPermissions(ctx context.Context, input json.RawMessage, pc permission.Context) permission.Decision {
	return t.policy.decide(ctx, t.CoreTool.Name(), input)
}

// guardTools wraps every tool in the slice with the run's guard policy.
// Graph tools are never passed here (they keep their own self-allow).
func guardTools(tools []tool.CoreTool, p *guardPolicy) []tool.CoreTool {
	if len(tools) == 0 {
		return tools
	}
	out := make([]tool.CoreTool, len(tools))
	for i, t := range tools {
		out[i] = guardedTool{CoreTool: t, policy: p}
	}
	return out
}
