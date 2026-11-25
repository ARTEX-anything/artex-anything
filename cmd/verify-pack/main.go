// Command verify-pack is the Phase-4 smoke-test gate: before a human
// reviews a generated domain pack, the pack must prove it can run.
//
// Levels (cumulative; the first failure stops the gate and exits 1):
//
//	0  structural    pack.Load + pack.ValidatePack + tool-resolution checks
//	1  provers build every declared prover constructs (provider injected)
//	2  golden run    a real task through the engine loop against -workdir;
//	                 PASS iff reason=goal_met with goals_met >= 1
//
// After a passing level, the pack is presented as a DIFF against the
// exemplar (-exemplar, default examples/dev): unified diff of pack.yaml,
// per-file summary of prompts/ — review the delta, not the artifact.
//
// Typical Phase-4 demo arc (repo root):
//
//	# generate a draft pack, then gate it structurally + at prover level
//	go run ./cmd/wizard -answers examples/surveys/content-marketing.yaml -out my-pack
//	go run ./cmd/verify-pack -pack my-pack -level 1
//
//	# full smoke: real golden run against a genuinely broken repo copy
//	go run ./cmd/verify-pack -pack examples/dev -level 2 \
//	  -workdir examples/dev/testdata/tinyrepo \
//	  -goal "Make \`go test ./...\` pass in the target repository."
//
// Environment: ANTHROPIC_AUTH_TOKEN, ANTHROPIC_BASE_URL, optional
// ARTEX_MODEL (or -model). Level 2 needs a working provider.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/artex-anything/artex-anything/engine"
)

func main() {
	packDir := flag.String("pack", "", "domain pack directory under test (required)")
	level := flag.Int("level", 1, "gate level: 0 structural, 1 provers build, 2 golden run (cumulative)")
	workDir := flag.String("workdir", "", "target repository for the level-2 golden run")
	goal := flag.String("goal", "Make `go test ./...` pass in the target repository.", "level-2 task goal")
	model := flag.String("model", os.Getenv("ARTEX_MODEL"),
		"model id (default ARTEX_MODEL, else "+engine.DefaultModel+")")
	sqlitePath := flag.String("sqlite",
		filepath.Join(os.TempDir(), fmt.Sprintf("artex-verify-%d.db", time.Now().UnixNano())),
		"level-2 sqlite database path (default: fresh temp file)")
	timeout := flag.Duration("timeout", 20*time.Minute, "wall-clock budget for the level-2 run")
	exemplar := flag.String("exemplar", "",
		"exemplar pack directory for the review diff (default: $ARTEX_PACK_DIR, else ./examples/dev; \"-\" skips the diff)")
	diffOut := flag.String("diff-out", "", "write the full exemplar diff to this file (default: summary only)")
	flag.Parse()

	if *packDir == "" {
		fmt.Fprintln(os.Stderr, "verify-pack: -pack is required (the domain pack directory under test)")
		os.Exit(1)
	}

	// "-" is the explicit skip sentinel; anything else (including empty)
	// resolves like every other default: flag > $ARTEX_PACK_DIR >
	// ./examples/dev under the working directory — never the binary's source
	// location, which an installed binary does not have.
	if *exemplar == "-" {
		*exemplar = ""
	} else {
		exPath, err := resolveDefaultDir(*exemplar, "ARTEX_PACK_DIR", filepath.Join("examples", "dev"))
		if err != nil {
			fmt.Fprintf(os.Stderr, "verify-pack: resolving -exemplar: %v\n", err)
			os.Exit(1)
		}
		*exemplar = exPath
	}
	if *exemplar != "" {
		if abs, err := filepath.Abs(*exemplar); err == nil {
			*exemplar = abs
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
		Stdout:   os.Stdout,
	}

	rep, err := Run(context.Background(), opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "verify-pack: %v\n", err)
		os.Exit(1)
	}

	if rep.Pass && opts.Exemplar != "" {
		full := presentDiff(os.Stdout, opts.Exemplar, opts.PackDir)
		if opts.DiffOut != "" {
			if werr := os.WriteFile(opts.DiffOut, []byte(full), 0o644); werr != nil {
				fmt.Fprintf(os.Stderr, "verify-pack: writing -diff-out %s: %v\n", opts.DiffOut, werr)
			} else {
				fmt.Printf("verify-pack: full diff written to %s\n", opts.DiffOut)
			}
		}
	}

	if !rep.Pass {
		os.Exit(1)
	}
}

// resolveDefaultDir resolves a directory argument: an explicit (flag) value
// wins, then the environment variable, then defaultRel relative to the
// current working directory. Same contract as cmd/golden: defaults come from
// the environment and the cwd, never from runtime.Caller — installed
// binaries have no source tree (pass flags or set the environment).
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
