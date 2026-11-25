// Command golden is the Phase-2 golden-task runner: load a pack, open the
// store, create one task, and drive the engine loop to a terminal state
// against a real repository (default: the tiny fixture repo).
//
// Typical invocation (repo root):
//
//	go run ./cmd/golden -goal "Make \`go test ./...\` pass in the target repository."
//
// Defaults resolve from the environment, never from the binary's source
// location (installed binaries have none): -pack defaults to $ARTEX_PACK_DIR,
// else ./examples/dev under the working directory; -workdir defaults to
// $ARTEX_WORKDIR, else <pack>/testdata/tinyrepo. Installed users pass flags
// or set the environment.
//
// Environment: ARTEX_PACK_DIR, ARTEX_WORKDIR, ANTHROPIC_AUTH_TOKEN,
// ANTHROPIC_BASE_URL, optional ARTEX_MODEL (or -model).
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/loop"
	"github.com/artex-anything/artex-anything/engine/store"
	// sqlite registers the driver store.Open dispatches on.
	_ "github.com/artex-anything/artex-anything/engine/store/sqlite"
	"github.com/artex-anything/artex-anything/pack"
)

func main() {
	packDir := flag.String("pack", "",
		"domain pack directory (default: $ARTEX_PACK_DIR, else ./examples/dev)")
	workDir := flag.String("workdir", "",
		"target repository the agents work in (default: $ARTEX_WORKDIR, else <pack>/testdata/tinyrepo)")
	goal := flag.String("goal", "Make `go test ./...` pass in the target repository.",
		"task goal")
	model := flag.String("model", os.Getenv("ARTEX_MODEL"),
		"model id (default ARTEX_MODEL, else "+engine.DefaultModel+")")
	sqlitePath := flag.String("sqlite",
		filepath.Join(os.TempDir(), fmt.Sprintf("artex-golden-%d.db", time.Now().UnixNano())),
		"sqlite database path")
	timeout := flag.Duration("timeout", 0, "wall-clock budget for the run (0 = unbounded)")
	flag.Parse()

	packPath, err := resolveDefaultDir(*packDir, "ARTEX_PACK_DIR", filepath.Join("examples", "dev"))
	if err != nil {
		fatal("resolving -pack: %v", err)
	}
	workPath, err := resolveDefaultDir(*workDir, "ARTEX_WORKDIR", filepath.Join(packPath, "testdata", "tinyrepo"))
	if err != nil {
		fatal("resolving -workdir: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if *timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, *timeout)
		defer cancel()
	}

	if _, err := os.Stat(filepath.Join(*workDir, "go.mod")); err != nil {
		fmt.Fprintf(os.Stderr, "golden: warning: %s does not look like a Go module: %v\n", *workDir, err)
	}

	p, err := pack.Load(packPath)
	if err != nil {
		fatal("loading pack: %v", err)
	}
	// Packfest semantic validation (pack/validate.go, Phase 2). Resolve
	// relative paths against the pack dir (plain Validate uses the cwd).
	if err := pack.ValidatePack(packPath); err != nil {
		fatal("validating pack: %v", err)
	}
	fmt.Printf("pack: %s v%s (%s)\n", p.Name, p.Version, *packDir)

	st, err := store.Open(ctx, *sqlitePath, p)
	if err != nil {
		fatal("opening store at %s: %v", *sqlitePath, err)
	}

	task, err := st.CreateTask(ctx, p.Name, *goal, "golden task")
	if err != nil {
		fatal("creating task: %v", err)
	}
	fmt.Printf("task: #%d goal=%q sqlite=%s\n", task.ID, *goal, *sqlitePath)

	prov, err := engine.ProviderFromEnv(*model)
	if err != nil {
		fatal("building provider: %v", err)
	}

	res, err := loop.Run(ctx, loop.Config{
		Pack:     p,
		PackDir:  packPath,
		Store:    st,
		TaskID:   task.ID,
		Provider: prov,
		WorkDir:  workPath,
		Tuning:   p.Tuning,
		// The golden task's goal is verifiable (pack goalTemplate prover);
		// seed it so the run can settle goal_met instead of a goalless stop.
		SeedOriginGoal: true,
		Logf:           func(f string, a ...any) { fmt.Printf("[engine] "+f+"\n", a...) },
	})
	if err != nil {
		fatal("engine run: %v", err)
	}

	fmt.Println("\n=== engine result ===")
	b, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(b))

	intents, err := st.ListByKind(ctx, task.ID, "intent", 200)
	if err == nil {
		fmt.Printf("\n=== intents (%d) ===\n", len(intents))
		for _, in := range intents {
			summary, _ := in.Payload["summary"].(string)
			fmt.Printf("#%-4d %-8s prio=%-3d %s\n", in.ID, in.State, in.Priority, summary)
		}
	}

	// Success oracle: goal_met (with at least one goal verified), or the
	// goalless-done path (task legitimately has nothing to do). Everything
	// else — error, timeout, max_rounds — exits 1 with the reason printed.
	success := err == nil
	switch res.Reason {
	case engine.TerminalGoalMet:
		success = success && res.GoalsMet >= 1 && res.GoalsMet == res.GoalsTotal
	case engine.TerminalStopped:
		// goalless-done: no open goal and no active intent
	default:
		success = false
	}
	if !success {
		fmt.Fprintf(os.Stderr, "golden: FAILED: reason=%s goals=%d/%d intents done=%d failed=%d\n",
			res.Reason, res.GoalsMet, res.GoalsTotal, res.IntentsDone, res.IntentsFailed)
		os.Exit(1)
	}
	fmt.Printf("golden: SUCCESS: reason=%s goals=%d/%d intents done=%d failed=%d\n",
		res.Reason, res.GoalsMet, res.GoalsTotal, res.IntentsDone, res.IntentsFailed)
}

func fatal(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "golden: "+f+"\n", a...)
	os.Exit(1)
}

// resolveDefaultDir resolves a directory argument: an explicit (flag) value
// wins, then the environment variable, then defaultRel relative to the
// current working directory. There is deliberately no source-location trick
// (no runtime.Caller): an installed binary has no source tree, so installed
// users pass flags or set the environment.
func resolveDefaultDir(val, envKey, defaultRel string) (string, error) {
	if strings.TrimSpace(val) != "" {
		return val, nil
	}
	if env := os.Getenv(envKey); strings.TrimSpace(env) != "" {
		return env, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Join(wd, defaultRel), nil
}
