package main

// Tests for the flag/env/cwd default resolution that replaced the old
// runtime.Caller(0) repo-root trick (which only worked for `go run` from a
// source checkout — an installed binary has no source tree).

import (
	"path/filepath"
	"testing"
)

func TestResolveDefaultDirExplicitFlagWins(t *testing.T) {
	// The explicit flag beats the environment.
	t.Setenv("ARTEX_PACK_DIR", t.TempDir())
	got, err := resolveDefaultDir("/some/explicit/pack", "ARTEX_PACK_DIR", filepath.Join("examples", "dev"))
	if err != nil {
		t.Fatalf("resolveDefaultDir: %v", err)
	}
	if got != "/some/explicit/pack" {
		t.Fatalf("got %q, want the explicit flag value", got)
	}
}

func TestResolveDefaultDirEnvUsedWhenNoFlag(t *testing.T) {
	envDir := filepath.Join(t.TempDir(), "from-env")
	t.Setenv("ARTEX_PACK_DIR", envDir)
	got, err := resolveDefaultDir("", "ARTEX_PACK_DIR", filepath.Join("examples", "dev"))
	if err != nil {
		t.Fatalf("resolveDefaultDir: %v", err)
	}
	if got != envDir {
		t.Fatalf("got %q, want $ARTEX_PACK_DIR value %q", got, envDir)
	}
}

func TestResolveDefaultDirCwdRelativeFallback(t *testing.T) {
	// Neither flag nor env: the documented default is <cwd>/<defaultRel>.
	t.Setenv("ARTEX_PACK_DIR", "")
	t.Setenv("ARTEX_WORKDIR", "")
	wd := t.TempDir()
	t.Chdir(wd)
	got, err := resolveDefaultDir("   ", "ARTEX_PACK_DIR", filepath.Join("examples", "dev"))
	if err != nil {
		t.Fatalf("resolveDefaultDir: %v", err)
	}
	want := filepath.Join(wd, "examples", "dev")
	if got != want {
		t.Fatalf("got %q, want cwd-relative %q", got, want)
	}
}

// The whole point of the change: defaults must not depend on where the
// binary was built. Resolve from a cwd that has no examples/dev at all and
// check the returned path is cwd-anchored, not some source-tree path.
func TestResolveDefaultDirIndependentOfSourceTree(t *testing.T) {
	t.Setenv("ARTEX_PACK_DIR", "")
	empty := t.TempDir()
	t.Chdir(empty)
	got, err := resolveDefaultDir("", "ARTEX_PACK_DIR", filepath.Join("examples", "dev"))
	if err != nil {
		t.Fatalf("resolveDefaultDir: %v", err)
	}
	if want := filepath.Join(empty, "examples", "dev"); got != want {
		t.Fatalf("got %q, want it anchored under the cwd %q (got a source-tree path?)", got, want)
	}
}
