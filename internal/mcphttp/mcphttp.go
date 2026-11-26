// Package mcphttp adapts remote MCP servers to norma tool.CoreTools over the
// two HTTP transports:
//
//   - Streamable HTTP (protocol "2025-06-18"): JSON-RPC over HTTP POST; the
//     server answers either application/json or a text/event-stream carrying
//     the response. A server-assigned Mcp-Session-Id is captured on the
//     initialize response and replayed on every later request.
//   - Legacy SSE (protocol "2024-11-05"): one long-lived GET /sse whose first
//     data line announces a per-session POST endpoint; JSON-RPC responses are
//     delivered asynchronously on the stream and dispatched by pending id.
//
// Tool naming matches norma mcp.ToolName (mcp__<server>__<tool>) so remote
// tools are indistinguishable from stdio MCP tools downstream. Custom headers
// (Authorization, API keys, ...) come from the mcp.json row's env/headers map
// and are sent on every request; insecure skips TLS verification for
// self-signed endpoints.
//
// Deviations from the reference behavior spec (deliberate): the SSE reader
// never makes a blocking send to a waiter (pending channels are buffered and
// dispatched non-blocking, so a slow consumer cannot wedge the reader), Close
// always returns nil, and Probe re-runs tools/list rather than a full
// re-initialize — the initialize leg belongs to the constructor, and a
// re-initialize on a session-tracking server would invalidate the live
// session id.
package mcphttp

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
)

// Protocol versions advertised during the initialize handshake.
const (
	StreamableProtocol = "2025-06-18"
	LegacySSEProtocol  = "2024-11-05"
)

const (
	// requestTimeout bounds one HTTP round trip (Streamable HTTP only; the
	// legacy SSE GET stream is intentionally long-lived).
	requestTimeout = 120 * time.Second
	// maxSSELine bounds one SSE line / accumulated data frame.
	maxSSELine = 8 * 1024 * 1024
	// snippetLimit bounds the body excerpt carried in an HTTP-status error.
	snippetLimit = 2048
	// closeWait bounds how long Close waits for the legacy SSE reader to
	// observe the cancelled stream context.
	closeWait = time.Second
)

// ToolName builds the three-segment remote tool name, matching norma
// mcp.ToolName so both MCP transports share one naming scheme.
func ToolName(server, name string) string { return "mcp__" + server + "__" + name }

// --- JSON-RPC framing ---------------------------------------------------------

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      int             `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("mcp rpc error %d: %s", e.Code, e.Message)
}

// --- client -------------------------------------------------------------------

// Client is one connection to a remote MCP server. New speaks Streamable
// HTTP; NewSSE speaks the legacy SSE transport.
type Client struct {
	server  string
	url     string
	headers map[string]string
	http    *http.Client

	mu        sync.Mutex // guards nextID and sessionID
	nextID    int
	sessionID string

	protocol string

	// legacy SSE state (zero when speaking Streamable HTTP).
	legacy     bool
	messageURL string
	cancel     context.CancelFunc
	body       io.ReadCloser
	done       chan struct{}
	errCh      chan error
	serial     sync.Mutex // one outstanding POST at a time
	pendingMu  sync.Mutex
	pending    map[int]chan *rpcResponse
}

// validateHeaders trims keys and rejects empty keys and CR/LF injection in
// keys or values (such a header is either a config typo or header smuggling).
func validateHeaders(headers map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(headers))
	for key, value := range headers {
		clean := strings.TrimSpace(key)
		if clean == "" || strings.ContainsAny(clean, "\r\n") {
			return nil, fmt.Errorf("mcphttp: invalid HTTP header name %q", key)
		}
		if strings.ContainsAny(value, "\r\n\x00") {
			return nil, fmt.Errorf("mcphttp: invalid HTTP header value for %q", clean)
		}
		out[clean] = value
	}
	return out, nil
}

func httpClient(insecure bool, longLived bool) *http.Client {
	hc := &http.Client{}
	if !longLived {
		hc.Timeout = requestTimeout
	}
	if insecure {
		hc.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		}
	}
	return hc
}

// New connects to a Streamable HTTP MCP endpoint and performs the initialize
// handshake (capturing the server's Mcp-Session-Id, when it assigns one).
func New(ctx context.Context, serverName, url string, headers map[string]string, insecure bool) (*Client, error) {
	clean, err := validateHeaders(headers)
	if err != nil {
		return nil, err
	}
	c := &Client{
		server:   serverName,
		url:      url,
		headers:  clean,
		http:     httpClient(insecure, false),
		protocol: StreamableProtocol,
	}
	if err := c.initialize(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// NewSSE connects to a legacy SSE MCP server: GET <sseURL> streams events and
// its first data line announces the POST endpoint for this session. The
// stream runs on a connection-scoped context — Close cancels it and waits up
// to a second for the reader goroutine to land (a hung stream never wedges
// the caller).
func NewSSE(ctx context.Context, serverName, sseURL string, headers map[string]string, insecure bool) (*Client, error) {
	clean, err := validateHeaders(headers)
	if err != nil {
		return nil, err
	}
	streamCtx, cancel := context.WithCancel(context.Background())
	fail := func(err error) (*Client, error) {
		cancel()
		return nil, err
	}
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, sseURL, nil)
	if err != nil {
		return fail(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	for k, v := range clean {
		req.Header.Set(k, v)
	}
	hc := httpClient(insecure, true)
	resp, err := hc.Do(req)
	if err != nil {
		return fail(err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := readSnippet(resp.Body)
		resp.Body.Close()
		return fail(fmt.Errorf("mcp sse http %d: %s", resp.StatusCode, snippet))
	}
	reader := bufio.NewReader(resp.Body)
	endpoint, err := readEndpoint(reader, sseURL)
	if err != nil {
		resp.Body.Close()
		return fail(err)
	}
	c := &Client{
		server:     serverName,
		url:        sseURL,
		headers:    clean,
		http:       hc,
		protocol:   LegacySSEProtocol,
		legacy:     true,
		messageURL: endpoint,
		cancel:     cancel,
		body:       resp.Body,
		done:       make(chan struct{}),
		errCh:      make(chan error, 1),
		pending:    make(map[int]chan *rpcResponse),
	}
	go c.readSSE(reader)
	if err := c.initialize(ctx); err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// readEndpoint consumes the SSE stream until the first non-empty data line —
// the POST endpoint for this session (absolute URL or relative to sseURL).
func readEndpoint(r *bufio.Reader, base string) (string, error) {
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return "", fmt.Errorf("mcp sse: reading endpoint: %w", err)
		}
		line = strings.TrimRight(line, "\r\n")
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		candidate := strings.TrimSpace(line[len("data:"):])
		if candidate == "" {
			continue
		}
		u, err := url.Parse(candidate)
		if err != nil {
			return "", fmt.Errorf("mcp sse: endpoint URL %q: %w", candidate, err)
		}
		if u.IsAbs() {
			return candidate, nil
		}
		b, err := url.Parse(base)
		if err != nil {
			return "", err
		}
		return b.ResolveReference(u).String(), nil
	}
}

// readSSE pumps response frames off the legacy stream into per-id pending
// channels. Sends are non-blocking: a waiter that gave up (ctx cancelled)
// must never wedge this loop — it exits only when the stream dies, and Close
// relies on that (bounded by closeWait).
func (c *Client) readSSE(r *bufio.Reader) {
	defer close(c.done)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				select {
				case c.errCh <- err:
				default:
				}
			}
			return
		}
		line = strings.TrimRight(line, "\r\n")
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		var resp rpcResponse
		if err := json.Unmarshal([]byte(strings.TrimSpace(line[len("data:"):])), &resp); err != nil {
			continue // notifications / non-response frames
		}
		c.pendingMu.Lock()
		ch := c.pending[resp.ID]
		delete(c.pending, resp.ID)
		c.pendingMu.Unlock()
		if ch != nil {
			select {
			case ch <- &resp:
			default:
			}
		}
	}
}

// initialize performs the MCP handshake: initialize (with our clientInfo)
// followed by the notifications/initialized notification.
func (c *Client) initialize(ctx context.Context) error {
	if _, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": c.protocol,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "artex-anything", "version": "0.1"},
	}); err != nil {
		return err
	}
	return c.notify(ctx, "notifications/initialized", map[string]any{})
}

// Probe is the health check behind GET /api/mcp/{pack}/{server}/health: one
// live tools/list round trip through the established session. (The initialize
// leg of the handshake already ran in New/NewSSE — re-initializing would
// invalidate a session-tracking server's id.)
func (c *Client) Probe(ctx context.Context) error {
	_, err := c.call(ctx, "tools/list", map[string]any{})
	return err
}

type remoteTool struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"inputSchema"`
}

// Tools lists the server's tools, adapted to CoreTools under
// mcp__<server>__<tool>. Every tool asks its human before running (AskUser
// default) and truncates oversized output through actool.Capture.
func (c *Client) Tools(ctx context.Context) ([]actool.CoreTool, error) {
	raw, err := c.call(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var res struct {
		Tools []remoteTool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("mcphttp: decoding tools/list: %w", err)
	}
	out := make([]actool.CoreTool, 0, len(res.Tools))
	for _, rt := range res.Tools {
		out = append(out, c.wrapTool(rt))
	}
	return out, nil
}

// RegisterTools merges tools into a registry keyed by final tool name. A
// duplicate final name — two servers exporting the same tool name, or a
// remote tool colliding with an existing pack tool — is rejected with an
// error naming the collision; silent last-writer-wins shadowing is the bug
// class this rule exists to prevent.
func RegisterTools(dst map[string]actool.CoreTool, tools ...actool.CoreTool) error {
	for _, t := range tools {
		name := t.Name()
		if _, ok := dst[name]; ok {
			return fmt.Errorf("mcphttp: duplicate tool name %q (already registered)", name)
		}
		dst[name] = t
	}
	return nil
}

func (c *Client) wrapTool(rt remoteTool) actool.CoreTool {
	schema := rt.InputSchema
	if schema == nil {
		schema = map[string]any{"type": "object"}
	}
	full := ToolName(c.server, rt.Name)
	return actool.Build(actool.Spec{
		Name:        full,
		Description: rt.Description,
		Schema:      schema,
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.AskUser("call MCP tool " + full + "?")
		},
		Run: func(ctx context.Context, in json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
			var args any
			if len(in) > 0 {
				_ = json.Unmarshal(in, &args)
			}
			raw, err := c.call(ctx, "tools/call", map[string]any{"name": rt.Name, "arguments": args})
			if err != nil {
				return actool.Errorf("Error: " + err.Error()), nil
			}
			var res struct {
				Content []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"content"`
				IsError bool `json:"isError"`
			}
			if err := json.Unmarshal(raw, &res); err != nil {
				return actool.Errorf("Error: bad MCP response: " + err.Error()), nil
			}
			var text strings.Builder
			for _, blk := range res.Content {
				text.WriteString(blk.Text)
			}
			// Same output discipline as builtin/custom tools: oversized MCP
			// results are truncated to the session's MaxOutputChars (or
			// spilled to disk when a ToolOutputDir is configured) instead of
			// flooding the model's context.
			return actool.Result{
				Content: []llm.ContentBlock{llm.TextBlock(actool.Capture(tc, text.String()))},
				IsError: res.IsError,
			}, nil
		},
	})
}

// Call invokes one tool by its remote name and returns the concatenated text
// of its content blocks. It bypasses the CoreTool permission layer — for
// backend jobs that call MCP tools programmatically, not for agents.
func (c *Client) Call(ctx context.Context, tool string, args any) (string, error) {
	raw, err := c.call(ctx, "tools/call", map[string]any{"name": tool, "arguments": args})
	if err != nil {
		return "", err
	}
	var res struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", fmt.Errorf("mcphttp: bad tools/call response: %w", err)
	}
	var text strings.Builder
	for _, blk := range res.Content {
		text.WriteString(blk.Text)
	}
	if res.IsError {
		return text.String(), fmt.Errorf("mcp tool %q error: %s", tool, text.String())
	}
	return text.String(), nil
}

// Close terminates the session best-effort: Streamable HTTP sends the spec's
// DELETE with the session id (servers that do not track sessions ignore it);
// legacy SSE cancels the stream context and waits up to a second for the
// reader. Always returns nil — teardown failures are not caller-actionable.
func (c *Client) Close() error {
	if !c.legacy {
		c.mu.Lock()
		sid := c.sessionID
		c.mu.Unlock()
		if sid == "" {
			return nil
		}
		req, err := http.NewRequest(http.MethodDelete, c.url, nil)
		if err != nil {
			return nil
		}
		req.Header.Set("Mcp-Session-Id", sid)
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		if resp, err := c.http.Do(req); err == nil {
			resp.Body.Close()
		}
		return nil
	}
	if c.cancel != nil {
		c.cancel()
	}
	if c.body != nil {
		_ = c.body.Close()
	}
	if c.done != nil {
		select {
		case <-c.done:
		case <-time.After(closeWait):
		}
	}
	return nil
}

// --- JSON-RPC over Streamable HTTP ---------------------------------------------

func (c *Client) nextReqID() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nextID++
	return c.nextID
}

func (c *Client) session() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sessionID
}

func (c *Client) setSession(sid string) {
	c.mu.Lock()
	c.sessionID = sid
	c.mu.Unlock()
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	resp, err := c.roundTrip(ctx, rpcRequest{JSONRPC: "2.0", ID: c.nextReqID(), Method: method, Params: params}, true)
	if err != nil {
		return nil, err
	}
	if resp == nil {
		return nil, fmt.Errorf("mcp: empty response for %s", method)
	}
	if resp.Error != nil {
		return nil, resp.Error
	}
	return resp.Result, nil
}

func (c *Client) notify(ctx context.Context, method string, params any) error {
	_, err := c.roundTrip(ctx, rpcRequest{JSONRPC: "2.0", Method: method, Params: params}, false)
	return err
}

// roundTrip POSTs one JSON-RPC frame. Notifications expect a bare 202; calls
// are answered either as application/json or as a text/event-stream whose
// data frames carry the response (parseSSE finds the frame matching our id).
func (c *Client) roundTrip(ctx context.Context, body rpcRequest, expectResp bool) (*rpcResponse, error) {
	if c.legacy {
		return c.legacyRoundTrip(ctx, body, expectResp)
	}
	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", c.protocol)
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	if sid := c.session(); sid != "" {
		req.Header.Set("Mcp-Session-Id", sid)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	// Capture the session id the server assigns on initialize; replay it on
	// every later request for the life of the client.
	if sid := resp.Header.Get("Mcp-Session-Id"); sid != "" && c.session() == "" {
		c.setSession(sid)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mcp http %d: %s", resp.StatusCode, readSnippet(resp.Body))
	}
	if !expectResp {
		return nil, nil // notification — the 202 body (if any) carries no reply
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return parseSSE(resp.Body, body.ID)
	}
	var out rpcResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("mcp: decoding %s response: %w", body.Method, err)
	}
	return &out, nil
}

// legacyRoundTrip POSTs to the session's message endpoint; the POST itself is
// only an acknowledgement (202) — the JSON-RPC response arrives on the SSE
// stream and readSSE dispatches it to the pending channel registered here.
// Calls are serialized: the reference implementation's single streamErr
// fan-out cannot serve concurrent waiters anyway.
func (c *Client) legacyRoundTrip(ctx context.Context, body rpcRequest, expectResp bool) (*rpcResponse, error) {
	c.serial.Lock()
	defer c.serial.Unlock()

	data, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	var reply chan *rpcResponse
	if expectResp {
		reply = make(chan *rpcResponse, 1)
		c.pendingMu.Lock()
		c.pending[body.ID] = reply
		c.pendingMu.Unlock()
		defer func() {
			c.pendingMu.Lock()
			delete(c.pending, body.ID)
			c.pendingMu.Unlock()
		}()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.messageURL, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for k, v := range c.headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mcp sse http %d: %s", resp.StatusCode, readSnippet(resp.Body))
	}
	resp.Body.Close()
	if !expectResp {
		return nil, nil
	}
	select {
	case r := <-reply:
		return r, nil
	case err := <-c.errCh:
		return nil, fmt.Errorf("mcp sse stream: %w", err)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// parseSSE scans an SSE response body and returns the first data frame that
// decodes to a JSON-RPC response with our id. Frames accumulate multi-line
// data: fields and flush on the blank-line event boundary; server-initiated
// requests and notifications (no matching id) are skipped — a server may
// interleave them with the answer to our POST.
func parseSSE(r io.Reader, wantID int) (*rpcResponse, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), maxSSELine)
	var data strings.Builder
	flush := func() (*rpcResponse, bool) {
		if data.Len() == 0 {
			return nil, false
		}
		payload := data.String()
		data.Reset()
		var out rpcResponse
		if err := json.Unmarshal([]byte(payload), &out); err != nil {
			return nil, false // not a JSON-RPC frame (e.g. a plain notification) — keep scanning
		}
		if out.ID != wantID {
			return nil, false
		}
		return &out, true
	}
	for sc.Scan() {
		line := sc.Text()
		if line == "" { // event boundary
			if resp, ok := flush(); ok {
				return resp, nil
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			data.WriteString(strings.TrimSpace(line[len("data:"):]))
		}
	}
	if resp, ok := flush(); ok {
		return resp, nil
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("mcp: no matching response in event stream")
}

// readSnippet reads at most snippetLimit bytes of an error body for the error
// message — a 500 page is diagnostic context, not payload.
func readSnippet(r io.Reader) string {
	b, _ := io.ReadAll(io.LimitReader(r, snippetLimit))
	return strings.TrimSpace(string(b))
}
