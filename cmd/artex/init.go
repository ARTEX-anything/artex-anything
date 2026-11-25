package main

// init.go — `artex init`: create the data-directory layout and seed the dev
// exemplar pack from the embedded examples/dev tree.
//
// Layout created under <DataDir> (default ~/.artex, see internal/config):
//
//	<DataDir>/config.json          resolved config, 0644 (only if absent)
//	<DataDir>/packs/dev/           the embedded exemplar pack (seeded)
//	<DataDir>/data/                per-pack engine databases (created empty)
//	<DataDir>/auth.json            NOT created here — the server's first-run
//	                               POST /api/auth/init writes it (0600)
//
// Seeding is conservative and idempotent: an existing file is NEVER
// overwritten (the pack may be a user's hand-edited working pack by now);
// re-runs report how many files were skipped. Delete packs/dev (or the
// whole data dir) to re-seed.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/artex-anything/artex-anything/internal/config"
)

// runInit implements `artex init [-data-dir <dir>]`.
func runInit(args []string) error {
	fs := newFlagSet("init")
	dataDir := fs.String("data-dir", "",
		"data directory (default: $ARTEX_DATA_DIR, else "+filepath.Join("~", ".artex")+")")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := loadConfig()
	if err != nil {
		return err
	}
	if *dataDir != "" {
		// Flags beat the env/file layers (documented precedence).
		cfg.DataDir = *dataDir
	}
	if err := cfg.EnsureDirs(); err != nil {
		return err
	}

	written, skipped, err := seedPack(cfg)
	if err != nil {
		return err
	}

	// Create-on-first-use: a config that already exists is left alone (it
	// may carry user edits; init must not clobber them).
	configCreated := true
	if _, statErr := os.Stat(cfg.Path()); errors.Is(statErr, os.ErrNotExist) {
		if err := cfg.Save(); err != nil {
			return err
		}
	} else {
		configCreated = false
	}

	printLayout(os.Stdout, cfg, written, skipped, configCreated)
	return nil
}

// seedPack unpacks the embedded dev pack into PacksDir/dev: the pack
// bundle (examples.Dev, rooted at dev/) plus the tinyrepo workdir overlay
// (tinyrepo.Fixture, rooted at .). It returns the number of files written
// and skipped (already present).
func seedPack(cfg *config.Config) (written, skipped int, err error) {
	target := cfg.PackDir(devPackName)
	if written, skipped, err = seedFS(target, devPackFS, "dev"); err != nil {
		return written, skipped, fmt.Errorf("seeding packs/%s: %w", devPackName, err)
	}
	// The workdir overlay lands under testdata/tinyrepo; its existing files
	// obey the same never-overwrite rule as the pack bundle.
	w, s, err := seedMap(filepath.Join(target, "testdata", "tinyrepo"), devWorkdirFS)
	return written + w, skipped + s, err
}

// seedMap writes a fixed content map (path -> bytes, slash-separated
// relative paths) below root, never overwriting existing files.
func seedMap(root string, files map[string]string) (written, skipped int, err error) {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return 0, 0, err
	}
	for rel, content := range files {
		outPath := filepath.Join(root, filepath.FromSlash(rel))
		if _, statErr := os.Stat(outPath); statErr == nil {
			skipped++
			continue
		}
		if err := os.WriteFile(outPath, []byte(content), 0o644); err != nil {
			return written, skipped, err
		}
		written++
	}
	return written, skipped, nil
}

// seedFS writes every file of fsys under dir onto disk below root (dirs
// 0755, files 0644), never overwriting existing files.
func seedFS(root string, fsys fs.FS, dir string) (written, skipped int, err error) {
	err = fs.WalkDir(fsys, dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, relErr := filepath.Rel(dir, path)
		if relErr != nil {
			return relErr
		}
		outPath := filepath.Join(root, filepath.FromSlash(rel))
		if d.IsDir() {
			return os.MkdirAll(outPath, 0o755)
		}
		if _, statErr := os.Stat(outPath); statErr == nil {
			skipped++
			return nil
		}
		b, readErr := fs.ReadFile(fsys, path)
		if readErr != nil {
			return readErr
		}
		if writeErr := os.WriteFile(outPath, b, 0o644); writeErr != nil {
			return writeErr
		}
		written++
		return nil
	})
	return written, skipped, err
}

// printLayout reports the resolved layout: what a user (and CI) can rely on
// after init, with the paths each other subcommand derives from it.
func printLayout(w io.Writer, cfg *config.Config, written, skipped int, configCreated bool) {
	fmt.Fprintf(w, "artex: data directory %s\n", cfg.DataDir)
	fmt.Fprintf(w, "  config:   %s", cfg.Path())
	if configCreated {
		fmt.Fprint(w, " (created)\n")
	} else {
		fmt.Fprint(w, " (kept: already exists)\n")
	}
	fmt.Fprintf(w, "  packs:    %s\n", cfg.PacksDir())
	fmt.Fprintf(w, "  pack dev: %s — %d file(s) written, %d skipped (existing files are never overwritten)\n",
		cfg.PackDir(devPackName), written, skipped)
	fmt.Fprintf(w, "  db:       %s (per-pack; created by artex run/verify)\n", cfg.DBPath(devPackName))
	fmt.Fprintf(w, "  auth:     %s (created by `artex serve` first-run setup)\n", cfg.AuthPath())
	fmt.Fprintf(w, "\nTry: artex run -goal \"Make `go test ./...` pass in the target repository.\"\n")
}
