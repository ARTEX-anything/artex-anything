package main

// util.go — helpers shared by the artex subcommands: flag-set construction
// with consistent error handling, the flag > env > cwd directory resolution
// chain inherited from the absorbed CLIs, the pack-directory default chain
// (flag > $ARTEX_PACK_DIR > the init-seeded packs/dev > ./examples/dev), and
// the provider factory (flag > $ARTEX_MODEL > config.json Model >
// engine.DefaultModel).

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/internal/config"
	"github.com/artex-anything/artex-anything/internal/packs"
)

// newFlagSet builds a named flag set with ContinueOnError so main can map
// flag.ErrHelp (a -h invocation) to exit 0, and keeps the usage output on
// stderr (usage is diagnostic; scripts read stdout). The caller registers
// its flags and then calls fs.Parse(args) — registration must precede
// parsing.
func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

// parseFlags parses args on fs, mapping flag.ErrHelp through unchanged
// (mainExit turns it into exit 0).
func parseFlags(fs *flag.FlagSet, args []string) error {
	return fs.Parse(args)
}

// resolveDefaultDir resolves a directory argument: an explicit (flag) value
// wins, then the environment variable, then defaultRel — returned verbatim
// when absolute, else joined under the current working directory. Ported
// from cmd/golden (and cmd/verify-pack's identical copy) with one fix: an
// absolute default (the pack-relative tinyrepo default is absolute whenever
// the pack dir is) must not be filepath.Join'd onto the cwd, which would
// splice an absolute path into a relative one. Defaults come from the
// environment and the cwd, never from runtime.Caller — installed binaries
// have no source tree.
func resolveDefaultDir(val, envKey, defaultRel string) (string, error) {
	if strings.TrimSpace(val) != "" {
		return val, nil
	}
	if env := os.Getenv(envKey); strings.TrimSpace(env) != "" {
		return env, nil
	}
	if filepath.IsAbs(defaultRel) {
		return filepath.Clean(defaultRel), nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Join(wd, defaultRel), nil
}

// resolvePackDir resolves a domain-pack directory for -pack / -exemplar
// style flags: an explicit flag value wins, then $ARTEX_PACK_DIR (the
// legacy env the absorbed CLIs document), then the exemplar pack `artex
// init` seeds into <DataDir>/packs/dev, then ./examples/dev under the cwd
// (source checkouts). An explicit "-" means "no default" (verify's
// -exemplar - skips the diff); callers handle that before calling.
//
// A flag/env value that is not an existing directory is additionally tried
// as a pack reference under PacksDir — the pack.yaml `name` is the
// canonical identity (internal/packs), so `artex run -pack software-dev`
// resolves onto the seeded packs/dev bundle. Unresolvable values are
// returned verbatim (pack.Load reports them clearly).
func resolvePackDir(val string, cfg *config.Config) (string, error) {
	if strings.TrimSpace(val) != "" {
		if dirExists(val) {
			return val, nil
		}
		if _, dir, err := packs.Resolve(cfg.PacksDir(), val); err == nil {
			return dir, nil
		}
		return val, nil
	}
	if env := os.Getenv("ARTEX_PACK_DIR"); strings.TrimSpace(env) != "" {
		if dirExists(env) {
			return env, nil
		}
		if _, dir, err := packs.Resolve(cfg.PacksDir(), env); err == nil {
			return dir, nil
		}
		return env, nil
	}
	if seeded := cfg.PackDir("dev"); dirExists(seeded) {
		return seeded, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.Join(wd, "examples", "dev"), nil
}

// newProvider builds the LLM provider for a subcommand run. Precedence for
// the model: the -model flag, then $ARTEX_MODEL, then config.json's Model,
// then engine.DefaultModel. The API key stays environment-only
// (ANTHROPIC_AUTH_TOKEN — secrets never enter config.json); the endpoint is
// $ANTHROPIC_BASE_URL, else config.json's BaseURL.
//
// This mirrors engine.ProviderFromEnv (whose signature is env-only) with
// the two config-aware extension points filled in; keep the two aligned.
func newProvider(cfg *config.Config, modelFlag string) (llm.Provider, error) {
	model := firstNonEmpty(modelFlag, os.Getenv(config.EnvModel), cfg.Model, engine.DefaultModel)
	baseURL := firstNonEmpty(os.Getenv("ANTHROPIC_BASE_URL"), cfg.BaseURL)
	return llm.NewProvider(llm.Config{
		Format:     llm.FormatAnthropic,
		APIKey:     os.Getenv("ANTHROPIC_AUTH_TOKEN"),
		BaseURL:    baseURL,
		Model:      model,
		MaxRetries: 3,
	})
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// loadConfig loads the configuration for a subcommand. Flags that override
// the config are applied by the caller AFTER this (flags beat env).
func loadConfig() (*config.Config, error) {
	cfg, err := config.Load()
	if err != nil {
		return nil, fmt.Errorf("loading config: %w", err)
	}
	return cfg, nil
}
