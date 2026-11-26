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
)

// The dotted-name motivating example, verbatim shape: the SSE server with a
// ${ANTHROPIC_AUTH_TOKEN} template in the URL. PUT stores the template, the
// refresh connects through the EXPANDED url (the mock sees the env value),
// and the file on disk still contains ${VAR} — never the secret.
func TestMCPUserZaiExampleTemplateOnDisk(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	const token = "live-secret-value"
	t.Setenv("ANTHROPIC_AUTH_TOKEN_TEST", token)

	mock := &mcpSSEMock{}
	srv := httptest.NewServer(mock)
	defer srv.Close()

	body := fmt.Sprintf(`{"url":%q,"transport":"sse"}`, srv.URL+"/sse?Authorization=${ANTHROPIC_AUTH_TOKEN_TEST}")
	res := f.do("PUT", "/api/mcp/user/acme.web-search-sse", body)
	if res.Code != http.StatusOK {
		t.Fatalf("put: %d %s", res.Code, res.Body.String())
	}

	// GET returns the STORED template, not the expansion.
	res = f.do("GET", "/api/mcp/user", "")
	var list struct {
		Servers []userMCPServerDTO `json:"servers"`
	}
	decodeInto(t, res, &list)
	if len(list.Servers) != 1 || list.Servers[0].Name != "acme.web-search-sse" {
		t.Fatalf("list = %+v", list.Servers)
	}
	if !strings.Contains(list.Servers[0].URL, "${ANTHROPIC_AUTH_TOKEN_TEST}") {
		t.Errorf("GET url = %q, want the template verbatim", list.Servers[0].URL)
	}
	if strings.Contains(list.Servers[0].URL, token) {
		t.Errorf("GET leaked the expanded secret: %q", list.Servers[0].URL)
	}

	// Refresh connects through the expanded URL: the mock saw the token.
	res = f.do("POST", "/api/mcp/user/acme.web-search-sse/refresh", "")
	if res.Code != http.StatusOK {
		t.Fatalf("refresh: %d %s", res.Code, res.Body.String())
	}
	q := mock.seen()
	if len(q) != 1 || q[0] != token {
		t.Errorf("Authorization query at connect = %v, want exactly [%s]", q, token)
	}

	// The registry file STILL contains the template — secrets never persist.
	raw, err := os.ReadFile(filepath.Join(f.dataDir, "mcp_servers.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "${ANTHROPIC_AUTH_TOKEN_TEST}") {
		t.Errorf("file lost the template: %s", raw)
	}
	if strings.Contains(string(raw), token) {
		t.Errorf("file contains the expanded secret: %s", raw)
	}
}

// CRUD lifecycle: upsert, list, replace, delete, 404s, validation errors.
func TestMCPUserCRUD(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})

	// Valid upsert (transport inferred from url).
	res := f.do("PUT", "/api/mcp/user/web", `{"url":"https://mcp.example.com/mcp","headers":{"Authorization":"Bearer ${MY_TOKEN}"},"roles":["worker"]}`)
	if res.Code != http.StatusOK {
		t.Fatalf("put web: %d %s", res.Code, res.Body.String())
	}
	var dto userMCPServerDTO
	decodeInto(t, res, &dto)
	if dto.Transport != "http" || !dto.Enabled || dto.Env["Authorization"] != "Bearer ${MY_TOKEN}" {
		t.Errorf("put response = %+v", dto)
	}
	if len(dto.Roles) != 1 || dto.Roles[0] != "worker" {
		t.Errorf("roles = %v", dto.Roles)
	}

	// Replace (upsert semantics): the stored doc keeps exactly one entry.
	res = f.do("PUT", "/api/mcp/user/web", `{"url":"https://other.example.com/mcp"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("re-put: %d", res.Code)
	}
	res = f.do("GET", "/api/mcp/user", "")
	var list struct {
		Servers []userMCPServerDTO `json:"servers"`
	}
	decodeInto(t, res, &list)
	if len(list.Servers) != 1 || list.Servers[0].URL != "https://other.example.com/mcp" {
		t.Fatalf("after replace = %+v", list.Servers)
	}

	// Disabled persists through the API.
	f.do("PUT", "/api/mcp/user/off", `{"command":"noop","enabled":false}`)
	res = f.do("GET", "/api/mcp/user", "")
	decodeInto(t, res, &list)
	for _, s := range list.Servers {
		if s.Name == "off" && s.Enabled {
			t.Errorf("disabled server listed as enabled: %+v", s)
		}
	}

	// Validation errors: 400, registry untouched.
	for name, body := range map[string]string{
		"both":      `{"command":"x","url":"https://x.example.com"}`,
		"neither":   `{}`,
		"badtrans":  `{"command":"x","transport":"pigeon"}`,
		"relurl":    `{"url":"/relative"}`,
		"badscheme": `{"url":"ftp://x.example.com"}`,
	} {
		if res := f.do("PUT", "/api/mcp/user/"+name, body); res.Code != http.StatusBadRequest {
			t.Errorf("PUT %s = %d, want 400 (%s)", name, res.Code, res.Body.String())
		}
	}
	// Bad name in the path (regex) → 400.
	if res := f.do("PUT", "/api/mcp/user/1bad", `{"command":"x"}`); res.Code != http.StatusBadRequest {
		t.Errorf("bad name = %d, want 400", res.Code)
	}
	res = f.do("GET", "/api/mcp/user", "")
	decodeInto(t, res, &list)
	if len(list.Servers) != 2 {
		t.Errorf("failed PUTs mutated the registry: %+v", list.Servers)
	}

	// Delete: 200 then 404.
	if res := f.do("DELETE", "/api/mcp/user/off", ""); res.Code != http.StatusOK {
		t.Errorf("delete = %d %s", res.Code, res.Body.String())
	}
	if res := f.do("DELETE", "/api/mcp/user/off", ""); res.Code != http.StatusNotFound {
		t.Errorf("second delete = %d, want 404", res.Code)
	}
	if res := f.do("GET", "/api/mcp/user/x/health", ""); res.Code != http.StatusNotFound {
		t.Errorf("health of unknown user server = %d, want 404", res.Code)
	}
	if res := f.do("POST", "/api/mcp/user/nope/refresh", ""); res.Code != http.StatusNotFound {
		t.Errorf("refresh of unknown user server = %d, want 404", res.Code)
	}
}

// Refresh/health against a real Streamable HTTP mock; unset ${VAR} makes
// the probe fail with a NAMED variable error (409 — a configuration fault,
// distinct from a connect failure which stays ok:false data).
func TestMCPUserRefreshAndHealth(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	mock := &mcpMockServer{}
	srv := httptest.NewServer(http.HandlerFunc(mock.handle))
	defer srv.Close()

	f.do("PUT", "/api/mcp/user/web", fmt.Sprintf(`{"url":%q}`, srv.URL+"/mcp"))

	res := f.do("POST", "/api/mcp/user/web/refresh", "")
	if res.Code != http.StatusOK {
		t.Fatalf("refresh: %d %s", res.Code, res.Body.String())
	}
	var out struct {
		Count int `json:"count"`
	}
	decodeInto(t, res, &out)
	if out.Count != 2 {
		t.Errorf("refresh count = %d, want 2", out.Count)
	}
	// Mirror lives under the data directory (user servers belong to no pack).
	raw, err := os.ReadFile(filepath.Join(f.dataDir, ".cache", "mcp", "web.json"))
	if err != nil {
		t.Fatalf("user mirror: %v", err)
	}
	var cache mcpCacheFile
	if err := json.Unmarshal(raw, &cache); err != nil {
		t.Fatal(err)
	}
	if cache.Pack != "user" || cache.Server != "web" || len(cache.Tools) != 2 {
		t.Errorf("mirror = %+v", cache)
	}

	res = f.do("GET", "/api/mcp/user/web/health", "")
	var health struct {
		OK bool `json:"ok"`
	}
	decodeInto(t, res, &health)
	if !health.OK {
		t.Errorf("health = %s", res.Body.String())
	}

	// Disabled user server → 409 on refresh.
	f.do("PUT", "/api/mcp/user/off", `{"command":"noop","enabled":false}`)
	if res := f.do("POST", "/api/mcp/user/off/refresh", ""); res.Code != http.StatusConflict {
		t.Errorf("disabled refresh = %d, want 409", res.Code)
	}

	// Unset ${VAR} → 409 naming the variable (config fault, not connect data).
	f.do("PUT", "/api/mcp/user/tmpl", `{"url":"https://x.example.com/mcp?Authorization=${ART_SERVER_UNSET_VAR}"}`)
	res = f.do("GET", "/api/mcp/user/tmpl/health", "")
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "ART_SERVER_UNSET_VAR not set") {
		t.Errorf("unset-var health = %d %s", res.Code, res.Body.String())
	}
	res = f.do("POST", "/api/mcp/user/tmpl/refresh", "")
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "ART_SERVER_UNSET_VAR not set") {
		t.Errorf("unset-var refresh = %d %s", res.Code, res.Body.String())
	}
}

// GET /api/mcp merges the user registry with the pack rows, tagged with
// source, keeping back-compat fields.
func TestMCPRegistryMergesUserServers(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	writeMCPJSON(t, filepath.Join(f.packsDir, "dev"), `{"mcpServers":{"packsrv":{"command":"noop"}}}`)

	f.do("PUT", "/api/mcp/user/usersrv", `{"url":"https://u.example.com/mcp","roles":["main"]}`)
	// A name conflict: both rows appear; the pack row is what pools connect.
	f.do("PUT", "/api/mcp/user/packsrv", `{"url":"https://shadow.example.com/mcp"}`)

	res := f.do("GET", "/api/mcp", "")
	var reg struct {
		Servers []mcpServerDTO `json:"servers"`
	}
	decodeInto(t, res, &reg)
	var usersrv, shadow, packrow *mcpServerDTO
	for i := range reg.Servers {
		switch reg.Servers[i].Name {
		case "usersrv":
			usersrv = &reg.Servers[i]
		case "packsrv":
			if reg.Servers[i].Source == "user" {
				shadow = &reg.Servers[i]
			} else {
				packrow = &reg.Servers[i]
			}
		}
	}
	if usersrv == nil || usersrv.Source != "user" || usersrv.Pack != "user" || usersrv.Dir != "" {
		t.Fatalf("user row = %+v", usersrv)
	}
	if len(usersrv.Roles) != 1 || usersrv.Roles[0] != "main" {
		t.Errorf("user roles = %v", usersrv.Roles)
	}
	if usersrv.URL != "https://u.example.com/mcp" {
		t.Errorf("user url stored template = %q", usersrv.URL)
	}
	if packrow == nil || packrow.Source != "pack" || packrow.Dir != "dev" {
		t.Errorf("pack row = %+v", packrow)
	}
	if shadow == nil || shadow.Source != "user" {
		t.Errorf("shadowed user row = %+v", shadow)
	}
}

// The new routes sit behind requireAuth.
func TestMCPUserRoutesRequireAuth(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	for _, spec := range []struct{ method, path string }{
		{"GET", "/api/mcp/user"},
		{"PUT", "/api/mcp/user/x"},
		{"DELETE", "/api/mcp/user/x"},
		{"POST", "/api/mcp/user/x/refresh"},
		{"GET", "/api/mcp/user/x/health"},
	} {
		res := f.doRaw(spec.method, spec.path, "", nil)
		if res.Code != http.StatusUnauthorized {
			t.Errorf("%s %s unauthenticated = %d, want 401", spec.method, spec.path, res.Code)
		}
	}
}

// mcpSSEMock is the legacy-SSE wire mock (records Authorization query
// values; JSON-RPC responses travel back over the SSE stream, the way the
// 2024-11-05 transport works).
type mcpSSEMock struct {
	mu     sync.Mutex
	query  []string
	frames chan string
}

func (m *mcpSSEMock) seen() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.query...)
}

func (m *mcpSSEMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/sse" {
		m.mu.Lock()
		m.query = append(m.query, r.URL.Query().Get("Authorization"))
		frames := make(chan string, 16)
		m.frames = frames
		m.mu.Unlock()
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flush", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: /message\n\n")
		fl.Flush()
		for {
			select {
			case frame := <-frames:
				fmt.Fprintf(w, "data: %s\n\n", frame)
				fl.Flush()
			case <-r.Context().Done():
				return
			}
		}
	}
	if r.URL.Path != "/message" {
		http.NotFound(w, r)
		return
	}
	var req struct {
		ID     int    `json:"id"`
		Method string `json:"method"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	w.WriteHeader(http.StatusAccepted)
	m.mu.Lock()
	frames := m.frames
	m.mu.Unlock()
	switch req.Method {
	case "initialize":
		if frames != nil {
			frames <- fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"serverInfo":{"name":"acme"}}}`, req.ID)
		}
	case "tools/list":
		if frames != nil {
			// Single line: SSE data frames are line-delimited.
			frames <- fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"tools":[{"name":"web_search","description":"Search the web","inputSchema":{"type":"object"}}]}}`, req.ID)
		}
	}
}
