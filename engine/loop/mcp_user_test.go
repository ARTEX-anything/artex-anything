package loop

// mcp_user_test.go — the user-level MCP registry inside the pool: merge
// semantics (pack wins), ${VAR} interpolation at connect (the dotted-name SSE
// motivating example, end to end over a real httptest server), the
// unset-variable named error with warn-once semantics, and role scoping.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/artex-anything/artex-anything/pack"
)

// --- merge semantics -------------------------------------------------------------

// User servers merge UNDER pack.MCPServers: a name conflict keeps the pack
// spec, warns exactly once at pool construction, and the user row is not
// connected.
func TestMCPPoolPackWinsConflict(t *testing.T) {
	p := mcpTestPack(map[string]pack.MCPServerSpec{
		"shared": echoServer("shared", true),
	}, nil)
	user := map[string]pack.MCPServerSpec{
		"shared":    {Name: "shared", Transport: pack.MCPTransportStdio, Command: "user-cmd", Enabled: true},
		"only-user": {Name: "only-user", Transport: pack.MCPTransportStdio, Command: "user-only", Enabled: true},
	}
	var warns []string
	pool := NewMCPPoolFor(p, user, func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) }, nil)

	if len(warns) != 1 || !strings.Contains(warns[0], `"shared"`) || !strings.Contains(warns[0], "pack wins") {
		t.Fatalf("warns = %v, want exactly one pack-wins warning for shared", warns)
	}
	// only-user survives the merge; shared is the PACK row.
	if _, ok := pool.user["only-user"]; !ok {
		t.Errorf("user-only server dropped from merge: %v", pool.user)
	}
	if _, kept := pool.user["shared"]; kept {
		t.Errorf("conflicting user row kept in merge: %v", pool.user)
	}
	// Connecting "shared" resolves the pack spec (pack command wins).
	seen := map[string]pack.MCPServerSpec{}
	pool.connect = func(_ context.Context, spec pack.MCPServerSpec) (MCPDialer, error) {
		seen[spec.Name] = spec
		return &fakeEchoClient{tools: echoInProcessTools(spec.Name)}, nil
	}
	if _, err := pool.Resolve(context.Background(), "shared", "ping"); err != nil {
		t.Fatalf("resolve shared: %v", err)
	}
	if got := seen["shared"].Command; got != "echo-fixture" {
		t.Errorf("connected spec command = %q, want the pack's echo-fixture (pack wins)", got)
	}
}

// A user-only server connects through the same lazy failure-cached path.
func TestMCPPoolUserServerConnect(t *testing.T) {
	p := mcpTestPack(nil, nil)
	user := map[string]pack.MCPServerSpec{
		"global": {Name: "global", Transport: pack.MCPTransportStdio, Command: "user-cmd", Enabled: true},
	}
	pool := NewMCPPoolFor(p, user, nil, nil)
	pool.connect = func(_ context.Context, spec pack.MCPServerSpec) (MCPDialer, error) {
		return &fakeEchoClient{tools: echoInProcessTools(spec.Name)}, nil
	}
	tool, err := pool.Resolve(context.Background(), "global", "ping")
	if err != nil {
		t.Fatalf("resolve user server: %v", err)
	}
	if tool.Name() != "mcp__global__ping" {
		t.Errorf("tool name = %q", tool.Name())
	}
	// Disabled user servers never connect.
	user["off"] = pack.MCPServerSpec{Name: "off", Transport: pack.MCPTransportStdio, Command: "x", Enabled: false}
	pool = NewMCPPoolFor(p, user, nil, nil)
	_, err = pool.Resolve(context.Background(), "off", "ping")
	if err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Errorf("disabled user server err = %v", err)
	}
	// Unknown names name both sources.
	_, err = pool.Resolve(context.Background(), "nope", "ping")
	if err == nil || !strings.Contains(err.Error(), "mcp.json or the user MCP registry") {
		t.Errorf("unknown server err = %v", err)
	}
}

// --- ${VAR} interpolation: the dotted-name motivating example, end to end ---------------

// sseMock is a minimal legacy-SSE MCP server (2024-11-05 wire shape): one
// long-lived GET /sse whose first data line announces a POST endpoint; the
// POST acknowledges with 202 and the JSON-RPC response travels back on the
// SSE stream. It records every Authorization value it saw — query (from the
// expanded URL) and header — so the interpolation test can assert the exact
// expansion end to end at the pool level.
type sseMock struct {
	mu     sync.Mutex
	query  []string // Authorization query values on GET /sse
	head   []string // Authorization header values on GET /sse
	frames chan string
}

func (m *sseMock) record(r *http.Request) {
	m.mu.Lock()
	m.query = append(m.query, r.URL.Query().Get("Authorization"))
	m.head = append(m.head, r.Header.Get("Authorization"))
	m.mu.Unlock()
}

func (m *sseMock) seen() (q, h []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.query...), append([]string(nil), m.head...)
}

// send pushes one JSON-RPC response frame onto the SSE stream.
func (m *sseMock) send(frame string) {
	m.mu.Lock()
	frames := m.frames
	m.mu.Unlock()
	if frames != nil {
		frames <- frame
	}
}

func (m *sseMock) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.URL.Path == "/sse":
		m.record(r)
		fl, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flush", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		frames := make(chan string, 16)
		m.mu.Lock()
		m.frames = frames
		m.mu.Unlock()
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
	case r.URL.Path == "/message":
		var req struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.WriteHeader(http.StatusAccepted)
		switch req.Method {
		case "initialize":
			m.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"serverInfo":{"name":"acme"}}}`, req.ID))
		case "tools/list":
			// Single line: SSE data frames are line-delimited.
			m.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"tools":[{"name":"web_search","description":"Search the web","inputSchema":{"type":"object"}}]}}`, req.ID))
		}
	default:
		http.NotFound(w, r)
	}
}

// The exact motivating example: {"mcpServers": {"acme.web-search-sse":
// {"url": "...?Authorization=${ANTHROPIC_AUTH_TOKEN}"}}} as a USER server —
// the ${VAR} expands from the process env at connect time, the SSE
// handshake reaches the httptest handler with the expanded value, and the
// in-memory pool spec still carries the template.
func TestMCPPoolUserZaiSSEInterpolation(t *testing.T) {
	const token = "tok-abc123"
	t.Setenv("SEARCH_API_KEY_TEST", token)
	mock := &sseMock{}
	srv := httptest.NewServer(mock)
	defer srv.Close()

	p := mcpTestPack(nil, nil)
	user := map[string]pack.MCPServerSpec{
		// The documented example, verbatim except the endpoint (test server)
		// and the variable name (test-scoped env).
		"acme.web-search-sse": {
			Name:      "acme.web-search-sse",
			Transport: pack.MCPTransportSSE,
			URL:       srv.URL + "/sse?Authorization=${SEARCH_API_KEY_TEST}",
			Enabled:   true,
		},
	}
	pool := NewMCPPoolFor(p, user, func(f string, a ...any) {
		t.Logf("warn: "+f, a...)
	}, func(f string, a ...any) { t.Logf("log: "+f, a...) })
	defer pool.Close() // cancels the SSE stream (httptest.Server.Close blocks otherwise)

	tl, err := pool.Resolve(context.Background(), "acme.web-search-sse", "web_search")
	if err != nil {
		t.Fatalf("resolve acme server: %v", err)
	}
	// Resolve returns the transport adapter's tool (the full dotted name);
	// session assembly sanitizes the server part (scoping test below).
	if tl.Name() != "mcp__acme.web-search-sse__web_search" {
		t.Errorf("tool name = %q", tl.Name())
	}
	q, h := mock.seen()
	if len(q) != 1 || q[0] != token {
		t.Errorf("Authorization query seen = %v, want exactly [%s]", q, token)
	}
	_ = h // header empty in this example: the token rides the URL query

	// The pool never rewrote the registered template.
	if got := pool.user["acme.web-search-sse"].URL; !strings.Contains(got, "${SEARCH_API_KEY_TEST}") {
		t.Errorf("pool spec URL = %q, want the ${VAR} template preserved", got)
	}
}

// Env/header templates expand too: the header value reaches the wire.
func TestMCPPoolUserHeaderInterpolation(t *testing.T) {
	const token = "hdr-tok-9"
	t.Setenv("ART_HDR_TOKEN", token)
	mock := &sseMock{}
	srv := httptest.NewServer(mock)
	defer srv.Close()

	p := mcpTestPack(nil, nil)
	user := map[string]pack.MCPServerSpec{
		"hdr": {
			Name:      "hdr",
			Transport: pack.MCPTransportSSE,
			URL:       srv.URL + "/sse",
			Env:       map[string]string{"Authorization": "Bearer ${ART_HDR_TOKEN}"},
			Enabled:   true,
		},
	}
	pool := NewMCPPoolFor(p, user, nil, nil)
	defer pool.Close() // cancels the SSE stream (httptest.Server.Close blocks otherwise)
	if _, err := pool.Resolve(context.Background(), "hdr", "web_search"); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	_, h := mock.seen()
	if len(h) != 1 || h[0] != "Bearer "+token {
		t.Errorf("Authorization header seen = %v, want [Bearer %s]", h, token)
	}
}

// An unset variable fails the connect with a CLEAR error naming the
// variable, the server, and the field — and the failure is cached with the
// pool's warn-once semantics (one warning no matter how many resolves).
func TestMCPPoolUserUnsetVarNamedError(t *testing.T) {
	t.Setenv("ART_SET_VAR", "x") // sibling var present; the referenced one is not
	p := mcpTestPack(nil, nil)
	user := map[string]pack.MCPServerSpec{
		"needs-var": {
			Name:      "needs-var",
			Transport: pack.MCPTransportSSE,
			URL:       "https://api.example.com/sse?Authorization=${ART_DEFINITELY_UNSET_VAR}",
			Enabled:   true,
		},
	}
	var warns []string
	pool := NewMCPPoolFor(p, user, func(f string, a ...any) { warns = append(warns, fmt.Sprintf(f, a...)) }, nil)

	for i := 0; i < 3; i++ {
		_, err := pool.Resolve(context.Background(), "needs-var", "web_search")
		if err == nil {
			t.Fatal("resolve succeeded, want unset-variable error")
		}
		want := `environment variable ART_DEFINITELY_UNSET_VAR not set (referenced in mcp server "needs-var" url)`
		if err.Error() != "loop: "+want {
			t.Errorf("err = %q, want %q", err, want)
		}
	}
	if len(warns) != 1 {
		t.Errorf("warns = %d, want exactly 1 (warn-once failure cache)", len(warns))
	}
}

// --- role scoping ----------------------------------------------------------------

// User servers scope by Roles: empty = every role; a role list gates the
// attachment. Tools land in the session toolset eagerly under sanitized
// full names, and a name colliding with an already-assembled tool skips
// just that tool.
func TestMCPPoolUserRolesScoping(t *testing.T) {
	p := mcpTestPack(nil, nil)
	user := map[string]pack.MCPServerSpec{
		"all-roles": {Name: "all-roles", Transport: pack.MCPTransportStdio, Command: "x", Enabled: true},
		"workers":   {Name: "workers", Transport: pack.MCPTransportStdio, Command: "y", Roles: []string{"worker"}, Enabled: true},
		"planners":  {Name: "planners", Transport: pack.MCPTransportStdio, Command: "z", Roles: []string{"planner"}, Enabled: true},
		"disabled":  {Name: "disabled", Transport: pack.MCPTransportStdio, Command: "w", Enabled: false},
		// Dotted name: session tool names sanitize dots.
		"acme.srv": {Name: "acme.srv", Transport: pack.MCPTransportStdio, Command: "d", Enabled: true},
	}
	pool := NewMCPPoolFor(p, user, nil, nil)
	pool.connect = func(_ context.Context, spec pack.MCPServerSpec) (MCPDialer, error) {
		return &fakeEchoClient{tools: echoInProcessTools(spec.Name)}, nil
	}
	ctx := context.Background()

	names := func(role string) map[string]bool {
		a := NewSessionAssembler(p, "", RoleFor(p, role), pool, testPolicy(), "", nil)
		st := &SessionTools{skillTools: map[string][]string{}}
		seen := map[string]bool{}
		a.AssembleUserMCP(ctx, seen, st)
		out := map[string]bool{}
		for _, tl := range st.tools {
			out[tl.Name()] = true
		}
		return out
	}

	plan := names("planner")
	work := names("worker")
	if !plan["mcp__all-roles__ping"] || !work["mcp__all-roles__ping"] {
		t.Errorf("all-roles server missing: planner=%v worker=%v", plan, work)
	}
	// Dotted registry name → underscore-sanitized session tool name.
	if !plan["mcp__acme_srv__ping"] {
		t.Errorf("dotted name not attached/sanitized: %v", plan)
	}
	if plan["mcp__acme.srv__ping"] {
		t.Errorf("dotted name reached the session unsanitized: %v", plan)
	}
	if plan["mcp__workers__ping"] {
		t.Errorf("worker-scoped server leaked into planner: %v", plan)
	}
	if !work["mcp__workers__ping"] {
		t.Errorf("worker-scoped server missing from worker: %v", work)
	}
	if !plan["mcp__planners__ping"] || work["mcp__planners__ping"] {
		t.Errorf("planner scoping wrong: planner=%v worker=%v", plan, work)
	}
	if plan["mcp__disabled__ping"] || work["mcp__disabled__ping"] {
		t.Errorf("disabled server attached: %v / %v", plan, work)
	}

	// Collision: a pack tool claiming the same name wins; the user tool is
	// skipped (logged), the assembly continues. The pack tool spec carries
	// Roles so it actually assembles for the worker.
	p2 := mcpTestPack(nil, []pack.ToolSpec{{
		Kind: "mcp", Name: "mcp__all-roles__ping", MCPServer: "packsrv", MCPTool: "ping",
		Roles: []string{"worker"},
	}})
	p2.MCPServers = map[string]pack.MCPServerSpec{"packsrv": echoServer("packsrv", true)}
	// Assemble through the real path: the pack tool claims the name first,
	// then the user pass must not clobber it.
	user2 := map[string]pack.MCPServerSpec{
		"all-roles": {Name: "all-roles", Transport: pack.MCPTransportStdio, Command: "x", Enabled: true},
	}
	pool2 := NewMCPPoolFor(p2, user2, nil, nil)
	pool2.connect = func(_ context.Context, spec pack.MCPServerSpec) (MCPDialer, error) {
		return &fakeEchoClient{tools: echoInProcessTools(spec.Name)}, nil
	}
	a := NewSessionAssembler(p2, "", RoleFor(p2, "worker"), pool2, testPolicy(), "", nil)
	assembled, err := a.Assemble(ctx, nil)
	if err != nil {
		t.Fatalf("assemble with collision: %v", err)
	}
	count := 0
	for _, tl := range assembled.tools {
		if tl.Name() == "mcp__all-roles__ping" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("colliding tool attached %d times, want exactly 1 (pack tool wins)", count)
	}
}

// Regression (repo-audit self-campaign finding #225, HIGH): a lazy
// connect runs UNLOCKED; if Close nils the entries map during that window,
// the post-connect write panicked on a nil map. entry() must re-check
// closed after re-acquiring the lock and fail cleanly instead.
func TestMCPPoolEntryRaceWithClose(t *testing.T) {
	p := mcpTestPack(map[string]pack.MCPServerSpec{"packsrv": echoServer("packsrv", true)}, nil)
	pool := NewMCPPoolFor(p, nil, nil, nil)
	connected := make(chan struct{})
	pool.connect = func(_ context.Context, spec pack.MCPServerSpec) (MCPDialer, error) {
		close(connected) // signal: we are inside the unlocked connect window
		time.Sleep(80 * time.Millisecond)
		return &fakeEchoClient{tools: echoInProcessTools(spec.Name)}, nil
	}

	errCh := make(chan error, 1)
	go func() {
		_, err := pool.Resolve(context.Background(), "packsrv", "ping")
		errCh <- err
	}()
	select {
	case <-connected:
	case <-time.After(5 * time.Second):
		t.Fatal("connect was never entered (fixture broken)")
	}
	pool.Close() // lands while entry() is between its two lock sections

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("entry() after Close returned nil error, want the closed-pool error")
		}
		if !strings.Contains(err.Error(), "pool closed") {
			t.Errorf("err = %v, want the closed-pool error", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("entry() did not return after Close (possible nil-map panic race)")
	}
}
