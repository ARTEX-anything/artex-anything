// Package guard evaluates a pack's GuardSpec rules against tool calls:
// the first matching rule (in pack declaration order) decides
// allow | deny | ask; no match means allow.
//
// Rules come from pack.yaml (`guard.rules`): each names a tool (case-
// insensitive equality), optionally a pattern matched against the
// serialized tool input, an action, a human-readable reason, and — for
// ask rules — a per-rule timeout used by the caller's approval flow.
// Patterns are Go regular expressions compiled at Evaluator construction:
// an invalid pattern fails New, never Evaluate (fail closed at load time,
// never at enforcement time).
//
// The Evaluator is immutable after construction and safe for concurrent
// use. Decision semantics live here; enforcement (deny replies, ask
// queueing/polling) lives in the caller (engine/loop).
package guard

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/artex-anything/artex-anything/pack"
)

// Actions a guard rule can take.
const (
	ActionAllow = "allow"
	ActionDeny  = "deny"
	ActionAsk   = "ask"
)

// Decision is the outcome of evaluating one tool call against a GuardSpec.
// Action is one of the Action* constants. Reason carries the matching
// rule's human-readable explanation (empty when the rule declares none or
// no rule matched). Timeout is the ask-rule's approval window (0 = caller
// applies its own default).
type Decision struct {
	Action  string
	Reason  string
	Timeout time.Duration
}

// compiledRule is one GuardRule with its input pattern pre-compiled.
type compiledRule struct {
	action  string
	reason  string
	timeout time.Duration
	tool    string
	input   *regexp.Regexp // nil = match any input
}

// Evaluator evaluates tool calls against a pack.GuardSpec. Construct with
// New; the zero value denies nothing (but is not usable — use New).
type Evaluator struct {
	rules []compiledRule
}

// New compiles spec's rules into an Evaluator. Invalid regex patterns and
// unknown actions are construction-time errors.
func New(spec pack.GuardSpec) (*Evaluator, error) {
	e := &Evaluator{rules: make([]compiledRule, 0, len(spec.Rules))}
	for i, r := range spec.Rules {
		switch r.Action {
		case ActionAllow, ActionDeny, ActionAsk:
		default:
			return nil, fmt.Errorf("guard: rule %d (tool %q): action %q must be one of allow|deny|ask", i, r.Match.Tool, r.Action)
		}
		cr := compiledRule{
			action: r.Action,
			reason: r.Reason,
			tool:   r.Match.Tool,
		}
		if r.TimeoutSeconds > 0 {
			cr.timeout = time.Duration(r.TimeoutSeconds) * time.Second
		}
		if pattern := r.Match.Input; pattern != "" {
			re, err := regexp.Compile(pattern)
			if err != nil {
				return nil, fmt.Errorf("guard: rule %d (tool %q): invalid input pattern %q: %w", i, r.Match.Tool, pattern, err)
			}
			cr.input = re
		}
		e.rules = append(e.rules, cr)
	}
	return e, nil
}

// Evaluate returns the decision for one tool call: the first rule whose
// tool matches (case-insensitive) and whose input pattern (if any) matches
// the serialized input wins; no match → allow.
func (e *Evaluator) Evaluate(toolName string, input json.RawMessage) Decision {
	serialized := SerializeInput(input)
	for _, r := range e.rules {
		if !strings.EqualFold(r.tool, toolName) {
			continue
		}
		if r.input != nil && !r.input.MatchString(serialized) {
			continue
		}
		return Decision{Action: r.action, Reason: r.reason, Timeout: r.timeout}
	}
	return Decision{Action: ActionAllow}
}

// SerializeInput renders a tool call's raw JSON input as the string guard
// patterns match against: the raw bytes when they are valid JSON (compacted
// by encoding/json), the raw text when they are not, and "null" when the
// call carries no input at all.
func SerializeInput(input json.RawMessage) string {
	if len(input) == 0 {
		return "null"
	}
	b, err := json.Marshal(input)
	if err != nil {
		return string(input)
	}
	return string(b)
}
