package examples

// tinyrepo_fixture.go — the dev pack's golden-run workdir
// (dev/testdata/tinyrepo) as embedded content, so installed `artex`
// binaries seed packs/dev with a working workdir.
//
// Why constants instead of a //go:embed pattern: the fixture is a nested
// module (its own go.mod) under a testdata directory. go:embed cannot reach
// across the nested module's boundary (the parent `all:dev` pattern
// silently skips the subtree), and the go tool never treats packages under
// a testdata directory as importable, so no embed-directive package can
// live there either. The on-disk tree stays the source of truth for
// everything that reads it from disk (go run ./cmd/golden's default
// workdir, `go test` inside the workdir); TestTinyrepoFixtureMatchesDisk
// pins this embedded copy to it byte-for-byte, so drift is a test failure,
// not a silent divergence.

// TinyrepoFixture is the fixture's file content, keyed by path relative to
// the tinyrepo root. Treated as read-only.
var TinyrepoFixture = map[string]string{
	"go.mod": `module tinyrepo

go 1.26
`,
	"calc.go": `package tinyrepo

// Sum returns the sum of a and b.
func Sum(a, b int) int {
	return a + b
}
`,
	"calc_test.go": `package tinyrepo

import "testing"

func TestSum(t *testing.T) {
	if got := Sum(2, 3); got != 5 {
		t.Errorf("Sum(2, 3) = %d, want 5", got)
	}
}

func TestSumZero(t *testing.T) {
	if got := Sum(0, 0); got != 0 {
		t.Errorf("Sum(0, 0) = %d, want 0", got)
	}
}
`,
}
