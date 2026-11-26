package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// mcpMockServer is a minimal Streamable HTTP MCP server for the registry
// tests (same wire shape the mcphttp client speaks).
type mcpMockServer struct {
	mu    sync.Mutex
	calls []string
	fail  bool // when set, tools/list answers 500
}

func (m *mcpMockServer) handle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      int             `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	m.mu.Lock()
	m.calls = append(m.calls, req.Method)
	m.mu.Unlock()
	switch req.Method {
	case "initialize":
		w.Header().Set("Mcp-Session-Id", "sess-1")
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"serverInfo":{"name":"mock"}}}`, req.ID)
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "tools/list":
		m.mu.Lock()
		fail := m.fail
		m.mu.Unlock()
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintln(w, "boom")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"tools":[
			{"name":"search","description":"Search things","inputSchema":{"type":"object"}},
			{"name":"fetch","description":"Fetch things"}]}}`, req.ID)
	default:
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%d,"result":{"content":[{"type":"text","text":"ok"}]}}`, req.ID)
	}
}

func (m *mcpMockServer) setFail(f bool) {
	m.mu.Lock()
	m.fail = f
	m.mu.Unlock()
}

// writeMCPJSON drops an mcp.json into a pack dir (test helper; duplicates the
// pack-package helper because the server package cannot import it).
func writeMCPJSON(t *testing.T, dir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "mcp.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// addPack seeds a second pack bundle under the fixture's PacksDir.
func addPack(t *testing.T, f *serverFixture, dirName, name string) string {
	t.Helper()
	dir := filepath.Join(f.packsDir, dirName)
	if err := os.MkdirAll(filepath.Join(dir, "prompts"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := packFixtureYAML(name, "")
	if err := os.WriteFile(filepath.Join(dir, "pack.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"planner", "worker", "main"} {
		if err := os.WriteFile(filepath.Join(dir, "prompts", role+".md"), []byte("p"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// GET /api/mcp merges every pack's mcp.json; cache mirrors drive tool counts.
func TestMCPRegistryAcrossPacks(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	mock := &mcpMockServer{}
	srv := httptest.NewServer(http.HandlerFunc(mock.handle))
	defer srv.Close()

	writeMCPJSON(t, filepath.Join(f.packsDir, "dev"), fmt.Sprintf(
		`{"mcpServers":{"web":{"url":%q,"headers":{"Authorization":"Bearer t"}},"off":{"command":"noop","enabled":false}}}`, srv.URL+"/mcp"))
	extra := addPack(t, f, "extra", "extra-pack")
	writeMCPJSON(t, extra, `{"mcpServers":{"legacy":{"url":"https://old.example.com/sse","type":"sse"}}}`)

	res := f.do("GET", "/api/mcp", "")
	var out struct {
		Servers []mcpServerDTO `json:"servers"`
	}
	decodeInto(t, res, &out)
	if len(out.Servers) != 3 {
		t.Fatalf("servers = %+v, want 3 across two packs", out.Servers)
	}
	byName := map[string]mcpServerDTO{}
	for _, s := range out.Servers {
		byName[s.Name] = s
	}
	web := byName["web"]
	if web.Transport != "http" || web.Pack != "dev" || web.Dir != "dev" || !web.Enabled {
		t.Errorf("web = %+v", web)
	}
	if web.ToolCount != 0 || web.UpdatedAt != nil {
		t.Errorf("un-refreshed server must carry no cache: %+v", web)
	}
	if off := byName["off"]; off.Enabled {
		t.Errorf("disabled server listed as enabled: %+v", off)
	}
	if legacy := byName["legacy"]; legacy.Transport != "sse" || legacy.Pack != "extra-pack" {
		t.Errorf("legacy = %+v", legacy)
	}
}

// Refresh: connect + tools/list, mirror written, /api/mcp/tools serves it.
func TestMCPRefreshAndToolsCache(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	mock := &mcpMockServer{}
	srv := httptest.NewServer(http.HandlerFunc(mock.handle))
	defer srv.Close()
	writeMCPJSON(t, filepath.Join(f.packsDir, "dev"), fmt.Sprintf(`{"mcpServers":{"web":{"url":%q}}}`, srv.URL+"/mcp"))

	res := f.do("POST", "/api/mcp/dev/web/refresh", "")
	if res.Code != http.StatusOK {
		t.Fatalf("refresh: %d %s", res.Code, res.Body.String())
	}
	var out struct {
		Count int           `json:"count"`
		Tools []mcpToolInfo `json:"tools"`
	}
	decodeInto(t, res, &out)
	if out.Count != 2 || len(out.Tools) != 2 {
		t.Fatalf("tools = %+v", out.Tools)
	}
	if out.Tools[0].Name != "mcp__web__search" || out.Tools[0].Description != "Search things" {
		t.Errorf("tool row = %+v (http/sse tools carry the full mcp__<server>__<tool> name)", out.Tools[0])
	}

	// The mirror exists at <packdir>/.cache/mcp/<server>.json.
	raw, err := os.ReadFile(filepath.Join(f.packsDir, "dev", ".cache", "mcp", "web.json"))
	if err != nil {
		t.Fatalf("cache mirror: %v", err)
	}
	var cache mcpCacheFile
	if err := json.Unmarshal(raw, &cache); err != nil {
		t.Fatal(err)
	}
	if cache.Server != "web" || cache.Pack != "dev" || cache.Transport != "http" || len(cache.Tools) != 2 {
		t.Errorf("cache = %+v", cache)
	}

	// Registry now reports the tool count.
	res = f.do("GET", "/api/mcp", "")
	var reg struct {
		Servers []mcpServerDTO `json:"servers"`
	}
	decodeInto(t, res, &reg)
	for _, s := range reg.Servers {
		if s.Name == "web" && (s.ToolCount != 2 || s.UpdatedAt == nil) {
			t.Errorf("registry entry after refresh = %+v", s)
		}
	}

	// /api/mcp/tools serves the cached list (mock could be down).
	mock.setFail(true)
	res = f.do("GET", "/api/mcp/tools?pack=dev&server=web", "")
	decodeInto(t, res, &out)
	if out.Count != 2 {
		t.Errorf("cached tools = %+v", out.Tools)
	}

	// Unknown server → 404; bad params → 400.
	if res := f.do("GET", "/api/mcp/tools?pack=dev&server=nope", ""); res.Code != http.StatusNotFound {
		t.Errorf("unknown server = %d, want 404", res.Code)
	}
	if res := f.do("GET", "/api/mcp/tools?pack=dev", ""); res.Code != http.StatusBadRequest {
		t.Errorf("missing server param = %d, want 400", res.Code)
	}
}

// Refresh failures are structured: disabled → 409, connect failure → 502,
// stdio spawn failure names the command fault.
func TestMCPRefreshFailures(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	mock := &mcpMockServer{}
	srv := httptest.NewServer(http.HandlerFunc(mock.handle))
	defer srv.Close()
	writeMCPJSON(t, filepath.Join(f.packsDir, "dev"), `{"mcpServers":{
		"off":{"command":"noop","enabled":false},
		"dead":{"url":"http://127.0.0.1:1/mcp"},
		"local":{"command":"artex-missing-mcp-binary-xyz"}
	}}`)

	if res := f.do("POST", "/api/mcp/dev/off/refresh", ""); res.Code != http.StatusConflict {
		t.Errorf("disabled refresh = %d, want 409", res.Code)
	}
	res := f.do("POST", "/api/mcp/dev/dead/refresh", "")
	if res.Code != http.StatusBadGateway {
		t.Fatalf("dead refresh = %d, want 502", res.Code)
	}
	if !strings.Contains(res.Body.String(), "error") {
		t.Errorf("dead refresh body = %s", res.Body.String())
	}
	if res := f.do("POST", "/api/mcp/dev/local/refresh", ""); res.Code != http.StatusBadGateway {
		t.Errorf("stdio refresh = %d, want 502 (body %s)", res.Code, res.Body.String())
	}
	if res := f.do("POST", "/api/mcp/dev/nope/refresh", ""); res.Code != http.StatusNotFound {
		t.Errorf("unknown server refresh = %d, want 404", res.Code)
	}
}

// Health: live probe against a healthy server records ok; against a dead
// endpoint it returns ok:false promptly (structured failure, no 5xx).
func TestMCPHealth(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	mock := &mcpMockServer{}
	srv := httptest.NewServer(http.HandlerFunc(mock.handle))
	defer srv.Close()
	writeMCPJSON(t, filepath.Join(f.packsDir, "dev"), fmt.Sprintf(`{"mcpServers":{
		"web":{"url":%q},"dead":{"url":"http://127.0.0.1:1/mcp"}
	}}`, srv.URL+"/mcp"))

	start := time.Now()
	res := f.do("GET", "/api/mcp/dev/web/health", "")
	if res.Code != http.StatusOK {
		t.Fatalf("health: %d %s", res.Code, res.Body.String())
	}
	var out struct {
		OK        bool   `json:"ok"`
		Error     string `json:"error"`
		LatencyMS int64  `json:"latency_ms"`
	}
	decodeInto(t, res, &out)
	if !out.OK || out.Error != "" {
		t.Errorf("healthy probe = %+v", out)
	}

	// The outcome is mirrored.
	raw, err := os.ReadFile(filepath.Join(f.packsDir, "dev", ".cache", "mcp", "web.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cache mcpCacheFile
	if err := json.Unmarshal(raw, &cache); err != nil {
		t.Fatal(err)
	}
	if cache.LastHealth == nil || !cache.LastHealth.OK {
		t.Errorf("mirrored health = %+v", cache.LastHealth)
	}

	// Dead endpoint: ok:false, fast, still 200.
	res = f.do("GET", "/api/mcp/dev/dead/health", "")
	if res.Code != http.StatusOK {
		t.Fatalf("dead health = %d %s, want 200 ok:false", res.Code, res.Body.String())
	}
	decodeInto(t, res, &out)
	if out.OK || out.Error == "" {
		t.Errorf("dead probe = %+v", out)
	}
	if elapsed := time.Since(start); elapsed > 45*time.Second {
		t.Errorf("dead probe took %s", elapsed)
	}

	// Registry surfaces last_health.
	res = f.do("GET", "/api/mcp", "")
	var reg struct {
		Servers []mcpServerDTO `json:"servers"`
	}
	decodeInto(t, res, &reg)
	for _, s := range reg.Servers {
		if s.Name == "web" && (s.LastHealth == nil || !s.LastHealth.OK) {
			t.Errorf("registry health = %+v", s.LastHealth)
		}
	}
}

// The MCP routes sit behind requireAuth.
func TestMCPRoutesRequireAuth(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	for _, spec := range []struct{ method, path string }{
		{"GET", "/api/mcp"},
		{"GET", "/api/mcp/tools?pack=dev&server=x"},
		{"POST", "/api/mcp/dev/x/refresh"},
		{"GET", "/api/mcp/dev/x/health"},
		{"GET", "/api/logs/stream"},
	} {
		res := f.doRaw(spec.method, spec.path, "", nil)
		if res.Code != http.StatusUnauthorized {
			t.Errorf("%s %s unauthenticated = %d, want 401", spec.method, spec.path, res.Code)
		}
	}
}
