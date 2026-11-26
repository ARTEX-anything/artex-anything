package main

// run.go — `artex run`: the golden-task runner (absorbs cmd/golden
// verbatim, plus -json for scripting).
//
// Flag map vs cmd/golden (all carried over, same meanings and defaults):
//
//	-goal    task goal (default: "Make `go test ./...` pass in the target
//	         repository.")
//	-pack    domain pack dir OR pack.yaml name (resolved under PacksDir);
//	         default chain now: flag > $ARTEX_PACK_DIR >
//	         the init-seeded <DataDir>/packs/dev > ./examples/dev
//	-workdir target repository; default: $ARTEX_WORKDIR, else
//	         <pack>/testdata/tinyrepo (unchanged)
//	-sqlite  database path; default is now per-pack: <DataDir>/data/<pack>.db
//	         (was: a fresh temp file per invocation)
//	-timeout wall-clock budget (0 = unbounded; unchanged)
//	-model   model id; default chain: flag > $ARTEX_MODEL > config.json
//	         Model > engine.DefaultModel
//	-json    NEW: print ONLY the engine.EngineResult JSON on stdout (human
//	         progress goes to stderr) so scripts can consume the result
//	         directly. Without -json, output is identical to cmd/golden.

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/loop"
	"github.com/artex-anything/artex-anything/engine/store"
	// sqlite registers the driver store.Open dispatches on.
	_ "github.com/artex-anything/artex-anything/engine/store/sqlite"
	"github.com/artex-anything/artex-anything/internal/config"
	"github.com/artex-anything/artex-anything/pack"
)

// runRunArgs implements `artex run`. prov, when non-nil, replaces the
// environment-built provider (tests inject a fake); stdout/stderr are the
// human streams.
func runRunArgs(args []string, stdout, stderr io.Writer, prov llm.Provider) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	fs := newFlagSet("run")
	packDir := fs.String("pack", "",
		"domain pack directory or pack.yaml name (default: $ARTEX_PACK_DIR, else the init-seeded packs/dev, else ./examples/dev)")
	workDir := fs.String("workdir", "",
		"target repository the agents work in (default: $ARTEX_WORKDIR, else <pack>/testdata/tinyrepo)")
	goal := flagGoal(fs)
	model := flagModel(fs)
	sqlitePath := fs.String("sqlite", "",
		"sqlite database path (default: <data-dir>/data/<pack>.db — one DB per pack)")
	timeout := flagTimeout(fs)
	jsonOut := fs.Bool("json", false, "print ONLY the engine result JSON on stdout (human output to stderr)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	packPath, err := resolvePackDir(*packDir, cfg)
	if err != nil {
		return fmt.Errorf("resolving -pack: %w", err)
	}
	workPath, err := resolveDefaultDir(*workDir, "ARTEX_WORKDIR", filepath.Join(packPath, "testdata", "tinyrepo"))
	if err != nil {
		return fmt.Errorf("resolving -workdir: %w", err)
	}

	res, packName, runErr := executeRun(executeRunOpts{
		cfg:      cfg,
		packPath: packPath,
		workPath: workPath,
		goal:     *goal,
		model:    *model,
		sqlite:   *sqlitePath,
		timeout:  *timeout,
		provider: prov,
		humanOut: humanStream(stdout, stderr, *jsonOut),
	})
	if *jsonOut {
		// Scripting contract: exactly one EngineResult JSON document on
		// stdout, whatever the outcome — including failures (reason=error),
		// so a script never has to scrape stderr.
		b, marshalErr := json.Marshal(res)
		if marshalErr != nil {
			return fmt.Errorf("marshaling result JSON: %w", marshalErr)
		}
		fmt.Fprintln(stdout, string(b))
	}
	if runErr != nil {
		return runErr
	}
	return reportRunResult(stdout, stderr, *jsonOut, res, packName)
}

// humanStream returns the writer human progress goes to: stdout normally,
// stderr under -json (stdout carries only the result document).
func humanStream(stdout, stderr io.Writer, jsonOut bool) io.Writer {
	if jsonOut {
		return stderr
	}
	return stdout
}

// executeRunOpts carries one run's inputs; executeRun is the loop-driving
// core of `artex run` (verify's L2 gate has its own variant in
// verify_levels.go, kept behavior-faithful to the ported original).
type executeRunOpts struct {
	cfg      *config.Config
	packPath string
	workPath string
	goal     string
	model    string
	sqlite   string
	timeout  time.Duration
	// provider, when non-nil, replaces the environment-built provider.
	provider llm.Provider
	// humanOut receives the live progress (pack banner, task line, engine
	// log, result dump, intent trail).
	humanOut io.Writer
}

// executeRun loads the pack, opens the store, creates the task and drives
// loop.Run to a terminal state. The returned error covers infrastructure
// failures (pack load, store open, loop error); the EngineResult is
// returned in every case that reached the loop.
func executeRun(o executeRunOpts) (engine.EngineResult, string, error) {
	var res engine.EngineResult
	p, err := pack.Load(o.packPath)
	if err != nil {
		return res, "", fmt.Errorf("loading pack: %w", err)
	}
	// Packfest semantic validation (pack/validate.go). Resolve relative
	// paths against the pack dir (plain Validate uses the cwd).
	if err := pack.ValidatePack(o.packPath); err != nil {
		return res, p.Name, fmt.Errorf("validating pack: %w", err)
	}
	fmt.Fprintf(o.humanOut, "pack: %s v%s (%s)\n", p.Name, p.Version, o.packPath)

	sqlite := o.sqlite
	if sqlite == "" {
		// One DB per pack (pack-generated schema lives in it): the default
		// database for a pack is <DataDir>/data/<pack>.db.
		if err := o.cfg.EnsureDirs(); err != nil {
			return res, p.Name, err
		}
		sqlite = o.cfg.DBPath(p.Name)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if o.timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, o.timeout)
		defer cancel()
	}

	if _, err := os.Stat(filepath.Join(o.workPath, "go.mod")); err != nil {
		fmt.Fprintf(o.humanOut, "run: warning: %s does not look like a Go module: %v\n", o.workPath, err)
	}

	st, err := store.Open(ctx, sqlite, p)
	if err != nil {
		return res, p.Name, fmt.Errorf("opening store at %s: %w", sqlite, err)
	}
	if closer, ok := st.(interface{ Close() error }); ok {
		defer closer.Close()
	}

	task, err := st.CreateTask(ctx, p.Name, o.goal, "artex run task")
	if err != nil {
		return res, p.Name, fmt.Errorf("creating task: %w", err)
	}
	fmt.Fprintf(o.humanOut, "task: #%d goal=%q sqlite=%s\n", task.ID, o.goal, sqlite)

	prov := o.provider
	if prov == nil {
		prov, err = newProvider(o.cfg, o.model)
		if err != nil {
			return res, p.Name, fmt.Errorf("building provider: %w", err)
		}
	}

	res, err = loop.Run(ctx, loop.Config{
		Pack:     p,
		PackDir:  o.packPath,
		Store:    st,
		TaskID:   task.ID,
		Provider: prov,
		WorkDir:  o.workPath,
		Tuning:   p.Tuning,
		// The goal is verifiable (pack goalTemplate prover); seed it so the
		// run can settle goal_met instead of a goalless stop.
		SeedOriginGoal: true,
		Logf: func(f string, a ...any) {
			fmt.Fprintf(o.humanOut, "[engine] "+f+"\n", a...)
		},
	})
	if err != nil {
		// Report the failure through the result too (reason=error), so
		// -json consumers get a document for every outcome.
		if res.Reason == "" {
			res.Reason = engine.TerminalError
		}
		return res, p.Name, fmt.Errorf("engine run: %w", err)
	}

	printRunResult(o.humanOut, st, ctx, task.ID, res)
	return res, p.Name, nil
}

// printRunResult writes the human result block: the engine result plus the
// per-intent trail (mirrors cmd/golden's output).
func printRunResult(out io.Writer, st store.GraphStore, ctx context.Context, taskID int64, res engine.EngineResult) {
	fmt.Fprintln(out, "\n=== engine result ===")
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Fprintln(out, string(b))

	intents, err := st.ListByKind(ctx, taskID, "intent", 200)
	if err == nil {
		fmt.Fprintf(out, "\n=== intents (%d) ===\n", len(intents))
		for _, in := range intents {
			summary, _ := in.Payload["summary"].(string)
			fmt.Fprintf(out, "#%-4d %-8s prio=%-3d %s\n", in.ID, in.State, in.Priority, summary)
		}
	}
}

// reportRunResult applies cmd/golden's success oracle and prints the
// verdict line. Success: goal_met with at least one goal verified, or the
// goalless-done path (task legitimately has nothing to do). Everything else
// — error, timeout, max_rounds — exits 1 with the reason.
func reportRunResult(stdout, stderr io.Writer, jsonOut bool, res engine.EngineResult, packName string) error {
	success := false
	switch res.Reason {
	case engine.TerminalGoalMet:
		success = res.GoalsMet >= 1 && res.GoalsMet == res.GoalsTotal
	case engine.TerminalStopped:
		// goalless-done: no open goal and no active intent
		success = true
	}
	human := stdout
	if jsonOut {
		human = stderr
	}
	if !success {
		return &exitError{code: 1, msg: fmt.Sprintf(
			"artex run: FAILED: pack=%s reason=%s goals=%d/%d intents done=%d failed=%d",
			packName, res.Reason, res.GoalsMet, res.GoalsTotal, res.IntentsDone, res.IntentsFailed)}
	}
	fmt.Fprintf(human, "run: SUCCESS: reason=%s goals=%d/%d intents done=%d failed=%d\n",
		res.Reason, res.GoalsMet, res.GoalsTotal, res.IntentsDone, res.IntentsFailed)
	return nil
}

// runRun implements `artex run` with the environment-built provider.
func runRun(args []string) error {
	return runRunArgs(args, os.Stdout, os.Stderr, nil)
}

// --- shared flag constructors -------------------------------------------------

// flagGoal declares the shared -goal flag (run and verify carry the same
// default from the absorbed CLIs).
func flagGoal(fs *flag.FlagSet) *string {
	return fs.String("goal", "Make `go test ./...` pass in the target repository.", "task goal")
}

// flagModel declares the shared -model flag (default: $ARTEX_MODEL, else
// config.json Model, else engine.DefaultModel — resolved at provider build).
func flagModel(fs *flag.FlagSet) *string {
	return fs.String("model", "", "model id (default: $ARTEX_MODEL, else config.json model, else "+engine.DefaultModel+")")
}

// flagTimeout declares the shared -timeout flag.
func flagTimeout(fs *flag.FlagSet) *time.Duration {
	return fs.Duration("timeout", 0, "wall-clock budget for the run (0 = unbounded)")
}
