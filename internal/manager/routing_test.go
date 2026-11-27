package manager

// routing_test.go: manager-level worker-model routing (Item: role-level
// model routing). The manager builds the base provider and wraps it in
// loop.RoleRouter when a worker model resolves (pack roles[].model, else
// ARTEX_WORKER_MODEL; pack wins). These tests prove the WIRING end to end:
// worker-role calls reach the per-model provider, planner calls the base,
// and usage rows name the model that actually served them.

import (
	"context"
	"encoding/json"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
)

// routingPackFixture writes a pack bundle whose planner can dispatch intents
// and whose worker role declares (or not) a model override.
func routingPackFixture(t *testing.T, packsDir, name, workerModel string) {
	t.Helper()
	dir := filepath.Join(packsDir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	modelLine := ""
	if workerModel != "" {
		modelLine = "\n    model: " + workerModel
	}
	yaml := `apiVersion: artex-anything.dev/v1alpha1
name: ` + name + `
version: 0.0.1
description: routing test pack
domain:
  entities:
    - name: item
      dedupKey: [name]
roles:
  - key: planner
    kind: planner
    maxTurns: 6
    tools: [graph_overview, add_intent, prove_goal]
  - key: worker
    kind: worker
    maxTurns: 6` + modelLine + `
    tools: [record_fact]
  - key: main
    kind: main
`
	if err := os.WriteFile(filepath.Join(dir, "pack.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
}

// roleRecordingProvider counts calls and stamps a fixed usage signature,
// then delegates to the scripted provider — so the test can assert both
// WHO was served (call counts) and WHAT the usage ledger attributed
// (per-row models).
type roleRecordingProvider struct {
	inner *scriptProvider

	mu    sync.Mutex
	calls int
}

func (p *roleRecordingProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.mu.Lock()
		p.calls++
		p.mu.Unlock()
		inner := p.inner.Stream(ctx, req)
		for ev, err := range inner {
			switch ev.Type {
			case llm.SEMessageStart:
				ev.Usage = llm.Usage{InputTokens: 100, CacheReadTokens: 3}
			case llm.SEMessageDelta:
				ev.Usage = llm.Usage{OutputTokens: 10}
			}
			if !yield(ev, err) {
				return
			}
		}
	}
}

func (p *roleRecordingProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	msg, stop, _, err := p.inner.Complete(ctx, req)
	return msg, stop, llm.Usage{InputTokens: 100, OutputTokens: 10, CacheReadTokens: 3}, err
}

func (p *roleRecordingProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// usageRowModels parses every usage row's (worker, model) pair.
func usageRowModels(t *testing.T, ctx context.Context, st store.GraphStore, taskID int64) map[string]string {
	t.Helper()
	rows, err := st.TailActivity(ctx, taskID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, r := range rows {
		if r.Kind != "usage" {
			continue
		}
		var d struct {
			Model string `json:"model"`
		}
		if err := json.Unmarshal([]byte(r.Detail), &d); err != nil {
			t.Fatalf("usage row %d: %v", r.ID, err)
		}
		out[r.Worker] = d.Model
	}
	return out
}

// TestManagerWorkerModelRouting: the pack declares a cheaper worker model —
// worker-role calls are dispatched to the per-model provider, planner calls
// stay on the base, and the usage ledger attributes the worker rows to the
// worker model. The pack value also wins over the environment.
func TestManagerWorkerModelRouting(t *testing.T) {
	t.Setenv("ARTEX_WORKER_MODEL", "env-worker-model")

	ctx := context.Background()
	packsDir := t.TempDir()
	routingPackFixture(t, packsDir, "routing-pack", "cheap-pack-model")
	st := storetest.New()

	base := &roleRecordingProvider{inner: &scriptProvider{turns: []scriptTurn{
		{tool: "add_intent", input: `{"intents":[{"summary":"do the routed thing"}]}`},
		{text: "NOOP"},
	}}}
	workerSide := &roleRecordingProvider{inner: &scriptProvider{turns: []scriptTurn{
		{text: "Work complete."},
	}}}
	var factoryModels []string
	m, done := newTestManager(t, Options{
		PacksDir: packsDir,
		Model:    "host-model",
		OpenStore: func(string) (store.GraphStore, error) {
			return st, nil
		},
		NewProvider: func() (llm.Provider, error) { return base, nil },
		ProviderForModel: func(model string) (llm.Provider, error) {
			factoryModels = append(factoryModels, model)
			return workerSide, nil
		},
	}, nil)
	defer done()

	id, err := m.StartTask("routing-pack", "route the cheap model", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, func() bool { return workerSide.callCount() > 0 })
	if _, err := m.CancelTask(id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, func() bool { return m.RunOf(id) == nil })

	if workerSide.callCount() == 0 {
		t.Fatal("the worker model provider never served a call")
	}
	if base.callCount() == 0 {
		t.Fatal("the base provider never served a call")
	}
	// Pack value wins over env: the factory saw the pack model only.
	for _, model := range factoryModels {
		if model != "cheap-pack-model" {
			t.Errorf("factory built a provider for %q, want cheap-pack-model (pack value wins)", model)
		}
	}

	// Usage attribution: worker rows name the worker model, planner rows the
	// host model.
	models := usageRowModels(t, ctx, st, id)
	if models["planner"] != "host-model" {
		t.Errorf("planner usage row model = %q, want host-model", models["planner"])
	}
	for worker, model := range models {
		if strings.HasPrefix(worker, "worker-") && model != "cheap-pack-model" {
			t.Errorf("worker usage row (%s) model = %q, want cheap-pack-model", worker, model)
		}
	}
}

// TestManagerWorkerModelEnvOverride: a pack that declares NO model is routed
// by ARTEX_WORKER_MODEL — deployments reroute without editing packs.
func TestManagerWorkerModelEnvOverride(t *testing.T) {
	t.Setenv("ARTEX_WORKER_MODEL", "env-worker-model")

	ctx := context.Background()
	packsDir := t.TempDir()
	routingPackFixture(t, packsDir, "env-pack", "")
	st := storetest.New()

	base := &roleRecordingProvider{inner: &scriptProvider{turns: []scriptTurn{
		{tool: "add_intent", input: `{"intents":[{"summary":"do the env-routed thing"}]}`},
		{text: "NOOP"},
	}}}
	workerSide := &roleRecordingProvider{inner: &scriptProvider{turns: []scriptTurn{{text: "Work complete."}}}}
	m, done := newTestManager(t, Options{
		PacksDir: packsDir,
		Model:    "host-model",
		OpenStore: func(string) (store.GraphStore, error) {
			return st, nil
		},
		NewProvider: func() (llm.Provider, error) { return base, nil },
		ProviderForModel: func(string) (llm.Provider, error) {
			return workerSide, nil
		},
	}, nil)
	defer done()

	id, err := m.StartTask("env-pack", "route via env", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 15*time.Second, func() bool { return workerSide.callCount() > 0 })
	_, _ = m.CancelTask(id)
	waitFor(t, 15*time.Second, func() bool { return m.RunOf(id) == nil })

	models := usageRowModels(t, ctx, st, id)
	sawWorkerModel := false
	for worker, model := range models {
		if strings.HasPrefix(worker, "worker-") {
			if model != "env-worker-model" {
				t.Errorf("worker usage row (%s) model = %q, want env-worker-model", worker, model)
			}
			sawWorkerModel = true
		}
	}
	if !sawWorkerModel || workerSide.callCount() == 0 {
		t.Fatalf("env override did not route worker calls (worker rows: %v)", models)
	}
}
