package provers

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/pack"
)

// Registry resolves pack-declared provers by name and runs them against
// (goal, evidence). Runner(name) returns a value whose Run matches
// graphtools.ProverRunner exactly (structural interface satisfaction, no
// import of graphtools needed), for injection into graphtools.Deps.Provers:
//
//	reg, err := provers.NewRegistry(p.Provers, provers.WithArtifactsDir(dir))
//	runner, _ := reg.Runner("tests") // goalTemplate prover name
//	deps := graphtools.Deps{Provers: runner, ...}
type Registry struct {
	byName map[string]Prover
	names  []string
}

// NewRegistry builds a Prover for every spec and indexes them by name.
// Construction is strict: any spec with an unimplemented kind (manual,
// scheduled, custom — no builtin; custom resolves via Register) or a bad
// template (missing command, unreadable rubric, judge without a provider)
// makes the whole registry fail, so a pack never half-boots with provers
// silently missing. A judge-capable registry is built with:
//
//	reg, err := provers.NewRegistry(p.Provers,
//	    provers.WithProvider(provider), // judge kind (required for it)
//	    provers.WithPackDir(packDir),   // rubric path resolution
//	    provers.WithArtifactsDir(dir))
func NewRegistry(specs []pack.ProverSpec, opts ...Option) (*Registry, error) {
	r := &Registry{byName: make(map[string]Prover, len(specs))}
	var problems []string
	for _, spec := range specs {
		if _, dup := r.byName[spec.Name]; dup {
			problems = append(problems, fmt.Sprintf("duplicate prover name %q", spec.Name))
			continue
		}
		p, err := New(spec, opts...)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		r.byName[spec.Name] = p
		r.names = append(r.names, spec.Name)
	}
	if len(problems) > 0 {
		return nil, errors.New("provers: registry: " + strings.Join(problems, "; "))
	}
	sort.Strings(r.names)
	return r, nil
}

// Run resolves the named prover and executes it against (goal, evidence).
//
// NOTE on interface shapes: graphtools.ProverRunner.Run (FROZEN
// engine/graphtools/api.go) carries no prover name — it is
// Run(ctx, taskID, goal, evidence). The Prover interface in this package
// matches that signature structurally; use Runner(name) to get a
// ProverRunner-compatible view for graphtools.Deps.Provers. Registry.Run
// (with the name) is the engine-facing resolution entry point.
func (r *Registry) Run(ctx context.Context, name string, taskID int64, goal engine.Node, evidence []engine.Node) (bool, string, error) {
	p, err := r.Runner(name)
	if err != nil {
		return false, "", err
	}
	return p.Run(ctx, taskID, goal, evidence)
}

// Runner returns the named prover as a graphtools.ProverRunner-compatible
// value (Prover's Run signature is identical to ProverRunner's).
func (r *Registry) Runner(name string) (Prover, error) {
	p, ok := r.byName[name]
	if !ok {
		return nil, fmt.Errorf("provers: unknown prover %q (registered: %s)", name, strings.Join(r.Names(), ", "))
	}
	return p, nil
}

// Names lists registered prover names, sorted.
func (r *Registry) Names() []string {
	out := make([]string, len(r.names))
	copy(out, r.names)
	return out
}

// Register installs a host-provided Prover (future kind:custom resolution).
// Re-registering the same name replaces the builtin.
func (r *Registry) Register(p Prover) error {
	if p == nil || p.Spec().Name == "" {
		return errors.New("provers: Register: prover or its name is empty")
	}
	name := p.Spec().Name
	if _, ok := r.byName[name]; !ok {
		r.names = append(r.names, name)
		sort.Strings(r.names)
	}
	r.byName[name] = p
	return nil
}
