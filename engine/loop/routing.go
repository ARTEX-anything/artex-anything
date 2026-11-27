// routing.go: role-level model routing. llm.CompletionRequest carries no
// model and the Provider interface exposes none — a provider's model is
// baked into its config at construction (norma llm.NewProvider). Role
// routing therefore cannot rewrite the request; it dispatches each call to
// a per-model provider instance based on the session role the loop tags
// into every call's context (WithRole — the same key usage attribution
// reads).
//
// The wrapper is built by the manager (launchRun) when a worker model is
// resolved — pack roles[].model, else ARTEX_WORKER_MODEL — so loop.Config
// gains no field. Usage attribution mirrors the same resolution
// (WithUsageTrackingRoles): a worker-role usage row names the model that
// actually served it.
package loop

import (
	"context"
	"iter"
	"os"
	"strings"
	"sync"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/pack"
)

// EnvWorkerModel names the environment variable that routes worker-role
// calls to a model without editing the pack. Precedence (documented in
// docs/design/01-pack-spec.md and on RoleSpec.Model): the pack's worker
// role model wins when set; this env var applies next; the host default
// model last. (engine.ProviderFromEnv plays the same role for the host
// model via ARTEX_MODEL.)
const EnvWorkerModel = "ARTEX_WORKER_MODEL"

// WorkerModel resolves the worker-role model override for a pack:
// the worker RoleSpec.Model when set, else ARTEX_WORKER_MODEL, else ""
// (no override — everything stays on the host model). The single source
// both the manager's router decision and the loop's usage attribution
// consult, so the two can never disagree.
func WorkerModel(p *pack.Pack) string {
	if p != nil {
		if r := RoleFor(p, "worker"); r.Model != "" {
			return r.Model
		}
	}
	return strings.TrimSpace(os.Getenv(EnvWorkerModel))
}

// isWorkerRole reports whether a session role names a worker session:
// pool workers ("worker-N"), the bare "worker" key, and detached chat runs
// (Control.SendMessage → runIntent with role "chat") — every role that
// executes a single intent mandate.
func isWorkerRole(role string) bool {
	return role == "worker" || role == "chat" || strings.HasPrefix(role, "worker-")
}

// RoleRouter dispatches each provider call to a per-model provider: calls
// whose context carries a worker session role go to the worker model's
// provider (built lazily via forModel), everything else — planner, judge,
// main — to the base provider. forModel nil defaults to
// engine.ProviderFromEnv semantics via the caller (the manager passes its
// injectable factory; tests pass scripted providers).
//
// A provider that fails to build is remembered and the call falls back to
// the base provider: a broken worker-model override degrades to the
// default model (cost regression, never a dead worker pool).
type RoleRouter struct {
	base        llm.Provider
	workerModel string
	forModel    func(model string) (llm.Provider, error)

	mu       sync.Mutex
	worker   llm.Provider // nil until first worker-role call
	buildErr bool         // a failed build falls back to base permanently
}

// NewRoleRouter wraps base so worker-role calls run on workerModel.
func NewRoleRouter(base llm.Provider, workerModel string, forModel func(model string) (llm.Provider, error)) *RoleRouter {
	return &RoleRouter{base: base, workerModel: workerModel, forModel: forModel}
}

// pick resolves the provider for one call's context.
func (r *RoleRouter) pick(ctx context.Context) llm.Provider {
	if r.workerModel == "" || !isWorkerRole(RoleFromContext(ctx)) {
		return r.base
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.worker != nil {
		return r.worker
	}
	if r.buildErr {
		return r.base
	}
	factory := r.forModel
	if factory == nil {
		factory = defaultProviderForModel
	}
	p, err := factory(r.workerModel)
	if err != nil {
		r.buildErr = true // logged where the router was wired (manager); degrade here
		return r.base
	}
	r.worker = p
	return p
}

func (r *RoleRouter) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return r.pick(ctx).Complete(ctx, req)
}

func (r *RoleRouter) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return r.pick(ctx).Stream(ctx, req)
}

// defaultProviderForModel builds a provider for a non-host model from the
// environment, exactly like the host provider was built.
func defaultProviderForModel(model string) (llm.Provider, error) {
	return engine.ProviderFromEnv(model)
}
