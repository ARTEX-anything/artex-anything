package loop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/mcp"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/skill"
	"github.com/Autumn-27/norma/tool"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/guard"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// The unit matrix runs against norma's InProcessServer — no subprocesses.
// The stdio fixture (testdata/mcp-echo) is exercised only by the integration
// tests in mcp_integration_test.go.

// fakeEchoClient adapts an InProcessServer to the pool's mcpClient surface
// and records Close calls (pool teardown assertions).
type fakeEchoClient struct {
	tools   []tool.CoreTool
	closed  atomic.Bool
	onClose func()
}

func (c *fakeEchoClient) Tools(context.Context) ([]tool.CoreTool, error) { return c.tools, nil }
func (c *fakeEchoClient) Close() error {
	c.closed.Store(true)
	if c.onClose != nil {
		c.onClose()
	}
	return nil
}

// echoInProcessTools is the InProcessServer backing every fake client.
func echoInProcessTools(server string) []tool.CoreTool {
	return mcp.InProcessServer(server, []mcp.InProcessTool{{
		Name:        "ping",
		Description: "echoes its input back",
		Schema: map[string]any{
			"type":       "object",
			"properties": map[string]any{"msg": map[string]any{"type": "string"}},
			"required":   []any{"msg"},
		},
		Handler: func(_ context.Context, args json.RawMessage) (string, error) {
			var a struct {
				Msg string `json:"msg"`
			}
			_ = json.Unmarshal(args, &a)
			return "pong: " + a.Msg, nil
		},
	}})
}

// fakeEchoPool builds a pool whose connect never touches a real transport:
// every server resolves to an InProcessServer-backed fake client. The
// returned slice pointer accumulates the created clients (teardown checks).
func fakeEchoPool(p *pack.Pack, connectErr map[string]error) (*MCPPool, *[]*fakeEchoClient) {
	var clients []*fakeEchoClient
	pool := NewMCPPool(p, nil, nil)
	pool.connect = func(_ context.Context, spec pack.MCPServerSpec) (MCPDialer, error) {
		if err, ok := connectErr[spec.Name]; ok {
			return nil, err
		}
		c := &fakeEchoClient{tools: echoInProcessTools(spec.Name)}
		clients = append(clients, c)
		return c, nil
	}
	return pool, &clients
}

// mcpTestPack is a pack with planner/worker roles, the given mcp.json
// servers, and the given tool specs.
func mcpTestPack(servers map[string]pack.MCPServerSpec, tools []pack.ToolSpec) *pack.Pack {
	return &pack.Pack{
		APIVersion: pack.APIVersion,
		Name:       "mcp-test",
		Version:    "0.0.1",
		Roles: []pack.RoleSpec{
			{Key: "planner", Kind: "planner", MaxTurns: 10,
				Tools: []string{"graph_overview", "set_goals", "add_intent", "prove_goal", "node_detail"}},
			{Key: "worker", Kind: "worker", MaxTurns: 12,
				Tools: []string{"record_fact", "insert_entities", "report_finding", "node_detail"}},
		},
		Tools:      tools,
		MCPServers: servers,
	}
}

func echoServer(name string, enabled bool) pack.MCPServerSpec {
	return pack.MCPServerSpec{
		Name: name, Transport: pack.MCPTransportStdio,
		Command: "echo-fixture", Enabled: enabled,
	}
}

func testPolicy() *GuardPolicy { return NewGuardPolicy(nil, AskDeny, nil, 0, nil) }

// skillDir writes a SKILL.md naming the given servers under dir/skills/<name>/
// and returns dir (the PackDir the assembler loads skills from).
func skillDir(t *testing.T, servers ...string) string {
	t.Helper()
	dir := t.TempDir()
	var list string
	for _, s := range servers {
		list += "  - " + s + "\n"
	}
	md := "---\nname: echo-user\ndescription: Pings the echo server when the task asks for a ping.\nmcps:\n" + list +
		"---\nInvoke ping with a short message and report the reply."
	if err := osMkdirAllWrite(dir, "skills/echo-user/SKILL.md", md); err != nil {
		t.Fatal(err)
	}
	return dir
}

// --- pool ------------------------------------------------------------------

// The pool connects lazily, caches per server (one client for N resolves),
// and caches failures (one warning-worthy failure, no reconnect storm).
func TestMCPPoolResolveCaches(t *testing.T) {
	p := mcpTestPack(map[string]pack.MCPServerSpec{
		"echo":   echoServer("echo", true),
		"broken": echoServer("broken", true),
		"off":    echoServer("off", false),
	}, nil)
	pool, clients := fakeEchoPool(p, map[string]error{"broken": errBoom()})

	ctx := context.Background()
	c1, err := pool.Resolve(ctx, "echo", "ping")
	if err != nil {
		t.Fatalf("Resolve echo: %v", err)
	}
	if c2, _ := pool.Resolve(ctx, "echo", "ping"); c1 != c2 {
		t.Error("two resolves produced different tools; the connection should be cached")
	}
	if len(*clients) != 1 {
		t.Errorf("clients connected = %d, want 1 (cached)", len(*clients))
	}
	if _, err := pool.Resolve(ctx, "echo", "missing"); err == nil {
		t.Error("Resolve of an unexported tool should fail")
	} else if !strings.Contains(err.Error(), "exports no tool") {
		t.Errorf("unexported-tool error = %v", err)
	}

	if _, err := pool.Resolve(ctx, "broken", "ping"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("broken server: err = %v, want the connect failure", err)
	}
	if _, err := pool.Resolve(ctx, "broken", "ping"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("second resolve of broken server: err = %v, want the cached failure", err)
	}
	if len(*clients) != 1 {
		t.Errorf("broken server reconnected on second resolve (clients = %d)", len(*clients))
	}

	if _, err := pool.Resolve(ctx, "off", "ping"); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Errorf("disabled server: err = %v, want a disabled message", err)
	}
	if _, err := pool.Resolve(ctx, "ghost", "ping"); err == nil || !strings.Contains(err.Error(), "not declared") {
		t.Errorf("undeclared server: err = %v", err)
	}

	pool.Close()
	if !(*clients)[0].closed.Load() {
		t.Error("pool.Close did not close the connected client")
	}
	if _, err := pool.Resolve(ctx, "echo", "ping"); err == nil {
		t.Error("Resolve after Close should fail")
	}
}

// --- assembly: per-role visibility ------------------------------------------

// Per-role visibility: a role sees exactly the pack tools scoped to it —
// the mcp tool through its role.Tools binding (which is also what attaches
// the server), the cli tool through spec.Roles.
func TestAssemblePerRoleVisibility(t *testing.T) {
	p := mcpTestPack(map[string]pack.MCPServerSpec{"echo": echoServer("echo", true)},
		[]pack.ToolSpec{
			{Name: "planner_only", Kind: "mcp", MCPServer: "echo", MCPTool: "ping", Roles: []string{"planner"}},
			{Name: "worker_only", Kind: "cli", Command: []string{"echo"}, Roles: []string{"worker"}},
		})
	p.Roles[0].Tools = append(p.Roles[0].Tools, "planner_only") // bind: role.Tools attaches the server
	pool, _ := fakeEchoPool(p, nil)
	ctx := context.Background()

	plannerAsm := NewSessionAssembler(p, "", RoleFor(p, "planner"), pool, testPolicy(), "", nil)
	plannerTools, err := plannerAsm.Assemble(ctx, nil)
	if err != nil {
		t.Fatalf("planner assemble: %v", err)
	}
	if !assembledHas(plannerTools, "planner_only") {
		t.Error("planner assembly missing planner_only")
	}
	if assembledHas(plannerTools, "worker_only") {
		t.Error("planner assembly contains the worker-scoped cli tool")
	}

	workerAsm := NewSessionAssembler(p, "", RoleFor(p, "worker"), pool, testPolicy(), "", nil)
	workerTools, err := workerAsm.Assemble(ctx, nil)
	if err != nil {
		t.Fatalf("worker assemble: %v", err)
	}
	if !assembledHas(workerTools, "worker_only") {
		t.Error("worker assembly missing worker_only")
	}
	if assembledHas(workerTools, "planner_only") {
		t.Error("worker assembly contains the planner-scoped mcp tool")
	}
}

// --- assembly: deferred classification ---------------------------------------

// Deferred (advertised AND unlocked), eager (directly bound), and locked
// (skill-gated) coexist in one assembly: all three are advertised names,
// only the first two are callable before a skill invoke, and Apply wires
// DeferredTools + a non-nil UnlockSet + the last system-prompt segment.
func TestAssembleDeferredClassification(t *testing.T) {
	dir := skillDir(t, "echo")
	p := mcpTestPack(map[string]pack.MCPServerSpec{"echo": echoServer("echo", true)},
		[]pack.ToolSpec{
			{Name: "cli_deferred", Kind: "cli", Command: []string{"echo"}, Deferred: true},
			{Name: "mcp_deferred", Kind: "mcp", MCPServer: "echo", MCPTool: "ping", Roles: []string{"worker"}, Deferred: true},
			{Name: "mcp_eager", Kind: "mcp", MCPServer: "echo", MCPTool: "ping", Roles: []string{"planner"}},
			{Name: "mcp_locked", Kind: "mcp", MCPServer: "echo", MCPTool: "ping", Roles: []string{"worker"}},
		})
	p.Roles[0].Tools = append(p.Roles[0].Tools, "mcp_eager") // planner binds its tool directly
	pool, _ := fakeEchoPool(p, nil)
	ctx := context.Background()

	// Worker: deferred cli + deferred mcp + locked mcp.
	workerAsm := NewSessionAssembler(p, dir, RoleFor(p, "worker"), pool, testPolicy(), "", nil)
	st, err := workerAsm.Assemble(ctx, nil)
	if err != nil {
		t.Fatalf("worker assemble: %v", err)
	}
	advertised := st.DeferredNames()
	for _, name := range []string{"cli_deferred", "mcp_deferred", "mcp_locked"} {
		if !contains(advertised, name) {
			t.Errorf("worker advertised names missing %q (got %v)", name, advertised)
		}
	}
	unlocked := st.UnlockedNames()
	if contains(unlocked, "mcp_locked") {
		t.Error("locked tool seeded into the UnlockSet — skill gating defeated")
	}
	for _, name := range []string{"cli_deferred", "mcp_deferred"} {
		if !contains(unlocked, name) {
			t.Errorf("unlocked names missing %q (got %v)", name, unlocked)
		}
	}
	if st.Unlock() == nil {
		t.Error("UnlockSet must never be nil when deferred tools exist")
	}

	var opts agentcore.Options
	st.Apply(&opts)
	if len(opts.DeferredTools) != 3 {
		t.Errorf("Options.DeferredTools = %v, want the 3 advertised names", opts.DeferredTools)
	}
	if opts.UnlockSet == nil {
		t.Fatal("Options.UnlockSet nil — norma would auto-unlock every deferred tool")
	}
	for _, name := range []string{"cli_deferred", "mcp_deferred"} {
		if !opts.UnlockSet.Has(name) {
			t.Errorf("UnlockSet missing %q", name)
		}
	}
	if opts.UnlockSet.Has("mcp_locked") {
		t.Error("UnlockSet contains the locked tool before any skill invoke")
	}
	if last := opts.SystemPrompt[len(opts.SystemPrompt)-1]; !strings.Contains(last, "<available-deferred-tools>") ||
		!strings.Contains(last, "mcp_locked") {
		t.Errorf("deferred block is not the last system segment (got %q)", truncate(last, 200))
	}
	if opts.DynamicBoundary != len(opts.SystemPrompt) {
		t.Errorf("DynamicBoundary = %d, want %d (whole prompt cacheable)", opts.DynamicBoundary, len(opts.SystemPrompt))
	}
	if opts.Skills == nil {
		t.Fatal("skills registry not attached")
	}

	// Planner: the directly bound mcp tool is eager (NOT deferred) — schema
	// advertised, directly callable.
	plannerAsm := NewSessionAssembler(p, dir, RoleFor(p, "planner"), pool, testPolicy(), "", nil)
	pst, err := plannerAsm.Assemble(ctx, nil)
	if err != nil {
		t.Fatalf("planner assemble: %v", err)
	}
	if contains(pst.DeferredNames(), "mcp_eager") {
		t.Error("directly bound mcp tool classified deferred; want eager")
	}
	if !assembledHas(pst, "mcp_eager") {
		t.Error("planner assembly missing the directly bound mcp tool")
	}
	// The worker-scoped specs are invisible to the planner entirely.
	if assembledHas(pst, "mcp_locked") {
		t.Error("planner assembly contains the worker-scoped locked tool")
	}
}

// OnInvoke unlocks the skill's gated tools and returns the reveal block.
func TestAssembleOnInvokeUnlock(t *testing.T) {
	dir := skillDir(t, "echo")
	p := mcpTestPack(map[string]pack.MCPServerSpec{"echo": echoServer("echo", true)},
		[]pack.ToolSpec{{Name: "mcp_locked", Kind: "mcp", MCPServer: "echo", MCPTool: "ping", Roles: []string{"worker"}}})
	pool, _ := fakeEchoPool(p, nil)

	asm := NewSessionAssembler(p, dir, RoleFor(p, "worker"), pool, testPolicy(), "", nil)
	st, err := asm.Assemble(context.Background(), nil)
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	var opts agentcore.Options
	st.Apply(&opts)
	if opts.Skills == nil {
		t.Fatal("skills not attached")
	}
	if opts.UnlockSet == nil {
		t.Fatal("Options.UnlockSet nil — norma would auto-unlock every deferred tool")
	}
	if opts.UnlockSet.Has("mcp_locked") {
		t.Fatal("locked tool unlocked before invoke")
	}
	reg := opts.Skills
	reg.OnInvoke(skill.Skill{Name: "echo-user"})
	if !opts.UnlockSet.Has("mcp_locked") {
		t.Error("skill invoke did not unlock mcp_locked")
	}
}

// History replay: a persisted Skill tool_use row re-unlocks the invoked
// skill's tools on the next fresh session; unknown/bad rows are skipped.
func TestSeedUnlockFromHistory(t *testing.T) {
	dir := skillDir(t, "echo")
	p := mcpTestPack(map[string]pack.MCPServerSpec{"echo": echoServer("echo", true)},
		[]pack.ToolSpec{{Name: "mcp_locked", Kind: "mcp", MCPServer: "echo", MCPTool: "ping", Roles: []string{"worker"}}})
	pool, _ := fakeEchoPool(p, nil)

	asm := NewSessionAssembler(p, dir, RoleFor(p, "worker"), pool, testPolicy(), "", nil)
	st, err := asm.Assemble(context.Background(), nil)
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	if st.Unlock().Has("mcp_locked") {
		t.Fatal("locked tool pre-unlocked")
	}
	st.SeedUnlockFromHistory([]store.ActivityRow(nil)) // nil rows: no panic
	st.SeedUnlockFromHistory([]store.ActivityRow{
		{Kind: EventToolUse, Tool: "Skill", Detail: `{"name":"echo-user"}`},
		{Kind: EventToolUse, Tool: "Skill", Detail: `not json`},
		{Kind: EventToolUse, Tool: "Skill", Detail: `{"name":"no-such-skill"}`},
		{Kind: EventToolUse, Tool: "Bash", Detail: `{"name":"echo-user"}`},
		{Kind: EventToolResult, Tool: "Skill", Detail: `{"name":"echo-user"}`},
	})
	if !st.Unlock().Has("mcp_locked") {
		t.Error("history replay did not unlock mcp_locked from the Skill tool_use row")
	}
}

// --- assembly: mcps gating ---------------------------------------------------

// A server named by a visible skill's mcps is attached (its tools assemble,
// locked); a server neither bound by role.Tools nor skill-named is skipped
// even though a spec scopes it to the role.
func TestAssembleMCPSGating(t *testing.T) {
	dir := skillDir(t, "echo")
	p := mcpTestPack(map[string]pack.MCPServerSpec{
		"echo":   echoServer("echo", true),
		"lonely": echoServer("lonely", true), // declared, but no role binds it and no skill names it
	}, []pack.ToolSpec{
		{Name: "gated_tool", Kind: "mcp", MCPServer: "echo", MCPTool: "ping", Roles: []string{"worker"}},
		{Name: "unattached_tool", Kind: "mcp", MCPServer: "lonely", MCPTool: "ping", Roles: []string{"worker"}},
	})
	pool, clients := fakeEchoPool(p, nil)

	asm := NewSessionAssembler(p, dir, RoleFor(p, "worker"), pool, testPolicy(), "", nil)
	st, err := asm.Assemble(context.Background(), nil)
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	if !contains(st.DeferredNames(), "gated_tool") {
		t.Errorf("skill-gated server's tool not assembled (advertised = %v)", st.DeferredNames())
	}
	if assembledHas(st, "unattached_tool") {
		t.Error("unattached server's tool assembled; want skipped (server neither bound nor skill-named)")
	}
	if len(*clients) != 1 {
		t.Errorf("connected servers = %d, want 1 (the unattached server must never connect)", len(*clients))
	}
}

// --- collision rejection ------------------------------------------------------

// Two pack tools claiming one name is an assembly error naming the culprit;
// so is a pack tool colliding with a norma built-in. (kind:mcp final names
// flow through the same claim — a spec named like an mcp tool collides the
// same way.)
func TestAssembleCollisionRejected(t *testing.T) {
	p := mcpTestPack(nil, []pack.ToolSpec{
		{Name: "dup", Kind: "cli", Command: []string{"echo"}},
		{Name: "dup", Kind: "cli", Command: []string{"echo", "again"}},
	})
	asm := NewSessionAssembler(p, "", RoleFor(p, "worker"), nil, testPolicy(), "", nil)
	_, err := asm.Assemble(context.Background(), nil)
	if err == nil || !strings.Contains(err.Error(), "collision") || !strings.Contains(err.Error(), `"dup"`) {
		t.Fatalf("duplicate pack tool names: err = %v, want a collision naming %q", err, "dup")
	}

	p2 := mcpTestPack(nil, []pack.ToolSpec{
		{Name: "Bash", Kind: "cli", Command: []string{"echo"}}, // norma built-in name
	})
	asm2 := NewSessionAssembler(p2, "", RoleFor(p2, "worker"), nil, testPolicy(), "", nil)
	if _, err := asm2.Assemble(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "collision") {
		t.Fatalf("built-in collision: err = %v, want a collision error", err)
	}
}

// --- guard coverage -----------------------------------------------------------

// A guard deny rule on an mcp tool returns the rule's reason through the
// same permission seam cliTool uses.
func TestMCPToolGuardDeny(t *testing.T) {
	dir := skillDir(t, "echo") // the skill's mcps attaches the server for the planner
	p := mcpTestPack(map[string]pack.MCPServerSpec{"echo": echoServer("echo", true)},
		[]pack.ToolSpec{{Name: "mcp__echo__ping", Kind: "mcp", MCPServer: "echo", MCPTool: "ping", Roles: []string{"planner"}}})
	pool, _ := fakeEchoPool(p, nil)
	eval, err := guard.New(pack.GuardSpec{Rules: []pack.GuardRule{
		{Action: guard.ActionDeny, Match: pack.GuardRuleMatch{Tool: "mcp__echo__ping"}, Reason: "pings are off limits"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	pol := NewGuardPolicy(eval, AskDeny, nil, 0, nil)
	asm := NewSessionAssembler(p, dir, RoleFor(p, "planner"), pool, pol, "", nil)
	st, err := asm.Assemble(context.Background(), nil)
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	for _, tl := range st.tools {
		if tl.Name() != "mcp__echo__ping" {
			continue
		}
		d := tl.CheckPermissions(context.Background(), json.RawMessage(`{"msg":"hi"}`), permission.Context{})
		if d.Behavior != permission.Deny {
			t.Fatalf("decision = %v, want deny", d.Behavior)
		}
		if !strings.Contains(d.Message, "pings are off limits") {
			t.Errorf("deny message = %q, want the rule's reason", d.Message)
		}
		return
	}
	t.Fatal("assembled toolset has no mcp__echo__ping")
}

// --- helpers ------------------------------------------------------------------

func assembledHas(st *SessionTools, name string) bool {
	for _, tl := range st.tools {
		if tl.Name() == name {
			return true
		}
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// --- behavioral: locked call rejection + skill unlock inside a full run -------

// One full engine run with the in-process echo server (Config.MCPConnect
// injects it — no subprocess): the worker's first ExecuteExtraTool on the
// locked tool is rejected with the unlock message, the Skill invoke unlocks
// it, and the retried call reaches the remote tool ("pong: gated"). The
// pool's client is closed when the run settles.
func TestSkillGateLockedCallUnlocksInRun(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	dir := skillDir(t, "echo")
	p := mcpTestPack(map[string]pack.MCPServerSpec{"echo": echoServer("echo", true)},
		[]pack.ToolSpec{{Name: "mcp__echo__ping", Kind: "mcp", MCPServer: "echo", MCPTool: "ping", Roles: []string{"worker"}}})
	var closed atomic.Bool
	connect := func(_ context.Context, spec pack.MCPServerSpec) (MCPDialer, error) {
		return &fakeEchoClient{tools: echoInProcessTools(spec.Name), onClose: func() { closed.Store(true) }}, nil
	}

	st := storetest.New()
	task, err := st.CreateTask(ctx, "mcp-test", "ping something", "")
	if err != nil {
		t.Fatal(err)
	}
	prov := &scriptedProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{name: "add_intent", input: `{"intents":[{"summary":"ping the echo server"}]}`}}},
		{text: "Intent dispatched."},
		{tools: []fakeToolUse{{name: tool.ExecuteExtraToolName, input: `{"tool_name":"mcp__echo__ping","params":{"msg":"gated"}}`}}},
		{tools: []fakeToolUse{{name: "Skill", input: `{"name":"echo-user"}`}}},
		{tools: []fakeToolUse{{name: tool.ExecuteExtraToolName, input: `{"tool_name":"mcp__echo__ping","params":{"msg":"gated"}}`}}},
		{text: "Ping complete."},
		{text: "NOOP"},
	}}
	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Pack = p
	cfg.PackDir = dir
	cfg.MCPConnect = connect

	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalStopped {
		t.Errorf("reason = %q, want %q", res.Reason, engine.TerminalStopped)
	}

	var rejected, skillInvoked, echoed bool
	for _, r := range st.Activity() {
		switch {
		case r.Kind == EventToolResult && r.Tool == tool.ExecuteExtraToolName && strings.Contains(r.Detail, "not unlocked in this session"):
			rejected = true
		case r.Kind == EventToolUse && r.Tool == "Skill" && strings.Contains(r.Detail, "echo-user"):
			skillInvoked = true
		case r.Kind == EventToolResult && strings.Contains(r.Detail, "pong: gated"):
			echoed = true
		}
	}
	if !rejected {
		t.Error("no tool_result rejecting the locked ExecuteExtraTool call (want the unlock message)")
	}
	if !skillInvoked {
		t.Error("no Skill tool_use row for echo-user")
	}
	if !echoed {
		t.Error("no tool_result echoing the ping after the skill unlock")
	}
	if !closed.Load() {
		t.Error("run settled without closing the pool's client")
	}
}

// --- helpers ------------------------------------------------------------------

func errBoom() error { return errors.New("boom") }

// osMkdirAllWrite writes a file (slash-separated path under root), creating
// parent directories.
func osMkdirAllWrite(root, rel, content string) error {
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}
