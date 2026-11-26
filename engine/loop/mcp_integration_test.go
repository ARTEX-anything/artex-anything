package loop

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/tool"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// Integration tests over the real stdio transport: the testdata/mcp-echo
// fixture subprocess (built once per test by go build). These are the only
// tests that spawn a process; the unit matrix stays in-process.

// buildEchoFixture compiles the stdio echo server and returns the exe path.
// The fixture writes its pid to ARTEX_MCP_ECHO_PIDFILE at startup and
// removes the file on graceful exit, so the file's presence/absence is the
// orphan test's liveness signal.
func buildEchoFixture(t *testing.T) string {
	t.Helper()
	name := "mcp-echo"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	exe := filepath.Join(t.TempDir(), name)
	cmd := exec.Command("go", "build", "-o", exe, "./testdata/mcp-echo")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building mcp-echo fixture: %v\n%s", err, out)
	}
	return exe
}

// echoStdioPack builds the example pack for the fixture: the `echo` stdio
// server (with env reaching the child) and, when bound, the pack tool
// exposing its ping tool under the mcp__echo__ping name.
func echoStdioPack(t *testing.T, exe string, bindForPlanner bool) (*pack.Pack, string) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "mcp-echo.pid")
	p := mcpTestPack(map[string]pack.MCPServerSpec{
		"echo": {
			Name: "echo", Transport: pack.MCPTransportStdio,
			Command: exe,
			Env: map[string]string{
				"ARTEX_MCP_ECHO_PIDFILE":  pidFile,
				"ARTEX_MCP_ECHO_GREETING": "hello-from-env",
			},
			Enabled: true,
		},
	}, []pack.ToolSpec{
		{Name: "mcp__echo__ping", Kind: "mcp", MCPServer: "echo", MCPTool: "ping", Roles: []string{"planner"}},
	})
	if bindForPlanner {
		p.Roles[0].Tools = append(p.Roles[0].Tools, "mcp__echo__ping")
	}
	return p, pidFile
}

func waitForFile(t *testing.T, path string, want bool, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		_, err := os.Stat(path)
		if want && err == nil {
			return
		}
		if !want && os.IsNotExist(err) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("pid file %s: want exists=%v within %s", path, want, d)
}

// waitForNoFixtureProcess polls until the child that wrote pidFile is gone
// (the orphan property — a leftover file from a cleanly killed process is
// not an orphan). The file may itself already be gone (graceful exit won
// the race against the kill): that is the process being gone, too.
func waitForNoFixtureProcess(t *testing.T, pidFile string, d time.Duration) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(pidFile)
		if err != nil {
			return // file gone: graceful exit
		}
		pid, perr := strconv.Atoi(strings.TrimSpace(string(b)))
		if perr != nil {
			return // unreadable pid: nothing to probe
		}
		if !processAlive(pid) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("fixture child still alive %v after teardown (pid file %s)", d, pidFile)
}

// (a) The planner assembles mcp__echo__ping as a global (eager) tool and its
// call reaches the fixture: "pong: integration [hello-from-env]" — the env
// map demonstrably reached the stdio child. The pid file is gone once the
// run settles (pool teardown in complete).
func TestMCPStdioPlannerGlobalTool(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	exe := buildEchoFixture(t)
	p, pidFile := echoStdioPack(t, exe, true)

	st := storetest.New()
	task, err := st.CreateTask(ctx, "mcp-test", "ping over stdio", "")
	if err != nil {
		t.Fatal(err)
	}
	prov := &scriptedProvider{turns: []scriptTurn{
		{tools: []fakeToolUse{{name: "mcp__echo__ping", input: `{"msg":"integration"}`}}},
		{text: "Called the echo server."},
	}}
	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Pack = p

	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalStopped {
		t.Errorf("reason = %q, want %q", res.Reason, engine.TerminalStopped)
	}
	var called bool
	for _, r := range st.Activity() {
		if r.Kind == EventToolResult && r.Tool == "mcp__echo__ping" &&
			strings.Contains(r.Detail, "pong: integration [hello-from-env]") {
			called = true
		}
	}
	if !called {
		rows := ""
		for _, r := range st.Activity() {
			rows += fmt.Sprintf("\n%s %s %s", r.Kind, r.Tool, truncate(r.Detail, 160))
		}
		t.Fatalf("no mcp__echo__ping tool_result echoing pong; rows:%s", rows)
	}
	waitForNoFixtureProcess(t, pidFile, 15*time.Second)
}

// (b) The worker's only path to the echo server is the echo-user skill: the
// tool is advertised (deferred block) but LOCKED — ExecuteExtraTool rejects
// the first call with the unlock message, the Skill invoke unlocks, and the
// retry reaches the fixture.
func TestMCPStdioWorkerSkillGateLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	exe := buildEchoFixture(t)
	pidFile := filepath.Join(t.TempDir(), "mcp-echo.pid")
	packDir := t.TempDir()
	if err := osMkdirAllWrite(packDir, "skills/echo-user/SKILL.md",
		"---\nname: echo-user\ndescription: Pings the echo server when the task asks for a ping.\nmcps:\n  - echo\n---\nInvoke ping and report the reply."); err != nil {
		t.Fatal(err)
	}
	p := mcpTestPack(map[string]pack.MCPServerSpec{
		"echo": {
			Name: "echo", Transport: pack.MCPTransportStdio,
			Command: exe,
			Env: map[string]string{
				"ARTEX_MCP_ECHO_PIDFILE":  pidFile,
				"ARTEX_MCP_ECHO_GREETING": "hello-from-env",
			},
			Enabled: true,
		},
	}, []pack.ToolSpec{
		{Name: "mcp__echo__ping", Kind: "mcp", MCPServer: "echo", MCPTool: "ping", Roles: []string{"worker"}},
	})

	st := storetest.New()
	task, err := st.CreateTask(ctx, "mcp-test", "ping through a skill", "")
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
	cfg.PackDir = packDir

	if _, err := Run(ctx, cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}

	var rejected, skillInvoked, echoed bool
	for _, r := range st.Activity() {
		switch {
		case r.Kind == EventToolResult && r.Tool == tool.ExecuteExtraToolName && strings.Contains(r.Detail, "not unlocked in this session"):
			rejected = true
		case r.Kind == EventToolUse && r.Tool == "Skill" && strings.Contains(r.Detail, "echo-user"):
			skillInvoked = true
		case r.Kind == EventToolResult && strings.Contains(r.Detail, "pong: gated [hello-from-env]"):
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
	waitForNoFixtureProcess(t, pidFile, 15*time.Second)
}

// parkedProvider parks the first model call until released — the abort test
// holds the run mid-flight while the test cancels it.
type parkedProvider struct {
	inner   llm.Provider
	started chan struct{}
	gate    chan struct{}
	once    sync.Once
}

func (p *parkedProvider) park(ctx context.Context) {
	p.once.Do(func() { close(p.started) })
	select {
	case <-p.gate:
	case <-ctx.Done():
	}
}

func (p *parkedProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.park(ctx)
		if err := ctx.Err(); err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		for ev, err := range p.inner.Stream(ctx, req) {
			if !yield(ev, err) {
				return
			}
		}
	}
}

func (p *parkedProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.park(ctx)
	return p.inner.Complete(ctx, req)
}

// (c) Run abort tears down the pool: a run cancelled mid-flight (planner
// parked on its first model call, the fixture long since connected) kills
// the stdio child — the pid file is removed within seconds of Run returning.
func TestMCPStdioAbortKillsStdioChild(t *testing.T) {
	exe := buildEchoFixture(t)
	p, pidFile := echoStdioPack(t, exe, true)

	runCtx, cancel := context.WithCancelCause(context.Background())
	st := storetest.New()
	task, err := st.CreateTask(runCtx, "mcp-test", "abort me", "")
	if err != nil {
		t.Fatal(err)
	}
	prov := &parkedProvider{
		inner:   &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}},
		started: make(chan struct{}),
		gate:    make(chan struct{}),
	}
	cfg := runConfig(st, prov, task.ID, 3600)
	cfg.Pack = p

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = Run(runCtx, cfg) // a cancel cause settles as a normal stop (err nil by contract)
	}()

	// The provider is only reached AFTER session assembly, so the pool has
	// connected the fixture and the child has written its pid file.
	select {
	case <-prov.started:
	case <-time.After(30 * time.Second):
		t.Fatal("planner never reached its first model call")
	}
	waitForFile(t, pidFile, true, 10*time.Second)

	cancel(errors.New("canceled by test"))
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	waitForNoFixtureProcess(t, pidFile, 15*time.Second) // child reaped: no orphan
}
