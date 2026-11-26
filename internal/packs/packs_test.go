package packs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// seededLayout writes the init-seeded shape: bundle directory "dev" whose
// manifest declares a DIFFERENT name ("software-dev") — the production
// layout that motivated canonical identity (CP4 integration fix).
func seededLayout(t *testing.T, packsDir string) {
	t.Helper()
	writePack(t, filepath.Join(packsDir, "dev"), "software-dev")
}

// writePack writes a minimal loadable pack bundle at dir with the given
// manifest name.
func writePack(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `apiVersion: artex-anything.dev/v1alpha1
name: ` + name + `
version: 0.0.1
description: resolver test pack
domain:
  entities:
    - name: item
      label: Item
      description: one item
      dedupKey: [name]
roles:
  - key: planner
    kind: planner
    maxTurns: 1
  - key: worker
    kind: worker
    maxTurns: 1
  - key: main
    kind: main
`
	if err := os.WriteFile(filepath.Join(dir, "pack.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Regression (the reported UI bug): the UI sends the pack.yaml `name`
// ("software-dev") while the bundle directory is "dev" — resolution by
// manifest name must succeed and land on the seeded bundle.
func TestResolveByYamlName(t *testing.T) {
	packsDir := t.TempDir()
	seededLayout(t, packsDir)

	p, dir, err := Resolve(packsDir, "software-dev")
	if err != nil {
		t.Fatalf("Resolve by yaml name: %v", err)
	}
	if p.Name != "software-dev" {
		t.Errorf("pack name = %q, want software-dev", p.Name)
	}
	if filepath.Base(dir) != "dev" {
		t.Errorf("dir = %q, want the dev bundle", dir)
	}
}

// Back-compat: an exact directory-name match resolves too (`artex run -pack
// dev` keeps working), landing on the same bundle.
func TestResolveByDirName(t *testing.T) {
	packsDir := t.TempDir()
	seededLayout(t, packsDir)

	p, dir, err := Resolve(packsDir, "dev")
	if err != nil {
		t.Fatalf("Resolve by dir name: %v", err)
	}
	if p.Name != "software-dev" {
		t.Errorf("pack name = %q, want software-dev", p.Name)
	}
	if filepath.Base(dir) != "dev" {
		t.Errorf("dir = %q, want dev", dir)
	}
}

// A directory whose name equals its manifest name resolves either way.
func TestResolveDirNameEqualsYamlName(t *testing.T) {
	packsDir := t.TempDir()
	writePack(t, filepath.Join(packsDir, "web-scrape"), "web-scrape")

	for _, ref := range []string{"web-scrape"} {
		p, _, err := Resolve(packsDir, ref)
		if err != nil {
			t.Fatalf("Resolve(%q): %v", ref, err)
		}
		if p.Name != "web-scrape" {
			t.Errorf("pack name = %q, want web-scrape", p.Name)
		}
	}
}

// Unknown ref: the error lists every available pack by BOTH name and dir —
// the instructive part the 404 depends on.
func TestResolveUnknownListsAvailable(t *testing.T) {
	packsDir := t.TempDir()
	seededLayout(t, packsDir)
	writePack(t, filepath.Join(packsDir, "web-scrape"), "web-scrape")

	_, _, err := Resolve(packsDir, "nope")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	msg := err.Error()
	for _, want := range []string{"nope", "software-dev", "dev", "web-scrape"} {
		if !strings.Contains(msg, want) {
			t.Errorf("error message %q does not mention %q", msg, want)
		}
	}
}

// Empty PacksDir: unknown ref errors with no available list (no panic).
func TestResolveNoPacksDir(t *testing.T) {
	packsDir := t.TempDir()
	_, _, err := Resolve(packsDir, "anything")
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if !strings.Contains(err.Error(), "no bundles") {
		t.Errorf("error message = %q, want a no-bundles hint", err.Error())
	}
}

// Bad refs (paths, traversal, empty) are rejected, never resolved onto
// arbitrary filesystem locations.
func TestResolveRejectsBadRefs(t *testing.T) {
	packsDir := t.TempDir()
	for _, ref := range []string{"", "  ", "../escape", "a/b", ".", "..", "/abs"} {
		if _, _, err := Resolve(packsDir, ref); !errors.Is(err, ErrBadRef) {
			t.Errorf("Resolve(%q) err = %v, want ErrBadRef", ref, err)
		}
	}
}

// A bundle whose manifest fails to load: dir-name match reports ErrBadPack.
func TestResolveBadPack(t *testing.T) {
	packsDir := t.TempDir()
	dir := filepath.Join(packsDir, "broken")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pack.yaml"), []byte("apiVersion: wrong\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := Resolve(packsDir, "broken")
	if !errors.Is(err, ErrBadPack) {
		t.Fatalf("err = %v, want ErrBadPack", err)
	}

	// A ref matching nothing while a broken bundle exists lists it as
	// available (unloaded) rather than silently hiding it.
	_, _, err = Resolve(packsDir, "nope")
	if !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "broken") {
		t.Errorf("err = %v, want ErrNotFound mentioning the broken bundle", err)
	}
}

// Two bundles declaring the same manifest name: ambiguous, with both dirs
// in the message (directories are storage; identity must be unique).
func TestResolveAmbiguousName(t *testing.T) {
	packsDir := t.TempDir()
	writePack(t, filepath.Join(packsDir, "copy-a"), "twin")
	writePack(t, filepath.Join(packsDir, "copy-b"), "twin")

	_, _, err := Resolve(packsDir, "twin")
	if !errors.Is(err, ErrAmbiguous) {
		t.Fatalf("err = %v, want ErrAmbiguous", err)
	}
	for _, want := range []string{"copy-a", "copy-b"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error message %q does not mention %q", err.Error(), want)
		}
	}
}

// List returns every bundle (broken ones included) sorted by dir.
func TestListIncludesBrokenBundles(t *testing.T) {
	packsDir := t.TempDir()
	seededLayout(t, packsDir)
	broken := filepath.Join(packsDir, "broken")
	if err := os.MkdirAll(broken, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(broken, "pack.yaml"), []byte("nope: ["), 0o644); err != nil {
		t.Fatal(err)
	}

	entries := List(packsDir)
	if len(entries) != 2 {
		t.Fatalf("List = %d entries, want 2 (%+v)", len(entries), entries)
	}
	if filepath.Base(entries[0].Dir) != "broken" || entries[0].Err == nil || entries[0].Name != "" {
		t.Errorf("broken entry = %+v, want Err set and no name", entries[0])
	}
	if entries[1].Name != "software-dev" || entries[1].Err != nil {
		t.Errorf("seeded entry = %+v, want name software-dev, no Err", entries[1])
	}
}
