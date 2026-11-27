// supervise.go: the planner's real-time work supervision tools.
// Ported from ARTEX agent/tools.go:1677-1737 kill_work + steer_work (AGPL-3.0); adapted:
// translated to English per the graph-tool house style, delegating to
// Control instead of ARTEX's engine hooks, and validating intent ids
// through the store's GetNode instead of ARTEX's toolset. get_worker_output
// is NOT ported here: graphtools already registers it
// (engine/graphtools/tools.go workerOutputTool — the latest settled result
// row of the intent), so a second registration would collide in the planner
// namespace.
//
// The tools self-allow permissions like the graph tools: they are internal
// engine state transitions, not actions on the world, so the guard layer
// does not gate them.
package loop

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"

	"github.com/artex-anything/artex-anything/engine/store"
)

// supervisionPromptBlock is appended to the rendered planner prompt only for
// runs with a live Control handle (the tools exist exactly then).
const supervisionPromptBlock = `

[Live supervision] You hold supervision tools over running work this round: steer_work injects a course correction into a running intent without interrupting it (the worker receives it before its next action and adjusts — existing progress is not lost); kill_work terminates an off-track intent (marked stopped, never auto-reclaimed). Use steer_work for within-intent corrections; kill_work only when the whole direction is wrong, then dispatch a new intent. Consult get_worker_output to read an intent's recorded output before deciding.`

// intentIDArg parses the intent_id argument (integer; ARTEX also tolerated
// numeric strings — the pid helper — so accept both).
func intentIDArg(raw json.RawMessage) int64 {
	if len(raw) == 0 {
		return 0
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if _, err := fmt.Sscanf(s, "%d", &n); err == nil {
			return n
		}
	}
	return 0
}

// isIntentNode validates that id names an intent node of the task (the
// supervision tools reject goal/fact ids exactly like ARTEX's node check).
func isIntentNode(ctx context.Context, st store.GraphStore, taskID, id int64) bool {
	node, err := st.GetNode(ctx, taskID, id)
	return err == nil && node.Kind == "intent"
}

// steerWorkTool injects a course-correction into a running intent without
// killing it (Ported from ARTEX agent/tools.go steerWorkTool).
func steerWorkTool(c *Control, st store.GraphStore, taskID int64) tool.CoreTool {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"intent_id": map[string]any{"type": "integer", "description": "The intent id to steer (the work handle)."},
			"message":   map[string]any{"type": "string", "description": "The course-correction for the worker: state clearly what to stop doing and what to pivot to."},
		},
		"required": []string{"intent_id", "message"},
	}
	return tool.Build(tool.Spec{
		Name: "steer_work",
		Description: "Inject a real-time course-correction into one RUNNING intent's worker without interrupting it or losing progress: the worker receives your message before its next tool call and re-plans. " +
			"Use for in-intent corrections (\"stop doing X, focus on Y\"); if the whole direction is wrong, use kill_work and dispatch a new intent instead. Check get_worker_output first to see what it is doing.",
		Schema: schema,
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, in json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
			var a struct {
				IntentID json.RawMessage `json:"intent_id"`
				Message  string          `json:"message"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return tool.Errorf(fmt.Sprintf("invalid input: %v", err)), nil
			}
			id := intentIDArg(a.IntentID)
			if id <= 0 {
				return tool.Errorf("intent_id is required"), nil
			}
			if !isIntentNode(ctx, st, taskID, id) {
				return tool.Errorf("intent_id must be an intent of this task"), nil
			}
			if err := c.SteerWork(id, a.Message); err != nil {
				return tool.Errorf(err.Error()), nil
			}
			return tool.Text(fmt.Sprintf("steering queued for intent %d; the worker applies it before its next tool call", id)), nil
		},
	})
}

// killWorkTool terminates one running intent's work (Ported from ARTEX
// agent/tools.go killWorkTool).
func killWorkTool(c *Control, st store.GraphStore, taskID int64) tool.CoreTool {
	schema := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"intent_id": map[string]any{"type": "integer", "description": "The intent id to terminate (the work handle)."},
		},
		"required": []string{"intent_id"},
	}
	return tool.Build(tool.Spec{
		Name: "kill_work",
		Description: "Terminate one RUNNING intent's work. Used to stop a direction that went off-track or is pointless: the intent is marked stopped and is NOT re-claimed automatically. " +
			"Check get_worker_output first to see what it is doing; prefer steer_work for in-intent corrections.",
		Schema: schema,
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: func(ctx context.Context, in json.RawMessage, _ *tool.ToolContext) (tool.Result, error) {
			var a struct {
				IntentID json.RawMessage `json:"intent_id"`
			}
			if err := json.Unmarshal(in, &a); err != nil {
				return tool.Errorf(fmt.Sprintf("invalid input: %v", err)), nil
			}
			id := intentIDArg(a.IntentID)
			if id <= 0 {
				return tool.Errorf("intent_id is required"), nil
			}
			if !isIntentNode(ctx, st, taskID, id) {
				return tool.Errorf("intent_id must be an intent of this task"), nil
			}
			if err := c.KillWork(id); err != nil {
				return tool.Errorf(err.Error()), nil
			}
			return tool.Text(fmt.Sprintf("kill signal sent to intent %d's work", id)), nil
		},
	})
}

// NewSupervisionTools builds the planner's supervision toolset for a live
// Control handle. Empty when c is nil (callers — runPlannerRound and the
// later manager-chat stage — attach the result only when supervision is on).
// st/taskID back the intent-id validation; collision-checked against the
// session's assembled namespace by the caller (claimSupervisionTools).
func NewSupervisionTools(c *Control, st store.GraphStore, taskID int64) []tool.CoreTool {
	if c == nil {
		return nil
	}
	return []tool.CoreTool{steerWorkTool(c, st, taskID), killWorkTool(c, st, taskID)}
}

// claimSupervisionTools filters tools whose Name is already taken in the
// session's assembled namespace (graph tools, pack tools, norma built-ins,
// deferred access tools, Skill) and warns on the clash instead of silently
// shadowing — the same collision rule the assembly pass enforces, degraded
// to warn-and-skip because a supervision tool must never abort a run.
func claimSupervisionTools(assembled []tool.CoreTool, sup []tool.CoreTool, warn func(format string, args ...any)) []tool.CoreTool {
	if len(sup) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, t := range assembled {
		seen[t.Name()] = true
	}
	for _, t := range tool.DefaultTools() {
		seen[t.Name()] = true
	}
	seen[tool.SearchExtraToolsName] = true
	seen[tool.ExecuteExtraToolName] = true
	seen["Skill"] = true
	out := make([]tool.CoreTool, 0, len(sup))
	for _, t := range sup {
		if seen[t.Name()] {
			if warn != nil {
				warn("supervision tool %q collides with an already-assembled tool; the supervision binding is skipped", t.Name())
			}
			continue
		}
		seen[t.Name()] = true
		out = append(out, t)
	}
	return out
}
