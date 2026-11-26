package main

// interview.go — `artex interview`: the Phase-4 agentic surveyor (absorbs
// cmd/interview; its run() logic is ported here unchanged in behavior). An
// LLM agent interviews the user about a domain (or works from a
// -description seed) and produces a validated wizard.Answers survey, from
// which it generates a draft domain pack (wizard.Generate), validates it
// (pack.ValidatePack), and prints the canonical review checklist.
//
// Flag map vs cmd/interview (unchanged):
//
//	-description     seed description of the domain
//	-in              read the user's replies from a file (default stdin)
//	-out             interview transcript + answers YAML file (default stdout)
//	-non-interactive run without a user attached
//	-model           model id (default: $ARTEX_MODEL, else config.json
//	                 Model, else the engine default)
//	-out-dir         output directory for the generated draft pack
//	-max-questions   hard cap on ask_user questions per interview
//	                 (0 = never ask; surveyor defaults everything)
//
// Usage:
//
//	artex interview                                    # interactive
//	artex interview -description "triage bug reports"  # seeded, interactive
//	artex interview -non-interactive -description "..." # no user attached

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/Autumn-27/norma/llm"
	"gopkg.in/yaml.v3"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/internal/config"
	"github.com/artex-anything/artex-anything/pack"
	"github.com/artex-anything/artex-anything/wizard"
)

// runInterviewArgs implements `artex interview`. prov, when non-nil,
// replaces the environment-built provider (tests inject a fake).
func runInterviewArgs(args []string, stdout io.Writer, stdin io.Reader, prov llm.Provider) error {
	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	fs := newFlagSet("interview")
	description := fs.String("description", "", "seed description of the domain (optional interactively; required with -non-interactive)")
	inPath := fs.String("in", "", "path to read the user's replies from (default stdin)")
	outPath := fs.String("out", "", "path to write the interview transcript + answers YAML (default stdout)")
	nonInteractive := fs.Bool("non-interactive", false, "run without a user attached; the surveyor chooses sensible defaults itself")
	model := flagModel(fs)
	outDir := fs.String("out-dir", "generated-pack", "output directory for the generated draft pack")
	maxQuestions := fs.Int("max-questions", wizard.DefaultMaxRounds, "hard cap on ask_user questions per interview (0 = never ask; the surveyor defaults everything and notes its assumptions)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var in io.Reader = stdin
	if *inPath != "" {
		f, err := os.Open(*inPath)
		if err != nil {
			return err
		}
		defer f.Close()
		in = f
	}
	var out io.Writer = stdout
	if *outPath != "" {
		f, err := os.Create(*outPath)
		if err != nil {
			return err
		}
		defer f.Close()
		out = f
	}

	if prov == nil {
		prov, err = newProvider(cfg, *model)
		if err != nil {
			return fmt.Errorf("building LLM provider: %w", err)
		}
	}
	m := firstNonEmpty(*model, os.Getenv(config.EnvModel), cfg.Model, engine.DefaultModel)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	surveyor := wizard.NewSurveyor(prov,
		wizard.WithModel(m),
		wizard.WithMaxRounds(*maxQuestions))
	answers, err := surveyor.Survey(ctx, wizard.SurveyIO{
		In:          in,
		Out:         out,
		Interactive: !*nonInteractive,
	}, *description)
	if err != nil {
		return err
	}
	// Input ended mid-interview (EOF): the surveyor finished on defaults.
	// Never let that pass silently — the user must know which answers were
	// never really given.
	if n := surveyor.DisconnectCount(); n > 0 {
		fmt.Fprintf(stdout, "\ninput ended early; defaults were assumed for %d question(s) — review the checklist's Assumptions item\n", n)
	}

	// The survey document is the reviewable artifact: print it and persist
	// it next to the pack (never inside it), exactly like the static
	// wizard, so it can be diffed, hand-edited, and replayed via
	// `artex wizard -answers`.
	answersYAML, err := yaml.Marshal(answers)
	if err != nil {
		return fmt.Errorf("serializing answers: %w", err)
	}
	fmt.Fprintf(out, "\n--- survey answers ---\n%s", answersYAML)

	answersFile := *outDir + ".answers.yaml"
	if err := wizard.SaveAnswers(answers, answersFile); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "\nAnswers saved to %s\n", answersFile)

	if err := wizard.Generate(answers, *outDir); err != nil {
		return fmt.Errorf("generating pack into %s: %w", *outDir, err)
	}
	if err := pack.ValidatePack(*outDir); err != nil {
		return fmt.Errorf("generated pack in %s failed validation:\n%v\n\nFix the answers (%s) and rerun",
			*outDir, err, filepath.Clean(answersFile))
	}

	// The one canonical review checklist (shared with `artex wizard`); the
	// generator persists the same list in <out-dir>/REVIEW.md.
	wizard.PrintReviewChecklist(stdout, *outDir)
	return nil
}

// runInterview is the dispatch entry: real stdin/stdout, env provider.
func runInterview(args []string) error {
	return runInterviewArgs(args, os.Stdout, os.Stdin, nil)
}
