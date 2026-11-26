package mcphttp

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

	actool "github.com/Autumn-27/norma/tool"
)

// --- streamable HTTP mock -------------------------------------------------------

// streamableServer is a minimal MCP server speaking Streamable HTTP. Handlers
// are fields so tests can shape responses per method; mu guards the request
// log (tests assert headers across concurrent phases).
type streamableServer struct {
	t *testing.T

	mu          sync.Mutex
	initialized bool
	lastSession string // Mcp-Session-Id header on the latest non-initialize request

	// callSSE, when non-nil, makes tools/call answers SSE-shaped.
	callSSE bool
}

func (s *streamableServer) handle(w http.ResponseWriter, r *http.Request) {
	var req rpcRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch req.Method {
	case "initialize":
		w.Header().Set("Mcp-Session-Id", "sess-123")
		writeJSONRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(`{"serverInfo":{"name":"mock"}}`)})
	case "notifications/initialized":
		s.initialized = true
		w.WriteHeader(http.StatusAccepted) // 202, no body
	case "tools/list":
		if s.lastSession != "sess-123" {
			http.Error(w, "session id not replayed", http.StatusBadRequest)
			return
		}
		writeJSONRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(`{"tools":[
			{"name":"search","description":"Search things","inputSchema":{"type":"object","properties":{"q":{"type":"string"}}}},
			{"name":"naked","description":"No schema declared"}
		]}`)})
	case "tools/call":
		if s.lastSession != "sess-123" {
			http.Error(w, "session id not replayed", http.StatusBadRequest)
			return
		}
		if name, _ := req.Params.(map[string]any)["name"].(string); name == "missing_tool" {
			writeJSONRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: "unknown tool"}})
			return
		}
		if s.callSSE {
			// SSE-shaped answer: an unrelated server-to-client notification
			// (no id), a frame for a different id, then the real answer as a
			// multi-line data frame.
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "event: message\n")
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"logs/update\",\"params\":{\"note\":\"noise\"}}\n")
			fmt.Fprintf(w, "\n")
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":99999,\"result\":{}}\n")
			fmt.Fprintf(w, "\n")
			fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%d,\n", req.ID)
			fmt.Fprintf(w, "data:  \"result\":{\"content\":[{\"type\":\"text\",\"text\":\"part1 \"},{\"type\":\"text\",\"text\":\"part2\"}],\"isError\":true}}\n")
			fmt.Fprintf(w, "\n")
			return
		}
		writeJSONRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(
			`{"content":[{"type":"text","text":"hello "},{"type":"text","text":"world"}],"isError":false}`)})
	default:
		writeJSONRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: &rpcError{Code: -32601, Message: "method not found: " + req.Method}})
	}
}

// sawInitialized reports whether the notifications/initialized POST arrived.
func (s *streamableServer) sawInitialized() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.initialized
}

func writeJSONRPC(w http.ResponseWriter, resp rpcResponse) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// trackSession records the Mcp-Session-Id on non-initialize requests (the
// handler method already ran; this wraps it).
func (s *streamableServer) wrap(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if sid := r.Header.Get("Mcp-Session-Id"); sid != "" {
			s.mu.Lock()
			s.lastSession = sid
			s.mu.Unlock()
		}
		if r.Header.Get("Accept") != "application/json, text/event-stream" {
			http.Error(w, "missing Accept", http.StatusNotAcceptable)
			return
		}
		h(w, r)
	}
}

func newStreamable(t *testing.T, callSSE bool) (*httptest.Server, *streamableServer) {
	t.Helper()
	s := &streamableServer{t: t, callSSE: callSSE}
	mux := http.NewServeMux()
	mux.HandleFunc("/mcp", s.wrap(s.handle))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, s
}

// --- legacy SSE mock ------------------------------------------------------------

// sseServer mocks the legacy transport: GET /sse announces the endpoint,
// POSTs are acknowledged 202, and answers are pushed onto the SSE stream
// asynchronously (the client dispatches them by pending id).
type sseServer struct {
	mu         sync.Mutex
	clients    int
	postBodies []rpcRequest
	sse        http.ResponseWriter
	sseDone    chan struct{}
}

func newSSEServer(t *testing.T) (*httptest.Server, *sseServer) {
	t.Helper()
	s := &sseServer{sseDone: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("/sse", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "text/event-stream" {
			http.Error(w, "want text/event-stream", http.StatusNotAcceptable)
			return
		}
		s.mu.Lock()
		s.clients++
		s.sse = w
		s.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "event: endpoint\ndata: /message?session=abc\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done() // hold the stream open until the client hangs up
		s.mu.Lock()
		close(s.sseDone)
		s.mu.Unlock()
	})
	mux.HandleFunc("/message", func(w http.ResponseWriter, r *http.Request) {
		var req rpcRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.postBodies = append(s.postBodies, req)
		s.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
		s.mu.Lock()
		wtr := s.sse
		s.mu.Unlock()
		if wtr == nil {
			return
		}
		switch req.Method {
		case "initialize":
			fmt.Fprintf(wtr, "data: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"serverInfo\":{\"name\":\"sse-mock\"}}}\n\n", req.ID)
		case "tools/list":
			fmt.Fprintf(wtr, "data: {\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"tools\":[{\"name\":\"echo\",\"description\":\"Echo\",\"inputSchema\":{\"type\":\"object\"}}]}}\n\n", req.ID)
		default:
			fmt.Fprintf(wtr, "data: {\"jsonrpc\":\"2.0\",\"id\":%d,\"error\":{\"code\":-32601,\"message\":\"nope\"}}\n\n", req.ID)
		}
		wtr.(http.Flusher).Flush()
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, s
}

// --- tests ----------------------------------------------------------------------

func TestStreamableHandshakeAndTools(t *testing.T) {
	srv, mock := newStreamable(t, false)
	c, err := New(context.Background(), "mock", srv.URL+"/mcp", map[string]string{"Authorization": "Bearer tok"}, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()
	if !mock.sawInitialized() {
		t.Error("notifications/initialized never arrived")
	}
	if sid := c.session(); sid != "sess-123" {
		t.Errorf("session id = %q, want sess-123", sid)
	}
	tools, err := c.Tools(context.Background())
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	if len(tools) != 2 {
		t.Fatalf("got %d tools, want 2", len(tools))
	}
	if tools[0].Name() != "mcp__mock__search" {
		t.Errorf("tool name = %q, want mcp__mock__search", tools[0].Name())
	}
	if tools[0].Description() != "Search things" {
		t.Errorf("description = %q", tools[0].Description())
	}
	if tools[0].InputSchema()["type"] != "object" {
		t.Errorf("schema = %v", tools[0].InputSchema())
	}
	// nil inputSchema → the {"type":"object"} default.
	if tools[1].InputSchema()["type"] != "object" {
		t.Errorf("default schema missing: %v", tools[1].InputSchema())
	}
	if mock.lastSession != "sess-123" {
		t.Errorf("Mcp-Session-Id not replayed on tools/list (saw %q)", mock.lastSession)
	}
}

func TestStreamableCallAndIsError(t *testing.T) {
	srv, _ := newStreamable(t, false)
	c, err := New(context.Background(), "mock", srv.URL+"/mcp", nil, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()
	tools, err := c.Tools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	res, err := tools[0].Call(context.Background(), json.RawMessage(`{"q":"x"}`), nil)
	if err != nil {
		t.Fatalf("Call: %v", err)
	}
	if res.IsError {
		t.Error("unexpected isError")
	}
	if got := res.Flatten(); got != "hello world" {
		t.Errorf("content = %q, want concatenated %q", got, "hello world")
	}
}

func TestStreamableSSEShapedResponse(t *testing.T) {
	srv, _ := newStreamable(t, true)
	c, err := New(context.Background(), "mock", srv.URL+"/mcp", nil, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()
	text, err := c.Call(context.Background(), "search", map[string]any{"q": "x"})
	// isError: true on the tool result surfaces as an error in Call.
	if err == nil {
		t.Fatal("expected isError to surface as an error from Call")
	}
	if text != "part1 part2" {
		t.Errorf("text = %q, want multi-line data frame concatenated", text)
	}
}

func TestStreamableRPCError(t *testing.T) {
	srv, _ := newStreamable(t, false)
	c, err := New(context.Background(), "mock", srv.URL+"/mcp", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, err = c.Call(context.Background(), "missing_tool", nil)
	if err == nil {
		t.Fatal("expected rpc error")
	}
	if !strings.Contains(err.Error(), "mcp rpc error -32601: unknown tool") {
		t.Errorf("error = %v", err)
	}
}

func TestStreamableHTTPStatusErrorAndSnippetCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req rpcRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method == "initialize" {
			writeJSONRPC(w, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: json.RawMessage(`{}`)})
			return
		}
		if req.ID == 0 { // notifications are 202s
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		fmt.Fprintln(w, strings.Repeat("x", 5000))
	}))
	defer srv.Close()
	c, err := New(context.Background(), "mock", srv.URL, nil, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer c.Close()
	_, err = c.Tools(context.Background())
	if err == nil {
		t.Fatal("expected http error")
	}
	if !strings.HasPrefix(err.Error(), "mcp http 500: ") {
		t.Errorf("error = %v", err)
	}
	// The snippet carries at most 2048 bytes of body.
	snippet := strings.TrimPrefix(err.Error(), "mcp http 500: ")
	if len(snippet) > 2048 {
		t.Errorf("snippet is %d bytes, want ≤ 2048", len(snippet))
	}
	if strings.Contains(snippet, strings.Repeat("x", 3000)) {
		t.Error("full 5000-byte body leaked into the error")
	}
}

func TestHeaderValidation(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		wantErr string
	}{
		{"empty key", map[string]string{"": "v"}, "invalid HTTP header name"},
		{"CR in key", map[string]string{"X-A\rX": "v"}, "invalid HTTP header name"},
		{"LF in key", map[string]string{"X-A\nX": "v"}, "invalid HTTP header name"},
		{"CRLF in value", map[string]string{"X-A": "v\r\nX-B: smuggled"}, "invalid HTTP header value"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := New(context.Background(), "mock", "http://127.0.0.1:1/mcp", tc.headers, false)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestHeaderKeyTrimmed(t *testing.T) {
	// Keys are trimmed, not rejected, when only surrounded by whitespace.
	srv, _ := newStreamable(t, false)
	c, err := New(context.Background(), "mock", srv.URL+"/mcp", map[string]string{"  Authorization  ": "Bearer tok"}, false)
	if err != nil {
		t.Fatalf("trimmed key rejected: %v", err)
	}
	c.Close()
}

func TestNewSSEEndpointDiscoveryAndDispatch(t *testing.T) {
	srv, mock := newSSEServer(t)
	c, err := NewSSE(context.Background(), "sse", srv.URL+"/sse", nil, false)
	if err != nil {
		t.Fatalf("NewSSE: %v", err)
	}
	if c.messageURL == "" || !strings.Contains(c.messageURL, "/message?session=abc") {
		t.Errorf("messageURL = %q, want resolved relative endpoint", c.messageURL)
	}
	if !strings.HasPrefix(c.messageURL, "http://") {
		t.Errorf("relative endpoint not resolved against %s", srv.URL)
	}
	tools, err := c.Tools(context.Background())
	if err != nil {
		t.Fatalf("Tools: %v", err)
	}
	if len(tools) != 1 || tools[0].Name() != "mcp__sse__echo" {
		t.Fatalf("tools = %v", tools)
	}
	mock.mu.Lock()
	posts := len(mock.postBodies)
	mock.mu.Unlock()
	if posts < 2 { // initialize + tools/list (notifications/initialized is a third)
		t.Errorf("only %d POSTs observed", posts)
	}
	if err := c.Close(); err != nil {
		t.Errorf("Close = %v, want nil", err)
	}
	// Close cancels the stream; the reader lands within the ≤1s bound.
	select {
	case <-mock.sseDone:
	case <-time.After(3 * time.Second):
		t.Error("SSE stream still open 3s after Close")
	}
}

func TestNewSSEHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprintln(w, "denied")
	}))
	defer srv.Close()
	_, err := NewSSE(context.Background(), "sse", srv.URL+"/sse", nil, false)
	if err == nil || !strings.Contains(err.Error(), "mcp sse http 403: denied") {
		t.Fatalf("err = %v", err)
	}
}

func TestProbe(t *testing.T) {
	srv, _ := newStreamable(t, false)
	c, err := New(context.Background(), "mock", srv.URL+"/mcp", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Probe(context.Background()); err != nil {
		t.Errorf("Probe = %v, want nil", err)
	}
	c2, err := New(context.Background(), "mock", "http://127.0.0.1:1/mcp", nil, false)
	if err == nil {
		c2.Close()
		t.Error("expected New against a dead endpoint to fail")
	}
}

func TestRegisterToolsCollision(t *testing.T) {
	srv, _ := newStreamable(t, false)
	c, err := New(context.Background(), "mock", srv.URL+"/mcp", nil, false)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	tools, err := c.Tools(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	dst := map[string]actool.CoreTool{}
	if err := RegisterTools(dst, tools...); err != nil {
		t.Fatalf("first register: %v", err)
	}
	if len(dst) != len(tools) {
		t.Fatalf("registry has %d entries, want %d", len(dst), len(tools))
	}
	err = RegisterTools(dst, tools...)
	if err == nil || !strings.Contains(err.Error(), `duplicate tool name "mcp__mock__search"`) {
		t.Fatalf("collision err = %v", err)
	}
}
