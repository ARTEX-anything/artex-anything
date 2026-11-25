package guard

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/artex-anything/artex-anything/pack"
)

func spec(rules ...pack.GuardRule) pack.GuardSpec { return pack.GuardSpec{Rules: rules} }

// First matching rule in declaration order wins (later rules for the same
// tool never override it), and no match at all → allow.
func TestFirstMatchWinsAndNoMatchAllows(t *testing.T) {
	e, err := New(spec(
		pack.GuardRule{Action: ActionDeny, Match: pack.GuardRuleMatch{Tool: "deploy"}, Reason: "deploys are manual"},
		pack.GuardRule{Action: ActionAllow, Match: pack.GuardRuleMatch{Tool: "deploy"}},
	))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	d := e.Evaluate("deploy", json.RawMessage(`{}`))
	if d.Action != ActionDeny || d.Reason != "deploys are manual" {
		t.Errorf("deploy = %+v, want deny with the first rule's reason", d)
	}

	d = e.Evaluate("Deploy", nil) // tool match is case-insensitive
	if d.Action != ActionDeny {
		t.Errorf("Deploy = %+v, want deny (case-insensitive tool match)", d)
	}

	d = e.Evaluate("read_log", json.RawMessage(`{"path":"/var/log/x"}`))
	if d.Action != ActionAllow || d.Reason != "" {
		t.Errorf("read_log = %+v, want plain allow (no rule matched)", d)
	}
}

// Regex patterns: unanchored regex match over the serialized input (so
// patterns see the JSON encoding — `"rm"`, `"git","push"` — not the
// pre-serialization argument vector).
func TestRegexMatch(t *testing.T) {
	e, err := New(spec(
		pack.GuardRule{Action: ActionDeny, Match: pack.GuardRuleMatch{Tool: "bash", Input: `"rm"|--no-preserve-root`}, Reason: "destructive command"},
		pack.GuardRule{Action: ActionAsk, Match: pack.GuardRuleMatch{Tool: "bash", Input: `"git","push"|"curl"`}, Reason: "publishing"},
	))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	cases := []struct {
		input  string
		action string
		reason string
	}{
		{`{"args":["rm","-rf","/"]}`, ActionDeny, "destructive command"},
		{`{"args":["ls","-la"]}`, ActionAllow, ""},
		{`{"args":["git","push","origin","main"]}`, ActionAsk, "publishing"},
		{`{"args":["git","status"]}`, ActionAllow, ""},
	}
	for _, tc := range cases {
		d := e.Evaluate("bash", json.RawMessage(tc.input))
		if d.Action != tc.action || d.Reason != tc.reason {
			t.Errorf("input %s: got %+v, want action=%s reason=%q", tc.input, d, tc.action, tc.reason)
		}
	}
}

// An input pattern must actually constrain: the same tool with an input
// rule does not match when the input does not match, and a rule with an
// empty match.input matches every input for its tool.
func TestEmptyInputRuleMatchesAnyInput(t *testing.T) {
	e, err := New(spec(
		pack.GuardRule{Action: ActionAsk, Match: pack.GuardRuleMatch{Tool: "write_file"}, Reason: "writes need approval", TimeoutSeconds: 42},
		pack.GuardRule{Action: ActionDeny, Match: pack.GuardRuleMatch{Tool: "drop_db", Input: `confirm`}, Reason: "no"},
	))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	for _, input := range []json.RawMessage{nil, json.RawMessage(`{}`), json.RawMessage(`{"anything":1}`)} {
		d := e.Evaluate("write_file", input)
		if d.Action != ActionAsk || d.Reason != "writes need approval" {
			t.Errorf("write_file input %s: got %+v, want ask (empty-input rule)", input, d)
		}
		if d.Timeout != 42*time.Second {
			t.Errorf("write_file input %s: timeout = %s, want 42s (rule round-trip)", input, d.Timeout)
		}
	}

	if d := e.Evaluate("drop_db", json.RawMessage(`{"mode":"safe"}`)); d.Action != ActionAllow {
		t.Errorf("drop_db safe: got %+v, want allow (pattern not matched)", d)
	}
	if d := e.Evaluate("drop_db", json.RawMessage(`{"mode":"confirm"}`)); d.Action != ActionDeny {
		t.Errorf("drop_db confirm: got %+v, want deny", d)
	}
}

// Invalid regex patterns and unknown actions are rejected at construction.
func TestNewRejectsBadRules(t *testing.T) {
	if _, err := New(spec(pack.GuardRule{Action: ActionDeny, Match: pack.GuardRuleMatch{Tool: "x", Input: "(unbalanced"}})); err == nil {
		t.Error("invalid regex: New must error")
	}
	if _, err := New(spec(pack.GuardRule{Action: "explode", Match: pack.GuardRuleMatch{Tool: "x"}})); err == nil {
		t.Error("unknown action: New must error")
	}
	if _, err := New(spec(pack.GuardRule{Action: "", Match: pack.GuardRuleMatch{Tool: "x"}})); err == nil {
		t.Error("empty action: New must error")
	}
	if _, err := New(spec()); err != nil {
		t.Errorf("empty spec: New = %v, want ok", err)
	}
}

// SerializeInput defines what patterns match against: valid JSON compacted,
// invalid JSON passed through as text, absent input as "null".
func TestSerializeInput(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{in: "{\"a\": 1,  \"b\": [2, 3]}", want: "{\"a\":1,\"b\":[2,3]}"},
		{in: "", want: "null"},
	}
	for _, tc := range cases {
		if got := SerializeInput(json.RawMessage(tc.in)); got != tc.want {
			t.Errorf("SerializeInput(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// Non-JSON bytes survive verbatim so substring rules still work on
	// broken model output.
	if got := SerializeInput(json.RawMessage(`not json`)); got != "not json" {
		t.Errorf("SerializeInput(non-json) = %q, want verbatim", got)
	}
}
