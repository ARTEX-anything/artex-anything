package main

// verify_levels.go — the Phase-4 smoke-test gate (ported verbatim from
// cmd/verify-pack/levels.go — the finalizer deletes the original; keep the
// two behaviorally identical until then). A generated pack must prove it
// can run before a human reviews it:
//
//	L0 structural   — pack.Load + pack.ValidatePack + tool-resolution
//	                  spot-checks (role tools must resolve to the engine
//	                  graph tools, the pack's tools[], or a norma default
//	                  tool; goalTemplate's prover must exist).
//	L1 provers build — provers.NewRegistry over ALL declared provers must
//	                  construct, with the LLM provider injected (kind judge
//	                  needs it). Each command/test-parser prover must carry
//	                  a non-empty Command and an existing Workdir.
//	L2 golden run    — a real task through the engine loop against a real
//	                  target repository; PASS iff the run settles as
//	                  goal_met with at least one goal verified.
//
// Levels are cumulative; the first failing level stops the gate. One
// deliberate exception, documented in Run: when continuing to L2,
// declarations of prover kinds with no builtin implementation (manual,
// scheduled, custom) are downgraded to warnings — the engine loop itself
// filters exactly those kinds before building its registry, so a stub
// prover cannot affect the smoke run.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/tool"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/loop"
	"github.com/artex-anything/artex-anything/engine/provers"
	// sqlite registers the driver store.Open dispatches on.
	"github.com/artex-anything/artex-anything/engine/store"
	_ "github.com/artex-anything/artex-anything/engine/store/sqlite"
	"github.com/artex-anything/artex-anything/pack"
)

// Options configures one verify-pack run. Stdout receives the live report
// (engine log lines, level results, verdict block, diff presentation).
type Options struct {
	// PackDir is the domain-pack directory under test (required).
	PackDir string
	// Level is the requested gate level: 0 (structural), 1 (provers build),
	// or 2 (golden run). Levels are cumulative.
	Level int
	// WorkDir is the target repository the L2 golden run works in
	// (required for level 2).
	WorkDir string
	// Goal is the L2 task goal.
	Goal string
	// Model overrides the LLM model id (default ARTEX_MODEL / engine default).
	Model string
	// SQLite is the L2 database path ("" = a fresh temp file).
	SQLite string
	// Timeout bounds the L2 engine run (<= 0 = unbounded).
	Timeout time.Duration
	// Exemplar is the reference pack directory for the diff presentation;
	// empty skips the diff entirely.
	Exemplar string
	// DiffOut, when non-empty, receives the full exemplar diff text.
	DiffOut string
	// Stdout receives the report; nil discards.
	Stdout io.Writer
	// Provider, when non-nil, replaces the environment-built provider
	// (cmd/artex: tests inject a fake; the CLI passes nil). Deviation from
	// the cmd/verify-pack original, added so the gate is testable without
	// network access above L0.
	Provider llm.Provider
}

// Report is the outcome of a verify-pack run.
type Report struct {
	// LevelReached is the highest level that completed without failure
	// (0 when L0 itself fails; -1 before any level completes).
	LevelReached int
	// Pass is true when the requested level (and everything under it)
	// succeeded.
	Pass bool
	// Problems lists every failure reason, one line each.
	Problems []string
	// Reason is the L2 terminal reason ("" when the run never reached L2).
	Reason engine.TerminalReason
	// Result is the L2 engine result (zero value above L2).
	Result engine.EngineResult
}

// problemText joins the problems for one-line-per-problem printing.
func (r Report) problemText() string {
	return strings.Join(r.Problems, "\n")
}

// stubKinds are the prover kinds with no builtin implementation yet
// (manual, scheduled, custom — kind judge HAS a builtin builder since it
// landed in engine/provers). They are classified at the source, by kind,
// not by parsing registry error text.
var stubKinds = map[string]bool{"manual": true, "scheduled": true, "custom": true}

// L1Timeout bounds each prover run the registry may later execute; mirrors
// engine/loop's registry construction.
const L1Timeout = 10 * time.Minute

// Run executes the gate up to o.Level and returns the report. The returned
// error is reserved for usage errors (bad level, L2 without -workdir);
// every gate failure is reported through Report.Problems with Pass=false.
func Run(ctx context.Context, o Options) (Report, error) {
	out := o.Stdout
	if out == nil {
		out = io.Discard
	}
	rep := Report{LevelReached: -1}
	// The verdict block always prints exactly once, at the end of the run.
	defer printVerdict(out, &rep)
	if o.Level < 0 || o.Level > 2 {
		return rep, fmt.Errorf("verify-pack: -level must be 0, 1, or 2 (got %d)", o.Level)
	}

	p, err := pack.Load(o.PackDir)
	if err != nil {
		rep.Problems = append(rep.Problems, err.Error())
		return rep, nil
	}
	fmt.Fprintf(out, "verify-pack: pack %s v%s (%s)\n", p.Name, p.Version, o.PackDir)

	// --- L0: structural -------------------------------------------------------
	probs := level0(p, o.PackDir)
	printLevel(out, 0, "structural", probs)
	if len(probs) > 0 {
		rep.Problems = probs
		return rep, nil
	}
	rep.LevelReached = 0
	if o.Level == 0 {
		rep.Pass = true
		return rep, nil
	}

	// --- L1: provers build ------------------------------------------------------
	provider := o.Provider
	if provider == nil {
		var perr error
		provider, perr = engine.ProviderFromEnv(o.Model)
		if perr != nil {
			provider = nil
			rep.Problems = append(rep.Problems, fmt.Sprintf("verify-pack: building provider: %v", perr))
			return rep, nil
		}
	}
	artifacts, err := os.MkdirTemp("", "artex-verify-artifacts")
	if err != nil {
		rep.Problems = append(rep.Problems, fmt.Sprintf("verify-pack: creating artifacts dir: %v", err))
		return rep, nil
	}
	defer os.RemoveAll(artifacts)

	probs, stubProbs := level1(p, o.PackDir, provider, artifacts)
	if o.Level >= 2 {
		// Documented exception: stub-kind declarations cannot affect the L2
		// smoke run — loop.Run filters exactly those kinds before building
		// its own registry — so on the way to L2 they downgrade to warnings.
		// At level 1 they stay fatal: level 1 certifies the pack's provers.
		for _, s := range stubProbs {
			fmt.Fprintf(out, "verify-pack: warning (stub prover, skipped by the engine loop): %s\n", s)
		}
	} else {
		probs = append(probs, stubProbs...)
	}
	printLevel(out, 1, "provers build", probs)
	if len(probs) > 0 {
		rep.Problems = probs
		return rep, nil
	}
	rep.LevelReached = 1
	if o.Level == 1 {
		rep.Pass = true
		return rep, nil
	}

	// --- L2: golden run ---------------------------------------------------------
	if o.WorkDir == "" {
		rep.Problems = append(rep.Problems, "verify-pack: level 2 requires -workdir (the target repository)")
		return rep, nil
	}
	res, runProbs, err := level2(ctx, o, p, provider, out)
	rep.Result = res
	rep.Reason = res.Reason
	if err != nil {
		return rep, err
	}
	if len(runProbs) > 0 {
		rep.Problems = runProbs
		return rep, nil
	}
	rep.LevelReached = 2
	rep.Pass = true

	return rep, nil
}

func printLevel(out io.Writer, level int, name string, problems []string) {
	if len(problems) == 0 {
		fmt.Fprintf(out, "L%d %s: PASS\n", level, name)
		return
	}
	fmt.Fprintf(out, "L%d %s: FAIL\n", level, name)
	for _, p := range problems {
		fmt.Fprintf(out, "  - %s\n", p)
	}
}

// printVerdict writes the smoke verdict block summarizing the gate outcome.
// Level failures with their reasons are printed by printLevel already; the
// verdict only names the level reached and the counts.
func printVerdict(out io.Writer, rep *Report) {
	fmt.Fprintln(out, "=== smoke verdict ===")
	if rep.LevelReached < 0 {
		fmt.Fprintln(out, "level reached: none")
	} else {
		fmt.Fprintf(out, "level reached: %d\n", rep.LevelReached)
	}
	if rep.Reason != "" {
		fmt.Fprintf(out, "reason:        %s\n", rep.Reason)
		fmt.Fprintf(out, "duration:      %s\n", rep.Result.Duration)
		fmt.Fprintf(out, "goals:         %d/%d met\n", rep.Result.GoalsMet, rep.Result.GoalsTotal)
		fmt.Fprintf(out, "intents:       done=%d failed=%d\n", rep.Result.IntentsDone, rep.Result.IntentsFailed)
		fmt.Fprintf(out, "facts/findings: %d/%d\n", rep.Result.Facts, rep.Result.Findings)
	}
	if rep.Pass {
		fmt.Fprintln(out, "verify-pack: PASS")
	} else {
		fmt.Fprintln(out, "verify-pack: FAIL")
	}
}

// ---------------------------------------------------------------------------
// L0 structural
// ---------------------------------------------------------------------------

// reservedEngineTools is the engine graph-tool set, imported from the single
// source of truth (pack.ReservedEngineTools — formerly a hand-mirrored copy
// here that could drift; see docs/design/00-domainpack.md §6).
var reservedEngineTools = pack.ReservedEngineTools

// normaDefaultToolNames reads the core toolset names from the norma tool
// registry at runtime (Read/Write/Edit/MultiEdit/LS/Glob/Grep/Bash/Sleep in
// v0.4.3) so the check tracks the dependency instead of a hardcoded copy.
func normaDefaultToolNames() []string {
	var names []string
	for _, t := range tool.DefaultTools() {
		names = append(names, t.Name())
	}
	return names
}

// runProverToolName is the explicit CLI tool the wizard generates alongside
// command/test-parser provers. When such a prover exists, roles may
// reference the tool name even if the pack's tools[] also declares it (the
// wizard does both).
const runProverToolName = "run_prover"

// validateToolResolutionRe matches pack.ValidatePack's tool-resolution
// problem lines, which level0 re-adjudicates against its own (wider) legal
// role-tool vocabulary.
var validateToolResolutionRe = regexp.MustCompile(`neither a reserved engine tool nor declared in tools\[\]`)

// level0 runs the structural gate: manifest load is already done; run the
// semantic packfest pass, then the resolution spot-checks ValidatePack
// cannot express (norma default tools and the generated run_prover alias
// widen the legal role-tool vocabulary).
func level0(p *pack.Pack, packDir string) []string {
	var probs []string
	if err := pack.ValidatePack(packDir); err != nil {
		for _, line := range strings.Split(err.Error(), "\n") {
			// Tool-resolution problems are re-adjudicated below against the
			// wider legal vocabulary this gate owns (norma defaults, the
			// run_prover alias) — keep ValidatePack's other findings as-is.
			if validateToolResolutionRe.MatchString(line) {
				continue
			}
			probs = append(probs, line)
		}
	}

	allowed := map[string]bool{}
	for _, n := range reservedEngineTools {
		allowed[n] = true
	}
	for _, n := range normaDefaultToolNames() {
		allowed[n] = true
	}
	for _, t := range p.Tools {
		allowed[t.Name] = true
	}
	for _, pr := range p.Provers {
		if pr.Kind == "command" || pr.Kind == "test-parser" {
			allowed[runProverToolName] = true
			break
		}
	}

	for i, r := range p.Roles {
		for _, t := range r.Tools {
			if !allowed[t] {
				probs = append(probs, fmt.Sprintf(
					"pack: roles[%d] (%s).tools: tool %q does not resolve (engine graph tools, pack tools[], or a norma default tool)", i, r.Key, t))
			}
		}
		for pi, ph := range r.Phases {
			for _, t := range ph.Tools {
				if !allowed[t] {
					probs = append(probs, fmt.Sprintf(
						"pack: roles[%d] (%s).phases[%d].tools: tool %q does not resolve", i, r.Key, pi, t))
				}
			}
		}
	}
	return probs
}

// ---------------------------------------------------------------------------
// L1 provers build
// ---------------------------------------------------------------------------

// level1 proves every buildable prover constructs (strict registry — judge
// included, with the provider injected) and that the command-shaped provers
// reference a runnable command and an existing workdir.
//
// Returns two problem sets: real build problems (fatal at every level) and
// stub-kind declarations (see Run for their level-dependent treatment).
// Stub specs are filtered out before NewRegistry: the registry is strict
// and would fail the whole build on a kind with no builtin implementation.
func level1(p *pack.Pack, packDir string, provider llm.Provider, artifactsDir string) (problems, stubProblems []string) {
	var buildable []pack.ProverSpec
	for _, pr := range p.Provers {
		if stubKinds[pr.Kind] {
			stubProblems = append(stubProblems, fmt.Sprintf(
				"pack: provers (%s): kind %q has no builtin implementation yet — it cannot be built or exercised", pr.Name, pr.Kind))
			continue
		}
		switch pr.Kind {
		case "command", "test-parser":
			if len(pr.Command) == 0 {
				problems = append(problems, fmt.Sprintf("pack: provers (%s): kind %s requires a non-empty command", pr.Name, pr.Kind))
			}
			if wd := pr.Workdir; wd != "" && !dirExists(workdirPath(packDir, wd)) {
				problems = append(problems, fmt.Sprintf("pack: provers (%s): workdir %q does not exist", pr.Name, wd))
			}
		}
		buildable = append(buildable, pr)
	}

	if _, err := provers.NewRegistry(buildable,
		provers.WithProvider(provider),
		provers.WithPackDir(packDir),
		provers.WithArtifactsDir(artifactsDir),
		provers.WithTimeout(L1Timeout),
	); err != nil {
		problems = append(problems, err.Error())
	}
	return problems, stubProblems
}

// workdirPath resolves a prover Workdir: absolute paths pass through,
// relative paths resolve against the pack root.
func workdirPath(packDir, wd string) string {
	if filepath.IsAbs(wd) {
		return wd
	}
	return filepath.Join(packDir, filepath.FromSlash(wd))
}

func dirExists(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// ---------------------------------------------------------------------------
// L2 golden run
// ---------------------------------------------------------------------------

// level2 drives one real golden task through the engine loop against the
// target repository, streaming the engine log, then prints the result and
// the per-intent trail (mirroring cmd/golden). PASS iff the run settles as
// goal_met with at least one goal verified.
func level2(ctx context.Context, o Options, p *pack.Pack, provider llm.Provider, out io.Writer) (engine.EngineResult, []string, error) {
	if o.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.Timeout)
		defer cancel()
	}

	if _, err := os.Stat(filepath.Join(o.WorkDir, "go.mod")); err != nil {
		fmt.Fprintf(out, "verify-pack: note: %s does not look like a Go module (%v)\n", o.WorkDir, err)
	}
	fmt.Fprintln(out, "verify-pack: note: the smoke gate is only meaningful against a genuinely failing target — "+
		"a -workdir whose checks already pass makes goal_met vacuous.")

	sqlitePath := o.SQLite
	if sqlitePath == "" {
		sqlitePath = filepath.Join(os.TempDir(), fmt.Sprintf("artex-verify-%d.db", time.Now().UnixNano()))
	}
	st, err := store.Open(ctx, sqlitePath, p)
	if err != nil {
		return engine.EngineResult{}, []string{fmt.Sprintf("verify-pack: opening store at %s: %v", sqlitePath, err)}, nil
	}
	if closer, ok := st.(interface{ Close() error }); ok {
		defer closer.Close()
	}

	task, err := st.CreateTask(ctx, p.Name, o.Goal, "verify-pack golden smoke task")
	if err != nil {
		return engine.EngineResult{}, []string{fmt.Sprintf("verify-pack: creating task: %v", err)}, nil
	}
	fmt.Fprintf(out, "task: #%d goal=%q sqlite=%s\n", task.ID, o.Goal, sqlitePath)

	res, runErr := loop.Run(ctx, loop.Config{
		Pack:     p,
		PackDir:  o.PackDir,
		Store:    st,
		TaskID:   task.ID,
		Provider: provider,
		WorkDir:  o.WorkDir,
		Tuning:   p.Tuning,
		// The smoke task's goal is verifiable (pack goalTemplate prover);
		// seed it so the run can settle goal_met, mirroring cmd/golden.
		SeedOriginGoal: true,
		Logf:           func(f string, a ...any) { fmt.Fprintf(out, "[engine] "+f+"\n", a...) },
	})
	if runErr != nil {
		return res, []string{fmt.Sprintf("verify-pack: engine run: %v", runErr)}, nil
	}

	fmt.Fprintln(out, "\n=== engine result ===")
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Fprintln(out, string(b))

	intents, err := st.ListByKind(ctx, task.ID, "intent", 200)
	if err == nil {
		fmt.Fprintf(out, "\n=== intents (%d) ===\n", len(intents))
		for _, in := range intents {
			summary, _ := in.Payload["summary"].(string)
			fmt.Fprintf(out, "#%-4d %-8s prio=%-3d %s\n", in.ID, in.State, in.Priority, summary)
		}
	}

	if res.Reason != engine.TerminalGoalMet || res.GoalsMet < 1 {
		return res, []string{fmt.Sprintf(
			"verify-pack: golden run did not meet its goal: reason=%s goals=%d/%d (want reason=goal_met with goals_met >= 1)",
			res.Reason, res.GoalsMet, res.GoalsTotal)}, nil
	}
	return res, nil, nil
}
