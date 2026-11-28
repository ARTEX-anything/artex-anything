package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// registeredRoutes is the mux pattern list routes() registers. The CP3
// contract document (docs/design/03-server-api.md) must mention every one of
// them — this is the "simple route-list test" the plan pins CP3 with, so the
// document cannot silently drift from the handlers.
var registeredRoutes = []string{
	"POST /api/auth/init",
	"POST /api/auth/login",
	"POST /api/auth/password",
	"GET /api/auth/state",
	"GET /api/auth/me",
	"GET /api/health",
	"GET /api/version",
	"POST /api/tasks",
	"GET /api/tasks",
	"GET /api/tasks/{id}",
	"DELETE /api/tasks/{id}",
	"POST /api/tasks/{id}/cancel",
	"GET /api/tasks/{id}/graph",
	"GET /api/tasks/{id}/nodes/{nodeID}",
	"GET /api/tasks/{id}/entities",
	"GET /api/tasks/{id}/overview",
	"GET /api/tasks/{id}/activity",
	"GET /api/tasks/{id}/activity/stream",
	"GET /api/tasks/{id}/chat/stream",
	"GET /api/tasks/{id}/intents",
	"POST /api/tasks/{id}/intents/{intentID}/pause",
	"POST /api/tasks/{id}/intents/{intentID}/resume",
	"POST /api/tasks/{id}/intents/{intentID}/messages",
	"GET /api/tasks/{id}/usage",
	"GET /api/usage",
	"GET /api/approvals/pending",
	"POST /api/approvals/{id}/decide",
	"GET /api/packs",
	"POST /api/jobs",
	"GET /api/jobs",
	"GET /api/jobs/{id}",
	"POST /api/jobs/{id}/answers",
	"GET /api/llm",
	"PUT /api/llm",
	"GET /api/settings",
	"PUT /api/settings",
	"GET /api/mcp",
	"GET /api/mcp/tools",
	"GET /api/mcp/user",
	"PUT /api/mcp/user/{server}",
	"DELETE /api/mcp/user/{server}",
	"POST /api/mcp/user/{server}/refresh",
	"GET /api/mcp/user/{server}/health",
	"POST /api/mcp/{pack}/{server}/refresh",
	"GET /api/mcp/{pack}/{server}/health",
	"GET /api/logs/stream",
	"POST /api/chat",
	"GET /api/conversations",
	"POST /api/conversations",
	"GET /api/conversations/{id}",
	"PATCH /api/conversations/{id}",
	"DELETE /api/conversations/{id}",
	"POST /api/conversations/{id}/messages",
	"POST /api/conversations/{id}/stop",
	"GET /api/conversations/{id}/stream",
	"GET /api/conversations/{id}/activity",
	"POST /api/side-questions",
	"GET /api/side-questions/{id}/stream",
	"POST /api/side-questions/{id}/cancel",
	"/api/",
}

// contractDocPath is the CP3 document relative to the package dir (tests run
// with the package dir as cwd).
const contractDocPath = "../../docs/design/03-server-api.md"

func TestCP3ContractListsEveryRoute(t *testing.T) {
	raw, err := os.ReadFile(contractDocPath)
	if err != nil {
		t.Fatalf("reading CP3 doc: %v", err)
	}
	// The doc's method/path tables read "| POST | `/api/auth/login` |";
	// collapsing cell separators and stripping code backticks turns them
	// into "POST /api/auth/login".
	doc := strings.ReplaceAll(string(raw), " | ", " ")
	doc = strings.ReplaceAll(doc, "`", "")
	for _, route := range registeredRoutes {
		// The doc uses :param notation in prose; {param} patterns appear in
		// the method/path tables. Normalize both sides.
		docRoute := docParamNotation(route)
		if !strings.Contains(doc, route) && !strings.Contains(doc, docRoute) {
			t.Errorf("CP3 doc does not mention route %q", route)
		}
	}
}

// docParamNotation converts mux {param} patterns to the doc's :param prose.
func docParamNotation(route string) string {
	out := route
	for _, p := range []string{"{id}", "{nodeID}", "{intentID}", "{pack}", "{server}"} {
		out = strings.ReplaceAll(out, p, ":"+strings.Trim(p, "{}"))
	}
	return out
}

// Every registered route (except the catch-all) actually serves: it returns
// something other than the catch-all's unknown-route JSON shape (which names
// the path) — a cheap end-to-end guard that routes() stays wired.
func TestRegisteredRoutesAreWired(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	gets := []string{
		"/api/health", "/api/version", "/api/auth/state", "/api/auth/me",
		"/api/tasks", "/api/usage", "/api/approvals/pending", "/api/packs",
		"/api/conversations",
	}
	for _, p := range gets {
		res := f.do("GET", p, "")
		if res.Code == http.StatusNotImplemented {
			t.Errorf("%s: unexpected 501", p)
		}
		if strings.Contains(res.Body.String(), "unknown API route: "+p) {
			t.Errorf("%s hit the /api/ catch-all (not wired)", p)
		}
	}
	// A POST with an empty body exercises the route's decode path.
	posts := []string{"/api/tasks", "/api/jobs", "/api/chat", "/api/auth/login",
		"/api/conversations", "/api/side-questions"}
	for _, p := range posts {
		req := httptest.NewRequest("POST", p, strings.NewReader("{"))
		req.Header.Set("Authorization", "Bearer "+f.token)
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		if strings.Contains(rec.Body.String(), "unknown API route: "+p) {
			t.Errorf("%s hit the /api/ catch-all (not wired)", p)
		}
	}
}
