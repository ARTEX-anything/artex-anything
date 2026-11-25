// Command interview runs the Phase-4 agentic surveyor: an LLM agent that
// interviews the user about a domain (or works from a -description seed)
// and produces a validated wizard.Answers survey, from which it generates a
// draft domain pack (wizard.Generate) and validates it
// (pack.ValidatePack). The Phase-3 static wizard (cmd/wizard) fills the
// same frozen Answers schema; the two are interchangeable downstream.
//
// Usage:
//
//	interview                                   # interactive interview
//	interview -description "triage bug reports" # seeded, still interactive
//	interview -non-interactive -description "..." # no user attached: the
//	                                              # surveyor defaults for itself
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/pack"
	"github.com/artex-anything/artex-anything/wizard"
	"gopkg.in/yaml.v3"
)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, "interview:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer, stdin io.Reader) error {
	fs := flag.NewFlagSet("interview", flag.ContinueOnError)
	description := fs.String("description", "", "seed description of the domain (optional interactively; required with -non-interactive)")
	inPath := fs.String("in", "", "path to read the user's replies from (default stdin)")
	outPath := fs.String("out", "", "path to write the interview transcript + answers YAML (default stdout)")
	nonInteractive := fs.Bool("non-interactive", false, "run without a user attached; the surveyor chooses sensible defaults itself")
	model := fs.String("model", "", "LLM model (default $ARTEX_MODEL, then the engine default)")
	outDir := fs.String("out-dir", "generated-pack", "output directory for the generated draft pack")
	maxQuestions := fs.Int("max-questions", wizard.DefaultMaxRounds, "hard cap on ask_user questions per interview")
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

	m := *model
	if m == "" {
		m = os.Getenv("ARTEX_MODEL")
	}
	if m == "" {
		m = engine.DefaultModel
	}
	provider, err := engine.ProviderFromEnv(m)
	if err != nil {
		return fmt.Errorf("building LLM provider: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	surveyor := wizard.NewSurveyor(provider,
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

	// The survey document is the reviewable artifact: print it and persist it
	// next to the pack (never inside it), exactly like the static wizard, so
	// it can be diffed, hand-edited, and replayed via cmd/wizard -answers.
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

	// The one canonical review checklist (shared with cmd/wizard); the
	// generator persists the same list in <out-dir>/REVIEW.md.
	wizard.PrintReviewChecklist(stdout, *outDir)
	return nil
}
