package main

// wizard.go — `artex wizard`: the Phase-3 setup wizard (absorbs cmd/wizard;
// its run() logic is ported here unchanged in behavior). It conducts the
// questionnaire (interactive) or reads a saved answers file
// (-answers), generates a draft domain pack, validates the result with
// pack.ValidatePack, and prints the canonical review checklist
// (wizard.PrintReviewChecklist).
//
// Flag map vs cmd/wizard (unchanged):
//
//	-answers  path to a saved answers YAML file (non-interactive mode)
//	-out      output pack directory (default "generated-pack")
//	-yes      skip the final generate confirmation
//
// Usage:
//
//	artex wizard                               # interactive
//	artex wizard -answers my.answers.yaml -out out

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/artex-anything/artex-anything/pack"
	"github.com/artex-anything/artex-anything/wizard"
)

// runWizard implements `artex wizard [-answers <file>] [-out <dir>] [-yes]`.
// stdin/stdout are parameters (interactive streams; tests script them).
func runWizardArgs(args []string, stdout io.Writer, stdin io.Reader) error {
	fs := newFlagSet("wizard")
	answersPath := fs.String("answers", "", "path to a saved answers YAML file (non-interactive mode)")
	outDir := fs.String("out", "generated-pack", "output pack directory")
	yes := fs.Bool("yes", false, "skip the final generate confirmation")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var answers *wizard.Answers
	var err error
	if *answersPath != "" {
		answers, err = wizard.LoadAnswers(*answersPath)
		if err != nil {
			return err
		}
	} else {
		if *yes {
			answers, err = wizard.RunInteractiveNoConfirm(stdin, stdout)
		} else {
			answers, err = wizard.RunInteractive(stdin, stdout)
		}
		if err != nil {
			return err
		}
	}

	// The session is persisted next to the pack (never inside it: a pack
	// directory holds only pack-format files) so it can be diffed, edited
	// by hand, and replayed.
	answersFile := *outDir + ".answers.yaml"
	if err := wizard.SaveAnswers(answers, answersFile); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Answers saved to %s\n", answersFile)

	if err := wizard.Generate(answers, *outDir); err != nil {
		return fmt.Errorf("generating pack into %s: %w", *outDir, err)
	}

	if err := pack.ValidatePack(*outDir); err != nil {
		return fmt.Errorf("generated pack in %s failed validation:\n%v\n\nFix the answers (%s) and rerun", *outDir, err, filepath.Clean(answersFile))
	}

	// The one canonical review checklist (shared with `artex interview`);
	// the generator persists the same list to <out>/REVIEW.md.
	wizard.PrintReviewChecklist(stdout, *outDir)
	return nil
}

// runWizard is the dispatch entry: real stdin/stdout.
func runWizard(args []string) error {
	return runWizardArgs(args, os.Stdout, os.Stdin)
}
