package server

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/internal/manager"
	"github.com/artex-anything/artex-anything/internal/sideq"
)

// --- fixtures -----------------------------------------------------------------

// packFixtureYAML is the minimal pack the server tests run against; extra
// appends pack fragments (guard rules, tuning).
func packFixtureYAML(name, extra string) string {
	return `apiVersion: artex-anything.dev/v1alpha1
name: ` + name + `
version: 0.0.1
description: server test pack
domain:
  entities:
    - name: item
      label: Item
      description: one item
      dedupKey: [name]
roles:
  - key: planner
    kind: planner
    prompt: prompts/planner.md
    maxTurns: 6
    tools: [graph_overview, set_goals, add_intent, prove_goal, node_detail]
  - key: worker
    kind: worker
    prompt: prompts/worker.md
    maxTurns: 6
    tools: [record_fact, insert_entities, report_finding, node_detail]
  - key: main
    kind: main
    prompt: prompts/main.md
` + extra
}

// testUI is the fake SPA the mux-order tests resolve against (the real
// embedded UI does not exist yet — the order is what matters).
func testUI() http.Handler {
	fsys := fstest.MapFS{
		"index.html":            {Data: []byte("<html>spa-root</html>")},
		"favicon.ico":           {Data: []byte("icon")},
		"_next/static/chunk.js": {Data: []byte("js")},
		"chat/index.html":       {Data: []byte("<html>spa-chat-route</html>")},
		"about.html":            {Data: []byte("<html>about</html>")},
	}
	return newUIHandler(fsys)
}

// serverFixture is one booted test server.
type serverFixture struct {
	t        *testing.T
	handler  http.Handler
	srv      *Server
	token    string
	packsDir string
	dataDir  string
	stores   map[string]store.GraphStore
}

// fixtureOpts customizes newTestServer.
type fixtureOpts struct {
	provider    llm.Provider
	packYAML    string // replaces the default pack.yaml body
	packDirName string // bundle directory name (default "dev")
	packName    string // pack.yaml `name` (default = the directory name)
	concurrency int    // manager cap override (0 = default)
	// sideAnswer overrides the side-question answer seam (nil → the default
	// LLM answer over the fixture provider); sideCap overrides the
	// process-wide running side-question cap (0 → the sideq default).
	sideAnswer func(ctx context.Context, snap sideq.Snapshot, question string) (string, error)
	sideCap    int
}

// newTestServer boots a server fixture with auth initialized and a fake SPA
// UI. Stores are in-memory fakes (no network, no disk DBs).
func newTestServer(t *testing.T, opts fixtureOpts) *serverFixture {
	t.Helper()
	dataDir := t.TempDir()
	packsDir := t.TempDir()
	dirName := opts.packDirName
	if dirName == "" {
		dirName = "dev"
	}
	packName := opts.packName
	if packName == "" {
		packName = dirName
	}
	packBody := opts.packYAML
	if packBody == "" {
		packBody = packFixtureYAML(packName, "")
	}
	if err := os.MkdirAll(filepath.Join(packsDir, dirName), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(packsDir, dirName, "pack.yaml"), []byte(packBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(packsDir, dirName, "prompts"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"planner", "worker", "main"} {
		body := "You are the " + role + " of the dev test pack."
		if err := os.WriteFile(filepath.Join(packsDir, dirName, "prompts", role+".md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	stores := map[string]store.GraphStore{packName: storetest.New()}
	mgr, err := manager.New(manager.Options{
		PacksDir:    packsDir,
		DataDir:     dataDir,
		Model:       "test-model",
		Concurrency: opts.concurrency,
		WorkDir:     t.TempDir(),
		NewProvider: func() (llm.Provider, error) {
			if opts.provider != nil {
				return opts.provider, nil
			}
			return &scriptProvider{turns: []scriptTurn{{text: "NOOP"}}}, nil
		},
		OpenStore: func(name string) (store.GraphStore, error) {
			st, ok := stores[name]
			if !ok {
				return nil, fmt.Errorf("no fixture store for pack %s", name)
			}
			return st, nil
		},
		Logf: func(f string, a ...any) { t.Logf("[mgr] "+f, a...) },
	})
	if err != nil {
		t.Fatal(err)
	}
	deps := Deps{
		Manager:     mgr,
		DataDir:     dataDir,
		PacksDir:    packsDir,
		Addr:        "127.0.0.1:0",
		Model:       "test-model",
		WorkDir:     t.TempDir(),
		Concurrency: opts.concurrency,
		NewProvider: func() (llm.Provider, error) {
			if opts.provider != nil {
				return opts.provider, nil
			}
			return &scriptProvider{turns: []scriptTurn{{text: "NOOP"}}}, nil
		},
		UIHandler: testUI(),
		SideAnswer: func(ctx context.Context, snap sideq.Snapshot, question string) (string, error) {
			if opts.sideAnswer != nil {
				return opts.sideAnswer(ctx, snap, question)
			}
			// The default fixture answer over the scripted provider would be a
			// full session; tests that exercise the answer path inject a fake,
			// so a missing injection here is a programming error in the test.
			return "", fmt.Errorf("sideq: no fake answer injected for the test")
		},
		SideQuestionCap: opts.sideCap,
		Logf:            func(f string, a ...any) { t.Logf("[srv] "+f, a...) },
	}
	h, srv, herr := Handler(deps)
	if herr != nil {
		t.Fatal(herr)
	}
	// Handler opens the app database (<DataDir>/app.db); release the handle
	// before t.TempDir cleanup (Windows: an open sqlite file blocks RemoveAll).
	t.Cleanup(func() { _ = srv.appdb.Close() })
	f := &serverFixture{
		t: t, handler: h, srv: srv,
		packsDir: packsDir, dataDir: dataDir, stores: stores,
	}

	// First-run init; capture the token.
	res := f.do("POST", "/api/auth/init", `{"password":"test-password-1"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("auth init: %d %s", res.Code, res.Body.String())
	}
	var out struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || out.Token == "" {
		t.Fatalf("auth init token: %v %q", err, res.Body.String())
	}
	f.token = out.Token
	return f
}

// do issues an authenticated JSON request through the handler.
func (f *serverFixture) do(method, path, body string) *httptest.ResponseRecorder {
	return f.doRaw(method, path, body, map[string]string{
		"Authorization": "Bearer " + f.token,
		"Cookie":        cookieName + "=" + f.token,
	})
}

// doRaw issues a request with explicit headers (no auth injection).
func (f *serverFixture) doRaw(method, path, body string, headers map[string]string) *httptest.ResponseRecorder {
	f.t.Helper()
	var reader *strings.Reader
	if body == "" {
		reader = strings.NewReader("")
	} else {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	return rec
}

// startTask creates a task through the API and returns its id.
func (f *serverFixture) startTask(goal string) int64 {
	f.t.Helper()
	res := f.do("POST", "/api/tasks", fmt.Sprintf(`{"pack":"dev","goal":%q,"description":"server test"}`, goal))
	if res.Code != http.StatusOK {
		f.t.Fatalf("task create: %d %s", res.Code, res.Body.String())
	}
	var out struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || out.ID == 0 {
		f.t.Fatalf("task id: %v %q", err, res.Body.String())
	}
	return out.ID
}

// waitFor polls cond until it holds or the timeout expires.
func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", d)
}

// waitForNoFail is waitFor without the fatal (polling helpers).
func waitForNoFail(d time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(25 * time.Millisecond)
	}
	return false
}

// --- scripted provider (engine/loop test pattern) -------------------------------

type scriptTurn struct {
	text  string
	tool  string
	input string
}

type scriptProvider struct {
	mu    sync.Mutex
	turns []scriptTurn
	i     int
	calls int
}

func (p *scriptProvider) next() scriptTurn {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if len(p.turns) == 0 {
		return scriptTurn{text: "NOOP"}
	}
	if p.i >= len(p.turns) {
		return p.turns[len(p.turns)-1]
	}
	t := p.turns[p.i]
	p.i++
	return t
}

func (p *scriptProvider) Stream(_ context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		t := p.next()
		if t.tool != "" {
			id := fmt.Sprintf("toolu_%d", time.Now().UnixNano())
			if !yield(llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: id, ToolName: t.tool}, nil) {
				return
			}
			if !yield(llm.StreamEvent{Type: llm.SEToolInputJSON, Text: t.input}, nil) {
				return
			}
		}
		if t.text != "" {
			if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: t.text}, nil) {
				return
			}
		}
		stop := "end_turn"
		if t.tool != "" {
			stop = "tool_use"
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stop}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (p *scriptProvider) Complete(_ context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	t := p.next()
	var blocks []llm.ContentBlock
	if t.tool != "" {
		blocks = append(blocks, llm.ContentBlock{
			Type: llm.BlockToolUse, ID: fmt.Sprintf("toolu_%d", time.Now().UnixNano()),
			Name: t.tool, Input: json.RawMessage(t.input),
		})
	}
	if t.text != "" {
		blocks = append(blocks, llm.TextBlock(t.text))
	}
	stop := "end_turn"
	if t.tool != "" {
		stop = "tool_use"
	}
	return llm.Message{Role: llm.RoleAssistant, Content: blocks}, stop, llm.Usage{}, nil
}

// blockingProvider gates the first model call (concurrency/cancel paths).
type blockingProvider struct {
	release chan struct{}
	once    sync.Once
}

func (p *blockingProvider) Stream(ctx context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.wait(ctx)
		yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "released"}, nil)
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (p *blockingProvider) Complete(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.wait(ctx)
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("released")}}, "end_turn", llm.Usage{}, nil
}

func (p *blockingProvider) wait(ctx context.Context) {
	select {
	case <-p.release:
	case <-ctx.Done():
	}
}

func (p *blockingProvider) Release() { p.once.Do(func() { close(p.release) }) }

// decodeInto unmarshals a response body.
func decodeInto(t *testing.T, res *httptest.ResponseRecorder, dst any) {
	t.Helper()
	if err := json.Unmarshal(res.Body.Bytes(), dst); err != nil {
		t.Fatalf("decoding %s: %v", res.Body.String(), err)
	}
}
