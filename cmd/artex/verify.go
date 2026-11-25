package main

// verify.go — `artex verify`: the smoke-test gate front-end (absorbs
// cmd/verify-pack's main.go; the gate engine is verify_levels.go, the diff
// presentation is verify_diff.go, both ported verbatim).
//
// Flag map vs cmd/verify-pack (same meanings, evolved defaults):
//
//	-pack      domain pack directory under test (required, unchanged)
//	-level     gate level 0/1/2, cumulative (default 1, unchanged)
//	-workdir   target repository for the level-2 golden run (unchanged)
//	-goal      level-2 task goal (default unchanged)
//	-model     model id (default: $ARTEX_MODEL, else config.json Model,
//	           else engine.DefaultModel)
//	-sqlite    level-2 database path; default is now per-pack:
//	           <DataDir>/data/<pack>.db (was: a fresh temp file per run)
//	-timeout   level-2 wall-clock budget (default 20m, unchanged)
//	-exemplar  reference pack for the review diff; default chain: flag >
//	           $ARTEX_PACK_DIR > the init-seeded packs/dev > ./examples/dev;
//	           "-" skips the diff (unchanged sentinel)
//	-diff-out  write the full exemplar diff to this file (unchanged)

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/pack"
)

// defaultVerifyTimeout mirrors cmd/verify-pack's -timeout default.
const defaultVerifyTimeout = 20 * time.Minute

// runVerifyArgs implements `artex verify`. prov, when non-nil, replaces the
// environment-built provider (tests inject a fake; L0 needs none).
func runVerifyArgs(args []string, stdout io.Writer, prov llm.Provider) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	fs := newFlagSet("verify")
	packDir := fs.String("pack", "", "domain pack directory under test (required)")
	level := fs.Int("level", 1, "gate level: 0 structural, 1 provers build, 2 golden run (cumulative)")
	workDir := fs.String("workdir", "", "target repository for the level-2 golden run")
	goal := flagGoal(fs)
	model := flagModel(fs)
	sqlitePath := fs.String("sqlite", "",
		"level-2 sqlite database path (default: <data-dir>/data/<pack>.db)")
	timeout := fs.Duration("timeout", defaultVerifyTimeout, "wall-clock budget for the level-2 run")
	exemplar := fs.String("exemplar", "",
		"exemplar pack directory for the review diff (default: $ARTEX_PACK_DIR, else the init-seeded packs/dev, else ./examples/dev; \"-\" skips the diff)")
	diffOut := fs.String("diff-out", "", "write the full exemplar diff to this file (default: summary only)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *packDir == "" {
		return &exitError{code: 2, msg: "artex verify: -pack is required (the domain pack directory under test)"}
	}

	// "-" is the explicit skip sentinel; anything else (including empty)
	// resolves through the shared default chain — flag > $ARTEX_PACK_DIR >
	// the seeded packs/dev > ./examples/dev — never the binary's source
	// location, which an installed binary does not have.
	if *exemplar == "-" {
		*exemplar = ""
	} else {
		exPath, err := resolvePackDir(*exemplar, cfg)
		if err != nil {
			return fmt.Errorf("resolving -exemplar: %w", err)
		}
		*exemplar = exPath
	}
	if *exemplar != "" {
		if abs, err := filepath.Abs(*exemplar); err == nil {
			*exemplar = abs
		}
	}

	// Default -sqlite is the pack's own database (<DataDir>/data/<pack>.db,
	// one DB per pack). Resolved here (not inside Run) so the ported gate
	// engine keeps its original Options surface; when the pack cannot even
	// load, leave the flag empty and let Run report the load failure.
	if *sqlitePath == "" {
		if p, loadErr := pack.Load(*packDir); loadErr == nil {
			if err := cfg.EnsureDirs(); err != nil {
				return err
			}
			*sqlitePath = cfg.DBPath(p.Name)
		}
	}

	opts := Options{
		PackDir:  *packDir,
		Level:    *level,
		WorkDir:  *workDir,
		Goal:     *goal,
		Model:    *model,
		SQLite:   *sqlitePath,
		Timeout:  *timeout,
		Exemplar: *exemplar,
		DiffOut:  *diffOut,
		Stdout:   stdout,
		// Provider override: injected by tests; nil builds from the
		// environment (flag/env/config model precedence) inside Run.
		Provider: prov,
	}

	rep, err := Run(context.Background(), opts)
	if err != nil {
		return err
	}

	if rep.Pass && opts.Exemplar != "" {
		full := presentDiff(stdout, opts.Exemplar, opts.PackDir)
		if opts.DiffOut != "" {
			if werr := os.WriteFile(opts.DiffOut, []byte(full), 0o644); werr != nil {
				fmt.Fprintf(stdout, "verify-pack: writing -diff-out %s: %v\n", opts.DiffOut, werr)
			} else {
				fmt.Fprintf(stdout, "verify-pack: full diff written to %s\n", opts.DiffOut)
			}
		}
	}

	if !rep.Pass {
		return &exitError{code: 1, msg: "artex verify: gate failed (see the level results above)"}
	}
	return nil
}

// runVerify is the dispatch entry: real stdout, env provider.
func runVerify(args []string) error {
	return runVerifyArgs(args, os.Stdout, nil)
}
