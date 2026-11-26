// Package provers implements the builtin goal provers declared in a domain
// pack (pack.ProverSpec) and exposes a registry that resolves them by name.
//
// The package-level Prover interface matches graphtools.ProverRunner's method
// set exactly (Run(ctx, taskID, goal, evidence) (bool, string, error)) plus
// Spec() pack.ProverSpec. Go interfaces are structural, so the concrete types
// below satisfy both engine/provers.Prover and graphtools.ProverRunner with no
// wrapper; the Registry is handed to graphtools.Deps.Provers for autoProve.
//
// Builtin kinds (pack.ProverSpec.Kind):
//
//	command     — run a command, pass on exit 0 (passWhen: exitZero)
//	test-parser — run a command and parse structured test output
//	              (format: go-test-json | junit; "jest" is parsed as junit,
//	              see testparser.go)
//	judge       — rubric-driven LLM verifier for fuzzy goals (judge.go):
//	              requires a provider (WithProvider) and a rubric file
//	              (spec.Rubric, resolved against WithPackDir)
//	manual | scheduled | custom — not builtins; New returns an error
//	              (custom resolves via Registry.Register)
//
// Design references: docs/design/00-domainpack.md §3 (Prover) and D8;
// verdict discipline follows ARTEX agent/retester.go: a run that could not
// actually exercise the check is inconclusive/error, never silently pass.
package provers

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/pack"
)

// DefaultVerifyTimeout bounds a single prover run when no WithTimeout option
// (or VerifyRequest.Timeout) is supplied.
const DefaultVerifyTimeout = 5 * time.Minute

// summaryTailBytes is how much captured stdout/stderr is kept in a verdict
// summary (last 4KB, so the failure reason — usually at the end — survives).
const summaryTailBytes = 4 * 1024

// waitDelayAfterKill bounds how long Wait may keep waiting on output pipes
// held by grandchild processes after the deadline kill.
const waitDelayAfterKill = 3 * time.Second

// Prover verifies a goal against evidence. Identical shape to
// graphtools.ProverRunner plus Spec(); one concrete type satisfies both.
type Prover interface {
	// Spec returns the pack declaration this instance was built from.
	Spec() pack.ProverSpec
	// Run executes the acceptance check. The boolean is the verdict
	// (true only for pack.VerdictPass); the string is the planner-readable
	// verdict summary; the error is reserved for infrastructure failures
	// (prover could not start at all), not for a failed check.
	Run(ctx context.Context, taskID int64, goal engine.Node, evidence []engine.Node) (bool, string, error)
}

// config carries per-registry / per-prover construction options.
type config struct {
	timeout      time.Duration
	artifactsDir string
	provider     llm.Provider // judge kind: the LLM backend (WithProvider)
	packDir      string       // rubric path resolution root (WithPackDir)
	model        string       // judge model override (WithModel)
	// providerForModel builds a dedicated provider for a prover-declared
	// model (WithProviderForModel; judge kind only, see newJudgeProver).
	providerForModel func(model string) (llm.Provider, error)
}

// Option configures a Prover or a whole Registry.
type Option func(*config)

// WithTimeout sets the per-run timeout for provers built from these specs
// (command, test-parser and judge kinds). Default: DefaultVerifyTimeout.
func WithTimeout(d time.Duration) Option {
	return func(c *config) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// WithArtifactsDir sets the directory provers may spill artifacts into; it is
// exported to prover child processes as ARTIFACTS_DIR.
func WithArtifactsDir(dir string) Option {
	return func(c *config) { c.artifactsDir = dir }
}

// WithProvider injects the LLM backend the judge prover kind verifies with.
// Required for kind judge (the constructor errors without it); ignored by the
// command-line kinds. The same provider the loop uses for planner/workers is
// the normal choice (engine.ProviderFromEnv).
func WithProvider(p llm.Provider) Option {
	return func(c *config) { c.provider = p }
}

// WithPackDir sets the domain-pack bundle directory relative rubric paths
// (spec.Rubric, e.g. "policies/readability-rubric.md") resolve against.
// Absolute rubric paths are used as-is.
func WithPackDir(dir string) Option {
	return func(c *config) { c.packDir = dir }
}

// WithModel overrides the judge's model id. Optional: without it the judge
// uses spec.Model["model"] when present, else engine.DefaultModel. The
// override is host-managed: the host supplies the provider that already
// carries this model (a norma llm.Provider carries its model in the provider
// Config; CompletionRequest has no per-request model field), so WithModel
// does not trigger the WithProviderForModel factory — a pack-declared
// spec.Model["model"] does (bug 13 fix, see newJudgeProver).
func WithModel(m string) Option {
	return func(c *config) { c.model = m }
}

// WithProviderForModel installs the factory that binds a judge's
// prover-declared model (bug 13 fix). When a judge spec sets
// spec.Model["model"] explicitly and a factory is installed, the judge is
// constructed with a provider built by factory(model) — the model genuinely
// carries the judge's calls instead of being advisory metadata on a
// provider built for a different model. A factory error fails the prover's
// construction (and therefore the whole registry: a pack never half-boots
// with a judge silently running on the wrong model).
//
// Without the factory the previous behavior stands: the injected
// WithProvider backend is used and spec.Model["model"] stays advisory.
func WithProviderForModel(f func(model string) (llm.Provider, error)) Option {
	return func(c *config) { c.providerForModel = f }
}

// New builds the builtin Prover for one pack.ProverSpec.
func New(spec pack.ProverSpec, opts ...Option) (Prover, error) {
	if spec.Name == "" {
		return nil, fmt.Errorf("provers: prover spec missing name")
	}
	cfg := config{timeout: DefaultVerifyTimeout}
	for _, o := range opts {
		o(&cfg)
	}
	switch spec.Kind {
	case "command":
		return newCommandProver(spec, cfg)
	case "test-parser":
		return newTestParserProver(spec, cfg)
	case "judge":
		return newJudgeProver(spec, cfg)
	case "manual", "scheduled", "custom":
		return nil, fmt.Errorf("provers: prover kind %q has no builtin implementation", spec.Kind)
	default:
		return nil, fmt.Errorf("provers: prover kind %q not implemented", spec.Kind)
	}
}

// builtin is the shared adapter embedded by every concrete prover. It converts
// the engine-side Run call into a pack.VerifyRequest and a pack.Verdict into
// the (bool, string, error) triple the loop and graphtools expect.
type builtin struct {
	spec pack.ProverSpec
	cfg  config
	// verifyFn is installed by the concrete prover's constructor; Run
	// dispatches through it so embedding keeps the Run/Spec plumbing in
	// exactly one place.
	verifyFn func(ctx context.Context, req pack.VerifyRequest) (pack.Verdict, error)
}

// Spec returns the pack declaration this instance was built from.
func (b *builtin) Spec() pack.ProverSpec { return b.spec }

// Run implements Prover (and, structurally, graphtools.ProverRunner).
func (b *builtin) Run(ctx context.Context, taskID int64, goal engine.Node, evidence []engine.Node) (bool, string, error) {
	req := pack.VerifyRequest{
		TaskID:       taskID,
		Goal:         toPackNode(goal),
		Evidence:     toPackNodes(evidence),
		ArtifactsDir: b.cfg.artifactsDir,
		Timeout:      b.cfg.timeout,
	}
	v, err := b.verifyFn(ctx, req)
	if err != nil {
		return false, "", err
	}
	return v.Result == pack.VerdictPass, v.Summary, nil
}

// toPackNode projects an engine.Node onto the prover-side minimal view.
func toPackNode(n engine.Node) pack.Node {
	return pack.Node{ID: n.ID, Kind: n.Kind, State: n.State, Payload: n.Payload}
}

func toPackNodes(nodes []engine.Node) []pack.Node {
	if len(nodes) == 0 {
		return nil
	}
	out := make([]pack.Node, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, toPackNode(n))
	}
	return out
}

// tail returns the last n bytes of s (cut on a line boundary when possible so
// summaries don't start mid-word).
func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := s[len(s)-n:]
	if i := strings.IndexByte(cut, '\n'); i >= 0 && i < len(cut)-1 {
		cut = cut[i+1:]
	}
	return cut
}
