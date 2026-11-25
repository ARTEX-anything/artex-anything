// Command wizard runs the Phase-3 setup wizard: it conducts the
// questionnaire (interactive) or reads a saved answers file
// (non-interactive, -answers), generates a draft domain pack, validates the
// result with pack.ValidatePack, and prints the human review checklist.
//
// Usage:
//
//	wizard                                   # interactive
//	wizard -answers my.answers.yaml -out out # replay a saved session
//	wizard -yes                              # interactive, skip confirmation
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/artex-anything/artex-anything/pack"
	"github.com/artex-anything/artex-anything/wizard"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "wizard:", err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("wizard", flag.ContinueOnError)
	answersPath := fs.String("answers", "", "path to a saved answers YAML file (non-interactive mode)")
	outDir := fs.String("out", "generated-pack", "output pack directory")
	yes := fs.Bool("yes", false, "skip the final generate confirmation")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var answers *wizard.Answers
	if *answersPath != "" {
		var err error
		answers, err = wizard.LoadAnswers(*answersPath)
		if err != nil {
			return err
		}
	} else {
		var err error
		if *yes {
			answers, err = wizard.RunInteractiveNoConfirm(os.Stdin, os.Stdout)
		} else {
			answers, err = wizard.RunInteractive(os.Stdin, os.Stdout)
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
	fmt.Fprintf(os.Stdout, "Answers saved to %s\n", answersFile)

	// Phase-3 generation lives in wizard/generate.go (templates embedded
	// there). This is the only line in this tree that references it.
	if err := wizard.Generate(answers, *outDir); err != nil {
		return fmt.Errorf("generating pack into %s: %w", *outDir, err)
	}

	if err := pack.ValidatePack(*outDir); err != nil {
		return fmt.Errorf("generated pack in %s failed validation:\n%v\n\nFix the answers (%s) and rerun", *outDir, err, filepath.Clean(answersFile))
	}

	// The one canonical review checklist (shared with cmd/interview); the
	// generator persists the same list to <out>/REVIEW.md.
	wizard.PrintReviewChecklist(os.Stdout, *outDir)
	return nil
}
