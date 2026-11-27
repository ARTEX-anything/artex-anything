package graphtools

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
)

// warnCapture collects Deps.Warn diagnostics (mutexed: tool binding can run
// on concurrent worker goroutines).
type warnCapture struct {
	mu    sync.Mutex
	lines []string
}

func (w *warnCapture) warn(format string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = append(w.lines, fmt.Sprintf(format, args...))
}

func (w *warnCapture) count(substr string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, l := range w.lines {
		if strings.Contains(l, substr) {
			n++
		}
	}
	return n
}

// TestToolsForRoleWarnsPerUnknownName is the bug 3a regression: a role.Tools
// entry that resolves to no registered graph tool is warned PER NAME at
// binding time instead of being dropped silently. (Pre-fix the drop was
// invisible: the role bound fewer tools and nothing ever said so.)
func TestToolsForRoleWarnsPerUnknownName(t *testing.T) {
	p := testPack()
	// Phantom names on the planner: one reserved-but-unregistered
	// (get_worker_trace — no backing store in this engine; expand_digest was
	// promoted to a registered tool in wave-2, see digest.go) and one totally
	// unknown. The base test pack also binds kill_work once, so the appended
	// duplicate makes kill_work an occurrence-count case: each binding
	// occurrence warns.
	for i := range p.Roles {
		if p.Roles[i].Key == "planner" {
			p.Roles[i].Tools = append(p.Roles[i].Tools, "get_worker_trace", "kill_work")
		}
	}
	w := &warnCapture{}
	g := mustBuild(t, p, newTestStore(t), Deps{Warn: w.warn})

	tools := toolNames(g.PlannerTools())
	for _, phantom := range []string{"get_worker_trace", "kill_work"} {
		for _, name := range tools {
			if name == phantom {
				t.Errorf("phantom binding %q leaked into the bound toolset", phantom)
			}
		}
		want := 1
		if phantom == "kill_work" {
			want = 2 // bound twice in this pack; warn per occurrence
		}
		if got := w.count(phantom); got != want {
			t.Errorf("warnings naming %q = %d, want exactly %d (warn per unresolved binding)", phantom, got, want)
		}
	}
	if !strings.Contains(w.lines[0], `"planner"`) {
		t.Errorf("warning does not name the role: %q", w.lines[0])
	}
}

// TestToolsForRoleNoWarnOnRealTools pins the quiet path: a fully-resolvable
// role binding produces zero warnings.
func TestToolsForRoleNoWarnOnRealTools(t *testing.T) {
	p := testPack()
	for i := range p.Roles {
		switch p.Roles[i].Key {
		case "planner":
			p.Roles[i].Tools = []string{"graph_overview", "set_goals", "add_intent", "prove_goal", "list_facts", "node_detail"}
		case "worker":
			p.Roles[i].Tools = []string{"record_fact", "report_finding", "insert_entities", "node_detail", "get_worker_output"}
		case "main":
			p.Roles[i].Tools = []string{"graph_overview", "node_detail"}
		}
	}
	w := &warnCapture{}
	g := mustBuild(t, p, newTestStore(t), Deps{Warn: w.warn})
	g.PlannerTools()
	g.WorkerTools()
	g.MainTools()
	if len(w.lines) != 0 {
		t.Errorf("unexpected binding warnings for a resolvable pack: %v", w.lines)
	}
}

// TestListFactsAndWorkerOutputRegistered covers the ReservedEngineTools
// decision: list_facts and get_worker_output are the two cheap store-backed
// reads promoted from reserved-but-unregistered to registered tools.
func TestListFactsAndWorkerOutputRegistered(t *testing.T) {
	st := newTestStore(t)
	g := mustBuild(t, testPack(), st, Deps{})

	planner := toolNames(g.PlannerTools())
	found := map[string]bool{}
	for _, n := range planner {
		found[n] = true
	}
	if !found["list_facts"] {
		t.Error("list_facts not registered/bound")
	}

	ctx := context.Background()
	factID, err := st.AddNode(ctx, 1, "fact", map[string]any{
		"summary": "port 8080 open", "confidence": "observed", "evidence": "nmap output",
	}, 5, "confirmed", "worker-0")
	if err != nil {
		t.Fatal(err)
	}
	res := callTool(t, toolByName(t, g.PlannerTools(), "list_facts"), `{"limit":10}`)
	out := res.Flatten()
	if !strings.Contains(out, "port 8080 open") || !idsMentioned(out, factID) {
		t.Errorf("list_facts result missing the recorded fact:\n%s", out)
	}
}

// TestGetWorkerOutputReturnsIntentResult covers get_worker_output: it returns
// the result row a worker settled its intent with, and an honest not-found
// for an intent nothing settled.
func TestGetWorkerOutputReturnsIntentResult(t *testing.T) {
	p := testPack()
	for i := range p.Roles {
		if p.Roles[i].Key == "planner" {
			p.Roles[i].Tools = []string{"graph_overview", "get_worker_output", "node_detail"}
		}
	}
	g := mustBuild(t, p, newTestStore(t), Deps{})
	ctx := context.Background()
	intentID, err := g.st.AddNode(ctx, 1, "intent", map[string]any{"summary": "scan hosts"}, 5, "done", "planner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.st.AppendActivity(ctx, 1, intentID, "worker-0", "result", "", "scanned 4 hosts, 2 alive", "full detail"); err != nil {
		t.Fatal(err)
	}

	tool := toolByName(t, g.PlannerTools(), "get_worker_output")
	res := callTool(t, tool, fmt.Sprintf(`{"intent_id":%d}`, intentID))
	if !strings.Contains(res.Flatten(), "scanned 4 hosts, 2 alive") {
		t.Errorf("get_worker_output missing the settled result:\n%s", res.Flatten())
	}

	res = callTool(t, tool, `{"intent_id":999}`)
	if !strings.Contains(res.Flatten(), `"found":false`) {
		t.Errorf("unsettled intent should report found=false:\n%s", res.Flatten())
	}
}

func idsMentioned(s string, id int64) bool {
	return strings.Contains(s, fmt.Sprintf(`"id":%d`, id))
}
