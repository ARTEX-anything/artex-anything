// Command artex is the consolidated ARTEX-anything CLI. One binary, seven
// subcommands:
//
//	artex init        seed ~/.artex (dirs, config.json, packs/dev exemplar)
//	artex run         drive one golden task through the engine (-json for scripting)
//	artex wizard      static questionnaire -> draft domain pack
//	artex interview   agentic LLM interview -> draft domain pack
//	artex verify      smoke-test gate for a domain pack (levels 0/1/2)
//	artex serve       HTTP server + API (wired via the serveFn seam)
//	artex version     print the build version
//
// It absorbs the four Phase 2-4 CLIs (cmd/golden, cmd/wizard,
// cmd/interview, cmd/verify-pack) with flag-compatible subcommands; see
// each subcommand's file for the flag map against its predecessor.
//
// Configuration resolves through internal/config: defaults <
// <DataDir>/config.json < ARTEX_* environment < command-line flags.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

// exitError carries a non-default process exit code from a subcommand back
// to main (usage errors exit 2; run failures keep the plain error path's
// exit 1).
type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

// command is one artex subcommand: a name, a one-line summary for the
// top-level usage, and the entry point. Entry points return an error; the
// dispatch maps flag.ErrHelp to exit 0 (asking for help succeeded) and any
// other error to exit 1 unless it carries an exitError code.
type command struct {
	name    string
	summary string
	run     func(args []string) error
}

// commands is the dispatch table — the subcommand inventory in usage order.
var commands = []command{
	{"init", "create the artex data directory and seed the dev pack", runInit},
	{"run", "run one golden task through the engine on a target repo", runRun},
	{"wizard", "questionnaire-driven draft domain pack generator", runWizard},
	{"interview", "agentic LLM interview -> draft domain pack", runInterview},
	{"verify", "smoke-test gate for a domain pack (levels 0/1/2)", runVerify},
	{"serve", "run the artex HTTP server + API", runServe},
	{"version", "print the artex version", runVersion},
}

func main() {
	os.Exit(mainExit(os.Args[1:]))
}

// mainExit dispatches one invocation and returns the process exit code.
func mainExit(args []string) int {
	if len(args) == 0 {
		usage(os.Stderr)
		fmt.Fprintln(os.Stderr, "artex: a subcommand is required (see the usage above)")
		return 2
	}
	name, rest := args[0], args[1:]
	for _, c := range commands {
		if c.name != name {
			continue
		}
		err := c.run(rest)
		switch {
		case err == nil:
			return 0
		case errors.Is(err, flag.ErrHelp):
			return 0 // -h: the flag package printed the subcommand usage
		default:
			var ee *exitError
			if errors.As(err, &ee) {
				fmt.Fprintln(os.Stderr, ee.msg)
				return ee.code
			}
			fmt.Fprintf(os.Stderr, "artex %s: %v\n", name, err)
			return 1
		}
	}
	usage(os.Stderr)
	fmt.Fprintf(os.Stderr, "artex: unknown command %q\n", name)
	return 2
}

// usage prints the subcommand inventory. The command table is the single
// source of truth (mirrored by the dispatch tests).
func usage(w io.Writer) {
	fmt.Fprintf(w, "artex %s — ARTEX-anything CLI\n\nUsage:\n  artex <command> [flags]\n\nCommands:\n", Version)
	for _, c := range commands {
		fmt.Fprintf(w, "  %-9s %s\n", c.name, c.summary)
	}
	fmt.Fprintf(w, "\nRun \"artex <command> -h\" for a command's flags.\n")
}

// runVersion prints the build version. Release builds inject it with
// -ldflags "-X .../cmd/artex.Version=<tag>" (scripts/build.sh does this);
// source builds report "dev".
func runVersion(args []string) error {
	fs := newFlagSet("version")
	if err := fs.Parse(args); err != nil {
		return err
	}
	fmt.Printf("artex %s\n", Version)
	return nil
}
