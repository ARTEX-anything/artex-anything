package main

// Tests for the exemplar-vs-target review diff engine (verify_diff.go,
// ported verbatim from cmd/verify-pack's diff.go; these tests ported with
// it, expectations unchanged).

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func diffLines(s string) []string {
	return strings.Split(strings.TrimRight(s, "\n"), "\n")
}

func TestLineDiffIdentical(t *testing.T) {
	a := diffLines("one\ntwo\nthree")
	ops := lineDiff(a, a)
	if added, removed := diffCounts(ops); added != 0 || removed != 0 {
		t.Fatalf("identical inputs produced +%d/-%d ops", added, removed)
	}
	if hunks := splitHunks(ops, 3); len(hunks) != 0 {
		t.Fatalf("identical inputs produced %d hunks, want 0", len(hunks))
	}
}

func TestLineDiffKnownChange(t *testing.T) {
	a := diffLines("alpha\nbeta\ngamma\ndelta\nepsilon")
	b := diffLines("alpha\nbeta\nGAMMA\ndelta\nepsilon\nzeta")
	ops := lineDiff(a, b)
	added, removed := diffCounts(ops)
	if added != 2 || removed != 1 { // gamma→GAMMA counts -1/+1, zeta +1
		t.Fatalf("counts = +%d/-%d, want +2/-1", added, removed)
	}
	got := renderUnified("x", "y", ops, 1)
	want := strings.Join([]string{
		"--- a/x",
		"+++ b/y",
		"@@ -2,4 +2,5 @@",
		" beta",
		"-gamma",
		"+GAMMA",
		" delta",
		" epsilon",
		"+zeta",
		"",
	}, "\n")
	if got != want {
		t.Fatalf("unified diff:\n%s\nwant:\n%s", got, want)
	}
}

func TestSplitHunksMergesCloseChanges(t *testing.T) {
	// Changes two lines apart share context, so they must merge into one hunk.
	a := diffLines("l1\nl2\nl3\nl4\nl5\nl6\nl7")
	b := diffLines("L1\nl2\nl3\nl4\nl5\nl6\nL7")
	ops := lineDiff(a, b)
	hunks := splitHunks(ops, 3)
	if len(hunks) != 1 {
		t.Fatalf("close changes produced %d hunks, want 1 (merged through context)", len(hunks))
	}
	// Changes far apart stay separate hunks.
	c := diffLines("A1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\nl11\nl12")
	d := diffLines("a1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\nl11\nB12")
	hunks = splitHunks(lineDiff(c, d), 1)
	if len(hunks) != 2 {
		t.Fatalf("distant changes produced %d hunks, want 2", len(hunks))
	}
}

// A giant generated pack.yaml (here: 10k lines on each side, differing in a
// handful of lines) must not blow the O(n*m) LCS allocation: presentDiff
// degrades to a "too large to diff" summary block and still completes fast.
func TestPresentDiffTooLargeDegrades(t *testing.T) {
	root := t.TempDir()
	exemplar := filepath.Join(root, "exemplar")
	target := filepath.Join(root, "target")
	if err := os.MkdirAll(exemplar, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0o755); err != nil {
		t.Fatal(err)
	}
	// 10k lines each, differing sparsely (5 scattered changed lines).
	bigFile := func(first bool) string {
		var b strings.Builder
		b.WriteString("name: demo\n")
		for i := 0; i < 9999; i++ {
			line := fmt.Sprintf("description: filler line %d unchanged\n", i)
			if i%2000 == 7 { // sparse edits on one side only
				line = fmt.Sprintf("description: filler line %d EDITED-%s\n", i, map[bool]string{true: "A", false: "B"}[first])
			}
			b.WriteString(line)
		}
		return b.String()
	}
	if err := os.WriteFile(filepath.Join(exemplar, "pack.yaml"), []byte(bigFile(true)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "pack.yaml"), []byte(bigFile(false)), 0o644); err != nil {
		t.Fatal(err)
	}

	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		done <- presentDiff(&buf, exemplar, target)
	}()
	var out string
	select {
	case out = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("presentDiff did not complete within 2s on two 10k-line files (unbounded LCS)")
	}
	if !strings.Contains(out, "too large to diff") {
		t.Fatalf("degraded report must carry the too-large marker, got:\n%.400s", out)
	}
}

func TestPresentDiffExemplarMissing(t *testing.T) {
	var buf bytes.Buffer
	pack := t.TempDir()
	out := presentDiff(&buf, filepath.Join(t.TempDir(), "no-such-exemplar"), pack)
	if !strings.Contains(out, "REVIEW.md") {
		t.Fatalf("missing exemplar should point at the pack's REVIEW.md, got: %s", out)
	}
	if buf.String() != out {
		t.Fatalf("presentDiff must write the report to out")
	}
}

func TestPresentDiffReportsDeltaAndCap(t *testing.T) {
	root := t.TempDir()
	exemplar := filepath.Join(root, "exemplar")
	target := filepath.Join(root, "target")
	for _, dir := range []string{filepath.Join(exemplar, "prompts"), filepath.Join(target, "prompts")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	exYAML := "name: demo\nversion: 0.1.0\nroles:\n  - planner\n  - worker\n"
	tgYAML := "name: demo\nversion: 0.1.0\ndescription: added\ndescription2: more\nroles:\n  - planner\n  - worker\n  - main\n"
	if err := os.WriteFile(filepath.Join(exemplar, "pack.yaml"), []byte(exYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "pack.yaml"), []byte(tgYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(exemplar, "prompts", "planner.md"), []byte("doctrine A\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "prompts", "planner.md"), []byte("doctrine A changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "prompts", "worker.md"), []byte("new doctrine\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	out := presentDiff(&buf, exemplar, target)
	if !strings.Contains(out, "Review the diff, not the artifact") {
		t.Fatalf("report must carry the review header, got:\n%s", out)
	}
	if !strings.Contains(out, "+description: added") {
		t.Fatalf("report must show the pack.yaml delta, got:\n%s", out)
	}
	if !strings.Contains(out, "prompts/planner.md: 2 line(s) changed (+1/-1)") {
		t.Fatalf("report must summarize the prompts delta, got:\n%s", out)
	}
	if !strings.Contains(out, "prompts/worker.md: new in target pack (1 lines)") {
		t.Fatalf("report must flag target-only prompt files, got:\n%s", out)
	}
	if buf.String() != out {
		t.Fatalf("presentDiff must write the report to out")
	}

	// The cap: a big delta truncates the inline print.
	big := &strings.Builder{}
	big.WriteString("name: demo\n")
	for i := 0; i < reviewCapLines+10; i++ {
		big.WriteString("description: filler line\n")
	}
	if err := os.WriteFile(filepath.Join(exemplar, "pack.yaml"), []byte("name: demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "pack.yaml"), []byte(big.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	var capped bytes.Buffer
	presentDiff(&capped, exemplar, target)
	// The cap bounds the diff body (---/+++/@@ headers included), not the
	// summary lines around it. Extract the body between the count line and
	// the truncation marker and count what got printed.
	body := capped.String()
	start := strings.Index(body, "--- a/pack.yaml")
	end := strings.Index(body, "truncated")
	if start < 0 || end < 0 {
		t.Fatalf("capped report must contain the diff body and the truncation marker, got:\n%s", body)
	}
	printed := strings.Count(body[start:end], "\n")
	if printed != reviewCapLines {
		t.Fatalf("printed %d diff lines, want the cap of %d", printed, reviewCapLines)
	}
	if !strings.Contains(body, "more diff lines truncated") {
		t.Fatalf("capped report must say it truncated, got:\n%s", body)
	}
}
