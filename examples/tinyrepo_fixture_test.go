package examples

// Conformance pin: the embedded tinyrepo fixture must stay byte-identical
// to the on-disk tree (see tinyrepo_fixture.go for why the content is
// duplicated). When this test fails, copy the changed on-disk files into
// TinyrepoFixture — or the seeded packs/dev workdir silently diverges from
// the fixture every golden run actually exercises.

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTinyrepoFixtureMatchesDisk(t *testing.T) {
	for name, embedded := range TinyrepoFixture {
		b, err := os.ReadFile(filepath.Join("dev", "testdata", "tinyrepo", filepath.FromSlash(name)))
		if err != nil {
			t.Fatalf("reading on-disk fixture %s: %v", name, err)
		}
		if string(b) != embedded {
			t.Errorf("embedded %s diverged from the on-disk fixture; copy the on-disk content into TinyrepoFixture", name)
		}
	}
	if len(TinyrepoFixture) != 3 {
		t.Errorf("fixture has %d files, want 3 (go.mod, calc.go, calc_test.go) — if the on-disk tree gained a file, add it here and re-check the embed story", len(TinyrepoFixture))
	}
}
