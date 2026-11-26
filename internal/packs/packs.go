// Package packs resolves pack references under a PacksDir (the pack bundle
// root) — the one canonical resolver for "which pack did the caller mean".
//
// Identity decision (CP4 integration fix, coordinator ruling): a pack's
// identity is the `name` field of its pack.yaml; directories are storage
// locations only. The seeded layout makes the distinction load-bearing —
// `artex init` seeds PacksDir/dev whose manifest says `name: software-dev` —
// so a UI that sends the manifest name and a CLI that sends the directory
// name must both resolve to the same bundle.
//
// Resolution order (Resolve):
//
//  1. exact directory-name match — back-compat for `artex run -pack dev`
//     and hand-authored bundles whose dir happens to equal the yaml name;
//  2. scan the PacksDir, load every pack.yaml, match by `name` — the
//     canonical identity path (what the UI sends);
//  3. otherwise an instructive error listing every available pack by both
//     name and directory.
//
// Refs are plain path elements: anything containing a separator or "."/".."
// is rejected (callers with a real filesystem path — cmd/artex's -pack —
// keep their own path handling and only fall back here for bare names).
package packs

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/artex-anything/artex-anything/pack"
)

// Sentinel errors (errors.Is-able); the detailed message carries the ref,
// the PacksDir, and — for ErrNotFound — the available packs.
var (
	// ErrNotFound — no bundle directory or manifest name matches the ref.
	ErrNotFound = errors.New("packs: unknown pack")
	// ErrBadPack — a matching bundle exists but its manifest fails to load.
	ErrBadPack = errors.New("packs: pack failed to load")
	// ErrAmbiguous — several bundles declare the same manifest name.
	ErrAmbiguous = errors.New("packs: pack name is ambiguous")
	// ErrBadRef — the ref is empty or not a plain path element.
	ErrBadRef = errors.New("packs: invalid pack reference")
)

// Entry is one pack bundle found under a PacksDir.
type Entry struct {
	// Dir is the bundle directory (absolute).
	Dir string
	// Name is the manifest `name` ("" when the manifest failed to load).
	Name string
	// Err is the manifest load failure (nil for loadable bundles).
	Err error
}

// Label renders the entry for error messages: "name (dir x)".
func (e Entry) Label() string {
	if e.Name == "" {
		return fmt.Sprintf("(unloaded) dir %s", filepath.Base(e.Dir))
	}
	return fmt.Sprintf("%s (dir %s)", e.Name, filepath.Base(e.Dir))
}

// NotFoundError reports a ref with no match, listing what IS available so
// the caller (HTTP 404, CLI stderr) can self-correct.
type NotFoundError struct {
	Ref       string
	PacksDir  string
	Available []Entry
}

func (e *NotFoundError) Error() string {
	if len(e.Available) == 0 {
		return fmt.Sprintf("no pack matches %q: no bundles under %s", e.Ref, e.PacksDir)
	}
	labels := make([]string, 0, len(e.Available))
	for _, a := range e.Available {
		labels = append(labels, a.Label())
	}
	return fmt.Sprintf("no pack matches %q — available packs: %s", e.Ref, strings.Join(labels, ", "))
}

// Unwrap ties the detailed error to the ErrNotFound sentinel.
func (e *NotFoundError) Unwrap() error { return ErrNotFound }

// List scans packsDir for pack bundles (directories containing a pack.yaml)
// and loads each manifest. Load failures are returned as entries with Err
// set (the packs page lists broken bundles too); a missing PacksDir yields
// no entries.
func List(packsDir string) []Entry {
	entries, err := os.ReadDir(packsDir)
	if err != nil {
		return nil
	}
	var out []Entry
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(packsDir, e.Name())
		if _, err := os.Stat(filepath.Join(dir, "pack.yaml")); err != nil {
			continue
		}
		entry := Entry{Dir: dir}
		p, err := pack.Load(dir)
		if err != nil {
			entry.Err = err
		} else {
			entry.Name = p.Name
		}
		out = append(out, entry)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dir < out[j].Dir })
	return out
}

// Resolve resolves one pack reference to its loaded manifest and bundle
// directory: exact directory-name match first, then a manifest-name scan.
// The returned dir is always an absolute bundle directory under packsDir.
func Resolve(packsDir, ref string) (*pack.Pack, string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return nil, "", fmt.Errorf("%w: empty pack reference", ErrBadRef)
	}
	if ref != filepath.Base(ref) || ref == "." || ref == ".." || strings.HasPrefix(ref, "~") {
		return nil, "", fmt.Errorf("%w: %q is not a pack name (want the pack.yaml name, or a bundle directory under %s)", ErrBadRef, ref, packsDir)
	}

	// 1. Exact directory-name match — back-compat for `artex run -pack dev`
	// (the seeded bundle is stored under a directory that may differ from
	// the manifest name).
	dir := filepath.Join(packsDir, ref)
	if _, err := os.Stat(filepath.Join(dir, "pack.yaml")); err == nil {
		p, err := pack.Load(dir)
		if err != nil {
			return nil, "", fmt.Errorf("%w: dir %s: %w", ErrBadPack, ref, err)
		}
		return p, dir, nil
	}

	// 2. Canonical identity: match by the manifest `name`.
	var matches []Entry
	for _, entry := range List(packsDir) {
		if entry.Err == nil && entry.Name == ref {
			matches = append(matches, entry)
		}
	}
	switch len(matches) {
	case 1:
		p, err := pack.Load(matches[0].Dir)
		if err != nil {
			return nil, "", fmt.Errorf("%w: %s: %w", ErrBadPack, matches[0].Label(), err)
		}
		return p, matches[0].Dir, nil
	case 0:
		return nil, "", &NotFoundError{Ref: ref, PacksDir: packsDir, Available: List(packsDir)}
	default:
		labels := make([]string, 0, len(matches))
		for _, m := range matches {
			labels = append(labels, m.Label())
		}
		return nil, "", fmt.Errorf("%w: %q is declared by %d bundles: %s", ErrAmbiguous, ref, len(matches), strings.Join(labels, ", "))
	}
}
