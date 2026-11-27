package loop

// routing_test.go: role-level model routing (pack roles[].model /
// ARTEX_WORKER_MODEL). llm.CompletionRequest carries no model field, so the
// router's correctness is proven by WHICH provider instance served each
// call — a scripted worker provider must see the worker-role calls, the
// base provider the planner/judge ones, and usage rows must name the model
// that actually served them.

import (
	"context"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// spyProvider records the session role of every call (the ctx tag, which is
// exactly what the router dispatches on) and serves a minimal end_turn
// stream / complete.
type spyProvider struct {
	mu    sync.Mutex
	roles []string
	calls int
}

func (p *spyProvider) record(role string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.roles = append(p.roles, role)
	p.calls++
}

func (p *spyProvider) snapshot() (roles []string, calls int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.roles...), p.calls
}

func (p *spyProvider) Stream(ctx context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.record(RoleFromContext(ctx))
		yield(llm.StreamEvent{Type: llm.SEMessageStart}, nil)
		yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "ok"}, nil)
		yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: "end_turn"}, nil)
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (p *spyProvider) Complete(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.record(RoleFromContext(ctx))
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("ok")}},
		"end_turn", llm.Usage{}, nil
}

// workerRolePack returns the test pack with the worker role's model set.
func workerRolePack(model string) *pack.Pack {
	p := testPack()
	for i := range p.Roles {
		if p.Roles[i].Kind == "worker" {
			p.Roles[i].Model = model
		}
	}
	return p
}

// WorkerModel precedence (documented contract): pack worker role model >
// ARTEX_WORKER_MODEL > "" (host model). Other roles' models are ignored.
func TestWorkerModelPrecedence(t *testing.T) {
	t.Setenv(EnvWorkerModel, "env-model")

	packWins := workerRolePack("pack-model")
	if got := WorkerModel(packWins); got != "pack-model" {
		t.Errorf("WorkerModel = %q, want pack-model (pack value wins)", got)
	}

	envApplies := testPack()
	if got := WorkerModel(envApplies); got != "env-model" {
		t.Errorf("WorkerModel = %q, want env-model (env fallback)", got)
	}

	// A planner-role model must not leak into the worker resolution.
	plannerModel := testPack()
	for i := range plannerModel.Roles {
		if plannerModel.Roles[i].Kind == "planner" {
			plannerModel.Roles[i].Model = "planner-model"
		}
	}
	if got := WorkerModel(plannerModel); got != "env-model" {
		t.Errorf("WorkerModel = %q, want env-model (planner role model ignored)", got)
	}

	t.Setenv(EnvWorkerModel, "")
	if got := WorkerModel(testPack()); got != "" {
		t.Errorf("WorkerModel = %q, want empty (no override anywhere)", got)
	}
}

// The router dispatches by the context's session role: worker roles
// (worker-N and the detached-chat role) to the worker model's provider,
// everything else to the base. The factory must receive the worker model.
func TestRoleRouterDispatchesByRole(t *testing.T) {
	base, worker := &spyProvider{}, &spyProvider{}
	var factoryModel string
	router := NewRoleRouter(base, "cheap-model", func(model string) (llm.Provider, error) {
		factoryModel = model
		return worker, nil
	})

	ctx := context.Background()
	for _, role := range []string{"worker-0", "worker-3", "chat", "worker"} {
		if _, _, _, err := router.Complete(WithRole(ctx, role), llm.CompletionRequest{}); err != nil {
			t.Fatalf("Complete as %s: %v", role, err)
		}
	}
	for _, role := range []string{"planner", "judge", ""} {
		for _, err := range router.Stream(WithRole(ctx, role), llm.CompletionRequest{}) {
			if err != nil {
				t.Fatalf("Stream as %q: %v", role, err)
			}
		}
	}

	wr, wc := worker.snapshot()
	if wc != 4 || factoryModel != "cheap-model" {
		t.Fatalf("worker provider calls = %d (factory model %q), want 4 calls for cheap-model", wc, factoryModel)
	}
	for _, role := range wr {
		if !isWorkerRole(role) {
			t.Errorf("worker provider served role %q", role)
		}
	}
	br, bc := base.snapshot()
	if bc != 3 {
		t.Fatalf("base provider calls = %d, want 3 (planner, judge, untagged)", bc)
	}
	for _, role := range br {
		if isWorkerRole(role) {
			t.Errorf("base provider served worker role %q", role)
		}
	}
}

// A worker provider that fails to build degrades to the base provider
// permanently (a broken override must cost money, never kill the pool).
func TestRoleRouterFactoryFailureFallsBackToBase(t *testing.T) {
	base := &spyProvider{}
	builds := 0
	router := NewRoleRouter(base, "cheap-model", func(string) (llm.Provider, error) {
		builds++
		return nil, context.DeadlineExceeded
	})
	ctx := WithRole(context.Background(), "worker-0")
	for i := 0; i < 2; i++ {
		if _, _, _, err := router.Complete(ctx, llm.CompletionRequest{}); err != nil {
			t.Fatalf("Complete %d: %v", i, err)
		}
	}
	if builds != 1 {
		t.Errorf("factory invoked %d times, want 1 (failure memoized)", builds)
	}
	if _, calls := base.snapshot(); calls != 2 {
		t.Errorf("base served %d calls, want 2 (fallback)", calls)
	}
}

// End-to-end through Run: worker-role calls land on the worker provider,
// planner calls on the base, and the usage rows attribute each call to the
// model that actually served it (worker rows name the worker model, planner
// rows the host model — role-side attribution, documented in routing.go).
func TestRunRoutesWorkerCallsAndAttributesUsage(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "route the cheap model", "")
	if err != nil {
		t.Fatal(err)
	}
	seedIntent(t, ctx, st, task.ID, "work on the cheap model")

	const hostModel, workerModel = "host-model", "cheap-worker-model"
	plannerScript := &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}}
	workerScript := &scriptedProvider{turns: []scriptTurn{{text: "Work complete."}}}
	// Stamp per-role usage (planner 100/10, worker 2000/20, cache 3) so the
	// rows carry attributable counts.
	base := &roleUsageProvider{inner: plannerScript}
	workerSide := &roleUsageProvider{inner: workerScript}
	var factoryModel string
	router := NewRoleRouter(base, workerModel, func(model string) (llm.Provider, error) {
		factoryModel = model
		return workerSide, nil
	})

	cfg := runConfig(st, router, task.ID, 3600)
	cfg.Pack = workerRolePack(workerModel)
	cfg.Model = hostModel

	res, err := Run(ctx, cfg)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Reason != engine.TerminalStopped {
		t.Errorf("reason = %q, want %q", res.Reason, engine.TerminalStopped)
	}
	if factoryModel != workerModel {
		t.Errorf("factory model = %q, want %q", factoryModel, workerModel)
	}
	if workerScript.callCount() == 0 {
		t.Fatal("the worker provider never served a call")
	}
	if plannerScript.callCount() == 0 {
		t.Fatal("the base provider never served a planner call")
	}

	// Usage attribution: every worker row names the worker model, every
	// planner row the host model.
	for _, u := range usageRowsOf(t, ctx, st, task.ID) {
		want := hostModel
		if strings.HasPrefix(u.row.Worker, "worker-") {
			want = workerModel
		}
		if u.model != want {
			t.Errorf("usage row %d (role %q) model = %q, want %q", u.row.ID, u.row.Worker, u.model, want)
		}
		if !u.reported {
			t.Errorf("usage row %d (role %q) input unreported; the stamped provider reports input", u.row.ID, u.row.Worker)
		}
	}

	// Per-role splits in UsageTotals: worker-0 spent its signature.
	totals, err := st.UsageTotals(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	split, ok := totals.ByWorkerSplit["worker-0"]
	if !ok {
		t.Fatalf("no ByWorkerSplit entry for worker-0: %+v", totals.ByWorkerSplit)
	}
	if split.Input != 2000 || split.Output != 20 || split.CacheRead != 3 {
		t.Errorf("worker-0 split = %+v, want in=2000 out=20 cache=3", split)
	}
	if totals.InputUnreported != 0 {
		t.Errorf("InputUnreported = %d, want 0", totals.InputUnreported)
	}
}
