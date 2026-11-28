// mcp.go: the per-run MCP client pool (decision D1). Pack-declared servers
// (mcp.json, Pack.MCPServers) are connected lazily — only when a role's
// assembled toolset actually references them — and one connection is shared
// by every planner/worker session of the run, so handshakes amortize instead
// of re-running per wake. Chat builds its own pool per turn over the same
// type.
//
// ARTEX semantics: a server that fails to connect (bad URL, dead process,
// disabled) never fails the run. The failure is journalled once as a warning
// and cached, and the server's tools resolve as absent — role sessions that
// referenced them assemble without those tools.
package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/Autumn-27/norma/mcp"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"

	"github.com/artex-anything/artex-anything/internal/config"
	"github.com/artex-anything/artex-anything/internal/mcphttp"
	"github.com/artex-anything/artex-anything/pack"
)

// MCPDialer is the transport-agnostic surface the pool needs (exported so
// hosts and tests can inject dialers via Config.MCPConnect). Satisfied by
// norma *mcp.Client (stdio — Close kills the child process) and
// *mcphttp.Client (Streamable HTTP and legacy SSE).
type MCPDialer interface {
	Tools(ctx context.Context) ([]tool.CoreTool, error)
	Close() error
}

// defaultConnect opens one connection per transport. Env doubles as stdio
// extra environment (norma overlays it on os.Environ when non-empty) and as
// the HTTP header set for http/sse (mcp.json's dual use of the map).
func defaultConnect(ctx context.Context, spec pack.MCPServerSpec) (MCPDialer, error) {
	switch spec.Transport {
	case pack.MCPTransportHTTP:
		return mcphttp.New(ctx, spec.Name, spec.URL, spec.Env, spec.Insecure)
	case pack.MCPTransportSSE:
		return mcphttp.NewSSE(ctx, spec.Name, spec.URL, spec.Env, spec.Insecure)
	case pack.MCPTransportStdio:
		return mcp.NewStdioClient(ctx, spec.Name, spec.Command, spec.Env, spec.Args...)
	default:
		return nil, fmt.Errorf("loop: mcp server %q: unknown transport %q", spec.Name, spec.Transport)
	}
}

// poolEntry is one connected server: the live client plus its tool list
// indexed by the REMOTE tool name (no mcp__<server>__ prefix — pack tool
// specs reference the server-side name). err caches a failed connect so a
// broken server is warned about once per pool, not once per session.
type poolEntry struct {
	client MCPDialer
	byName map[string]tool.CoreTool
	err    error
}

// MCPPool lazily connects MCP servers and caches each client with its Tools
// result. The server map is MERGED: the pack's mcp.json declarations plus
// the user-level registry (Config.UserMCPServers — global across packs).
// On a name conflict the PACK server wins (the user registry shadows
// nothing a pack author explicitly declared); the constructor warns once
// per conflicted name. Safe for concurrent use (workers assemble their
// sessions in parallel).
type MCPPool struct {
	pack *pack.Pack
	// user is the merged-under registry (pack wins on name conflicts — the
	// conflicting rows are dropped here so resolution stays one lookup).
	user map[string]pack.MCPServerSpec
	// warn receives one persistent diagnostic per failed server (the loop
	// journals it as a warning row; chat lands it on the transcript).
	warn func(format string, args ...any)
	logf func(format string, args ...any)

	mu      sync.Mutex
	entries map[string]*poolEntry
	connect func(ctx context.Context, spec pack.MCPServerSpec) (MCPDialer, error)
	closed  bool
}

// NewMCPPool builds an empty pool over a loaded pack (no user registry).
// warn (may be nil) receives connect-failure diagnostics; logf (may be nil)
// receives informational lines.
func NewMCPPool(p *pack.Pack, warn func(format string, args ...any), logf func(format string, args ...any)) *MCPPool {
	return NewMCPPoolFor(p, nil, warn, logf)
}

// NewMCPPoolFor builds a pool over the pack's mcp.json MERGED with the
// user-level registry (user under pack — a pack server with the same name
// takes precedence and the user row is dropped, with one warning). The user
// map must already be loaded (Config.UserMCPServers; the manager loads
// <DataDir>/mcp_servers.json fresh per run/turn so registry edits apply
// without a restart).
func NewMCPPoolFor(p *pack.Pack, user map[string]pack.MCPServerSpec, warn func(format string, args ...any), logf func(format string, args ...any)) *MCPPool {
	merged := make(map[string]pack.MCPServerSpec, len(user))
	for name, spec := range user {
		if _, clash := p.MCPServers[name]; clash {
			if warn != nil {
				warn("user mcp server %q ignored: pack %q declares a server with the same name — pack wins", name, p.Name)
			}
			continue
		}
		merged[name] = spec
	}
	m := &MCPPool{
		pack:    p,
		user:    merged,
		warn:    warn,
		logf:    logf,
		entries: map[string]*poolEntry{},
		connect: defaultConnect,
	}
	return m
}

func (p *MCPPool) log(format string, args ...any) {
	if p.logf != nil {
		p.logf(format, args...)
	}
}

func (p *MCPPool) warnf(format string, args ...any) {
	if p.warn != nil {
		p.warn(format, args...)
	}
}

// Resolve returns the pool's CoreTool for (server, remoteTool), connecting
// the server on first reference. A connect/list failure is journalled once
// and returned on every later reference for the pool's lifetime.
func (p *MCPPool) Resolve(ctx context.Context, server, remoteTool string) (tool.CoreTool, error) {
	entry, err := p.entry(ctx, server)
	if err != nil {
		return nil, err
	}
	t, ok := entry.byName[remoteTool]
	if !ok {
		return nil, fmt.Errorf("loop: mcp server %q exports no tool %q", server, remoteTool)
	}
	return t, nil
}

// entry returns (and lazily builds) the pool entry for one server.
func (p *MCPPool) entry(ctx context.Context, server string) (*poolEntry, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, fmt.Errorf("loop: mcp pool closed (server %q unavailable)", server)
	}
	if e, ok := p.entries[server]; ok {
		p.mu.Unlock()
		return e, e.err
	}
	p.mu.Unlock()

	e := p.connectEntry(ctx, server)

	p.mu.Lock()
	// Close may have won the race while we were connecting below (the
	// connect runs unlocked): Close nils the entries map, so writing here
	// without re-checking would panic on a nil map (found by the repo-audit
	// self-campaign). Re-check and fail cleanly; the freshly-connected
	// client is closed as best-effort teardown.
	if p.closed {
		p.mu.Unlock()
		if e.client != nil {
			_ = e.client.Close()
		}
		return nil, fmt.Errorf("loop: mcp pool closed (server %q unavailable)", server)
	}
	// A concurrent Resolve may have connected the same server while we were
	// below; keep the first entry and discard ours (Close of the loser is
	// safe — closing a fresh connection is best-effort teardown).
	if prev, ok := p.entries[server]; ok {
		p.mu.Unlock()
		if e.client != nil {
			_ = e.client.Close()
		}
		return prev, prev.err
	}
	// A caller whose own context died mid-handshake (e.g. a worker cancelled
	// while the MCP handshake ran) must not poison the pool: the failure is
	// the CALLER's, not the server's — cache everything else (repo-audit
	// finding: a transient cancellation was cached as a permanent pool
	// error, disabling the server for the rest of the run).
	if e.err != nil && ctx.Err() != nil {
		p.mu.Unlock()
		return e, e.err
	}
	p.entries[server] = e
	p.mu.Unlock()
	return e, e.err
}

// connectEntry runs the (uncached) connect + tools/list for one server.
// Never fails the caller: every failure lands in the returned entry and is
// journalled here exactly once. ${VAR} interpolation happens HERE — connect
// time — never at load/save time, so registry files only ever store
// templates and a changed environment applies on the next connect.
func (p *MCPPool) connectEntry(ctx context.Context, server string) *poolEntry {
	spec, ok := p.pack.MCPServers[server]
	if !ok {
		spec, ok = p.user[server]
	}
	if !ok {
		e := &poolEntry{err: fmt.Errorf("loop: mcp server %q is not declared in mcp.json or the user MCP registry", server)}
		p.warnf("%v", e.err)
		return e
	}
	if !spec.Enabled {
		e := &poolEntry{err: fmt.Errorf("loop: mcp server %q is disabled; the engine never connects to it", server)}
		p.warnf("%v", e.err)
		return e
	}
	expanded, err := config.ExpandMCPServerSpec(spec)
	if err != nil {
		e := &poolEntry{err: fmt.Errorf("loop: %v", err)}
		p.warnf("%v (its tools are unavailable this run)", e.err)
		return e
	}
	spec = expanded
	client, err := p.connect(ctx, spec)
	if err != nil {
		e := &poolEntry{err: fmt.Errorf("loop: connecting mcp server %q (%s): %v", server, spec.Transport, err)}
		p.warnf("%v (its tools are unavailable this run)", e.err)
		return e
	}
	tools, err := client.Tools(ctx)
	if err != nil {
		_ = client.Close()
		e := &poolEntry{err: fmt.Errorf("loop: listing tools of mcp server %q: %v", server, err)}
		p.warnf("%v (its tools are unavailable this run)", e.err)
		return e
	}
	byName := make(map[string]tool.CoreTool, len(tools))
	for _, t := range tools {
		byName[remoteToolName(server, t.Name())] = t
	}
	p.log("mcp server %q connected (%d tools)", server, len(tools))
	return &poolEntry{client: client, byName: byName}
}

// remoteToolName strips the mcp__<server>__ prefix from an adapted tool name.
// A name without the expected prefix is returned whole (InProcessServer and
// both mcphttp transports use the same three-segment scheme, so this is a
// defensive fallback, not a live path).
func remoteToolName(server, name string) string {
	return strings.TrimPrefix(name, "mcp__"+server+"__")
}

// --- ${VAR} interpolation at connect ------------------------------------------
// (the expansion itself is config.ExpandMCPServerSpec — one implementation
// shared with the server's refresh/health probes; only the wiring lives here)

// --- user-level servers in sessions --------------------------------------------

// userServerNames returns the merged pool's user-level server names, sorted
// (deterministic tool ordering across sessions).
func (p *MCPPool) userServerNames() []string {
	out := make([]string, 0, len(p.user))
	for name := range p.user {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// AssembleUserMCP attaches every user-level MCP server this role is scoped
// to (Roles empty = all roles; roleMatches), connecting lazily through the
// pool's failure-cached path. User tools are eager: the registry is a
// deliberate user opt-in, so schemas advertise without a pack tool spec or
// skill gate. ARTEX semantics hold — a server that fails to connect (bad
// url, unset ${VAR}, dead endpoint) never fails the session: the pool has
// already journalled the warning and the role assembles without it. A tool
// name collision with an already-assembled name skips just that tool (pack
// wins — the same precedence the pool applies on server names).
func (a *SessionAssembler) AssembleUserMCP(ctx context.Context, seen map[string]bool, st *SessionTools) {
	if a.pool == nil {
		return
	}
	for _, server := range a.pool.userServerNames() {
		spec := a.pool.user[server]
		if !spec.Enabled {
			continue
		}
		if !roleMatches(spec.Roles, a.role.Key) {
			continue
		}
		entry, err := a.pool.entry(ctx, server)
		if err != nil {
			a.log("user mcp server %q skipped: %v", server, err)
			continue
		}
		for _, remote := range sortedToolNames(entry.byName) {
			full := "mcp__" + userToolServerPart(server) + "__" + remote
			if seen[full] {
				a.log("user mcp tool %q skipped: name already assembled (pack wins)", full)
				continue
			}
			seen[full] = true
			st.tools = append(st.tools, wrapUserMCPTool(full, entry.byName[remote], a.policy))
		}
	}
}

// userToolServerPart sanitizes a user server name for tool-name use. The
// registry allows dots (Claude-Code-style names like "acme.web-search-sse"),
// but provider tool-name rules do not — dots become underscores in the
// derived mcp__<server>__<tool> session name (the registry name itself is
// unchanged everywhere else).
var userToolServerPart = strings.NewReplacer(".", "_").Replace

// sortedToolNames lists one connected server's remote tool names sorted.
func sortedToolNames(byName map[string]tool.CoreTool) []string {
	out := make([]string, 0, len(byName))
	for name := range byName {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// wrapUserMCPTool re-publishes one pool CoreTool under its full
// mcp__<server>__<tool> name, routing permissions through the run's guard
// policy (the same decide path pack mcp tools take). Schema and description
// come from the remote tool.
func wrapUserMCPTool(full string, remote tool.CoreTool, policy *guardPolicy) tool.CoreTool {
	schema := remote.InputSchema()
	if schema == nil {
		schema = map[string]any{"type": "object"}
	}
	description := remote.Description()
	return tool.Build(tool.Spec{
		Name:        full,
		Description: description,
		Prompt:      description,
		Schema:      schema,
		Permissions: func(ctx context.Context, in json.RawMessage, _ permission.Context) permission.Decision {
			return policy.decide(ctx, full, in)
		},
		Run: func(ctx context.Context, in json.RawMessage, tc *tool.ToolContext) (tool.Result, error) {
			return remote.Call(ctx, in, tc)
		},
	})
}

// Close tears down every live connection (stdio children are killed by the
// norma client's Close). Idempotent and nil-safe; later Resolve calls report
// the pool as closed — a run settles exactly once and its sessions are gone
// by then.
func (p *MCPPool) Close() {
	if p == nil {
		return
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	entries := p.entries
	p.entries = nil
	p.mu.Unlock()
	for name, e := range entries {
		if e.client != nil {
			if err := e.client.Close(); err != nil {
				p.log("mcp server %q close: %v", name, err)
			}
		}
	}
}
