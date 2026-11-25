package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// The full HITL approvals loop through the HTTP surface: a guard "ask" rule
// blocks a real AskQueue engine run, the pending approval appears on
// GET /api/approvals/pending, POST .../decide unblocks the run, and the
// decision is persisted (approve) with the tool actually executing.
func TestApprovalDecideUnblocksRun(t *testing.T) {
	packYAML := packFixtureYAML("dev", `
guard:
  rules:
    - action: ask
      match:
        tool: Bash
        input: "echo"
      reason: human decides shell echoes
      timeoutSeconds: 30
tuning:
  workers: 1
  heartbeatSeconds: 1
`)
	prov := &scriptProvider{turns: []scriptTurn{
		{tool: "Bash", input: `{"command":"echo approval-flow-probe"}`},
		{text: "NOOP"},
	}}
	f := newTestServer(t, fixtureOpts{provider: prov, packYAML: packYAML})
	taskID := f.startTask("approval goal")

	// The ask blocks the run; the pending approval surfaces.
	var pending struct {
		Approvals []approvalDTO `json:"approvals"`
	}
	ok := waitForNoFail(30*time.Second, func() bool {
		res := f.do("GET", "/api/approvals/pending", "")
		if res.Code != http.StatusOK {
			return false
		}
		decodeInto(t, res, &pending)
		return len(pending.Approvals) == 1
	})
	if !ok {
		t.Fatalf("pending approval never appeared; approvals: %+v", pending.Approvals)
	}
	a := pending.Approvals[0]
	if a.Tool != "Bash" || a.Status != "pending" {
		t.Errorf("pending approval = %+v", a)
	}
	if !strings.Contains(a.Input, "approval-flow-probe") {
		t.Errorf("approval input does not carry the serialized call: %q", a.Input)
	}

	// A human approves through the API; the run unblocks and the command
	// executes.
	body := fmt.Sprintf(`{"approve":true,"reason":"looked fine"}`)
	res := f.do("POST", fmt.Sprintf("/api/approvals/%d/decide", a.ID), body)
	if res.Code != http.StatusOK {
		t.Fatalf("decide: %d %s", res.Code, res.Body.String())
	}

	approved := false
	waitFor(t, 30*time.Second, func() bool {
		appr, err := f.stores["dev"].ApprovalResult(context.Background(), taskID, a.ID)
		if err != nil {
			return false
		}
		approved = appr.Status == "approved" && appr.Reason == "looked fine"
		return approved
	})
	if !approved {
		t.Errorf("approval %d not approved with reason", a.ID)
	}

	// The tool_result row lands once the unblocked call executes.
	var sawResult bool
	waitFor(t, 30*time.Second, func() bool {
		rows, err := f.stores["dev"].TailActivity(context.Background(), taskID, 0, 0)
		if err != nil {
			return false
		}
		for _, r := range rows {
			if r.Kind == "tool_result" && r.Tool == "Bash" {
				sawResult = true
			}
		}
		return sawResult
	})
	if !sawResult {
		t.Errorf("no Bash tool_result row after approval")
	}

	// Deciding a decided approval is a 409 (CAS).
	res = f.do("POST", fmt.Sprintf("/api/approvals/%d/decide", a.ID), body)
	if res.Code != http.StatusConflict {
		t.Errorf("second decide: %d, want 409", res.Code)
	}

	f.settleTask(taskID)
}

// The chat (HITL main role) round-trip: the human turn and the assistant
// reply both land on the ledger as worker="main" rows.
func TestChatRoundTrip(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	taskID := f.startTask("chat goal")

	res := f.do("POST", "/api/chat", fmt.Sprintf(`{"taskID":%d,"text":"what is the state of the graph?"}`, taskID))
	if res.Code != http.StatusAccepted {
		t.Fatalf("chat: %d %s", res.Code, res.Body.String())
	}
	waitFor(t, 20*time.Second, func() bool {
		rows, err := f.stores["dev"].TailActivity(context.Background(), taskID, 0, 0)
		if err != nil {
			return false
		}
		var user, result bool
		for _, r := range rows {
			if r.Worker != "main" {
				continue
			}
			if r.Kind == "user" && strings.Contains(r.Summary, "what is the state") {
				user = true
			}
			if r.Kind == "result" {
				result = true
			}
		}
		return user && result
	})

	// Continuity: the second turn's session input carries the prior turns
	// (fresh session per turn, persisted transcript).
	f.do("POST", "/api/chat", fmt.Sprintf(`{"taskID":%d,"text":"follow-up question"}`, taskID))
	waitFor(t, 20*time.Second, func() bool {
		rows, _ := f.stores["dev"].TailActivity(context.Background(), taskID, 0, 0)
		users := 0
		for _, r := range rows {
			if r.Worker == "main" && r.Kind == "user" {
				users++
			}
		}
		return users >= 2
	})

	// Chat on an unknown task is a 404.
	res = f.do("POST", "/api/chat", `{"taskID":424242,"text":"hi"}`)
	if res.Code != http.StatusNotFound {
		t.Errorf("chat on unknown task: %d, want 404", res.Code)
	}
}

// Graph reads: the graph endpoint returns the six reserved kinds and only
// edges between them; entities have their own endpoint.
func TestGraphReads(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	taskID := f.startTask("graph goal")
	st := f.stores["dev"]
	ctx := context.Background()

	// Seed a small graph directly.
	goalID, err := st.AddNode(ctx, taskID, "goal", map[string]any{"criteria": "g"}, 0, "open", "origin")
	if err != nil {
		t.Fatal(err)
	}
	intentID, err := st.AddNode(ctx, taskID, "intent", map[string]any{"summary": "do it"}, 1, "open", "planner")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Link(ctx, taskID, goalID, "spawns", intentID); err != nil {
		t.Fatal(err)
	}
	entID, err := st.UpsertEntity(ctx, taskID, "item", map[string]any{"name": "thing"})
	if err != nil {
		t.Fatal(err)
	}

	res := f.do("GET", fmt.Sprintf("/api/tasks/%d/graph", taskID), "")
	var out struct {
		Nodes []nodeDTO `json:"nodes"`
		Edges []edgeDTO `json:"edges"`
	}
	decodeInto(t, res, &out)
	if len(out.Nodes) != 2 {
		t.Fatalf("graph nodes = %d, want 2", len(out.Nodes))
	}
	if len(out.Edges) != 1 || out.Edges[0].From != goalID || out.Edges[0].To != intentID || out.Edges[0].Rel != "spawns" {
		t.Errorf("edges = %+v", out.Edges)
	}

	res = f.do("GET", fmt.Sprintf("/api/tasks/%d/nodes/%d", taskID, intentID), "")
	var node nodeDTO
	decodeInto(t, res, &node)
	if node.ID != intentID || node.Payload["summary"] != "do it" {
		t.Errorf("node = %+v", node)
	}

	res = f.do("GET", fmt.Sprintf("/api/tasks/%d/entities", taskID), "")
	var ents struct {
		Entities []entityDTO `json:"entities"`
	}
	decodeInto(t, res, &ents)
	if len(ents.Entities) != 1 || ents.Entities[0].ID != entID {
		t.Errorf("entities = %+v", ents.Entities)
	}

	// Overview: graphtools OverviewJSON (windows + metrics).
	res = f.do("GET", fmt.Sprintf("/api/tasks/%d/overview", taskID), "")
	if res.Code != http.StatusOK {
		t.Errorf("overview: %d %s", res.Code, res.Body.String())
	}
	var ov map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &ov); err != nil {
		t.Errorf("overview body: %v", err)
	}

	// Usage endpoint (zero totals on a fresh graph).
	res = f.do("GET", fmt.Sprintf("/api/tasks/%d/usage", taskID), "")
	var usage struct {
		InputTokens int64 `json:"input_tokens"`
	}
	decodeInto(t, res, &usage)

	res = f.do("GET", "/api/usage", "")
	if res.Code != http.StatusOK {
		t.Errorf("cross-task usage: %d", res.Code)
	}
}
