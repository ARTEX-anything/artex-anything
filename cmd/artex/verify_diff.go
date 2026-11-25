package main

// verify_diff.go — exemplar diff presentation (Phase 4 review aid; ported
// verbatim from cmd/verify-pack/diff.go — the finalizer deletes the
// original): the human
// reviews a DIFF against the exemplar pack, not from-scratch artifacts.
// Everything unchanged from the exemplar is already validated, so the
// report leads with the delta: a unified diff of pack.yaml (LCS-based line
// diff, no new dependencies) plus a per-file summary of the prompts/
// doctrine delta (full text diffs of prompts are noise at review time —
// the summary names which files differ and by how much).

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// diffOp is one line-level diff operation. kind is '-' (removed from a),
// '+' (added in b), or ' ' (common context).
type diffOp struct {
	kind byte
	text string
}

// Diff-size guard: lineDiff's LCS table is O(len(a)*len(b)) memory — a
// generated 10k-line file pair would allocate ~800 MB (and 40k x 40k would
// want ~13 GB). Past these bounds the diff degrades to a summary block
// (sizes, line counts, first/last changed lines) instead of allocating.
const (
	// maxDiffCells caps the n*m LCS table.
	maxDiffCells = 4_000_000
	// maxDiffLines caps each side's line count outright.
	maxDiffLines = 4000
	// degradedSampleLines is how many first/last changed lines the degraded
	// summary quotes from each side.
	degradedSampleLines = 3
	// degradedLinePreview caps the width of a quoted changed line.
	degradedLinePreview = 100
)

// tooLargeToDiff reports whether an LCS line diff of a against b would
// allocate an impractically large table (see the diff-size guard above).
func tooLargeToDiff(a, b []string) bool {
	if len(a) > maxDiffLines || len(b) > maxDiffLines {
		return true
	}
	return len(a)*len(b) > maxDiffCells
}

// changedRegion locates the differing middle of a and b by trimming the
// common prefix and suffix (O(n) time, no allocation) — the degraded stand-in
// for the LCS when the full table is out of budget. Returned ranges are
// [lo,hi) line indexes covering every line not shared by straight
// alignment; identical inputs yield empty ranges.
func changedRegion(a, b []string) (aLo, aHi, bLo, bHi int) {
	n, m := len(a), len(b)
	for aLo < n && bLo < m && a[aLo] == b[bLo] {
		aLo++
		bLo++
	}
	aHi, bHi = n, m
	for aHi > aLo && bHi > bLo && a[aHi-1] == b[bHi-1] {
		aHi--
		bHi--
	}
	return aLo, aHi, bLo, bHi
}

// previewLine clips a quoted line to degradedLinePreview columns.
func previewLine(s string) string {
	if len(s) > degradedLinePreview {
		return s[:degradedLinePreview] + "..."
	}
	return s
}

// fileSize returns the size of path in bytes, or 0 when it cannot be stated.
func fileSize(path string) int64 {
	fi, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// degradedDiffSummary renders the "too large to diff" block: file sizes and
// line counts, plus the first and last few lines of the changed region
// (identified by content alignment, not an LCS — the whole point is to skip
// the O(n*m) table). Callers print it where the unified diff would go.
func degradedDiffSummary(aName string, aBytes int64, a []string, bName string, bBytes int64, b []string) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "  %s: %d line(s), %d bytes\n", aName, len(a), aBytes)
	fmt.Fprintf(&sb, "  %s: %d line(s), %d bytes\n", bName, len(b), bBytes)
	aLo, aHi, bLo, bHi := changedRegion(a, b)
	if aLo == aHi && bLo == bHi {
		sb.WriteString("  line-identical under prefix/suffix alignment; nothing to summarize\n")
		return sb.String()
	}
	fmt.Fprintf(&sb,
		"  TOO LARGE TO DIFF: %d x %d lines exceeds the %d-cell LCS budget; changed region a[%d:%d] b[%d:%d]\n",
		len(a), len(b), maxDiffCells, aLo, aHi, bLo, bHi)
	sample := func(label string, lines []string, lo, hi int) {
		first := hi - lo
		if first > degradedSampleLines {
			first = degradedSampleLines
		}
		fmt.Fprintf(&sb, "  %s — first %d changed line(s):\n", label, first)
		for i := lo; i < lo+first; i++ {
			fmt.Fprintf(&sb, "    %s\n", previewLine(lines[i]))
		}
		if hi-lo > 2*degradedSampleLines {
			sb.WriteString("    ...\n")
			fmt.Fprintf(&sb, "  %s — last %d changed line(s):\n", label, degradedSampleLines)
			for i := hi - degradedSampleLines; i < hi; i++ {
				fmt.Fprintf(&sb, "    %s\n", previewLine(lines[i]))
			}
		} else if hi-lo > first {
			fmt.Fprintf(&sb, "  %s — remaining changed line(s):\n", label)
			for i := lo + first; i < hi; i++ {
				fmt.Fprintf(&sb, "    %s\n", previewLine(lines[i]))
			}
		}
	}
	if aLo < aHi {
		sample("a/"+aName, a, aLo, aHi)
	}
	if bLo < bHi {
		sample("b/"+bName, b, bLo, bHi)
	}
	return sb.String()
}

// lineDiff computes an LCS-based line diff of a against b. O(len(a)*len(b))
// time and memory — callers must stay under tooLargeToDiff (the guards in
// presentDiff/promptsDelta degrade to a summary instead of calling this).
func lineDiff(a, b []string) []diffOp {
	n, m := len(a), len(b)
	// lcs[i][j] = length of the LCS of a[i:] and b[j:].
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			switch {
			case a[i] == b[j]:
				lcs[i][j] = lcs[i+1][j+1] + 1
			case lcs[i+1][j] >= lcs[i][j+1]:
				lcs[i][j] = lcs[i+1][j]
			default:
				lcs[i][j] = lcs[i][j+1]
			}
		}
	}
	ops := make([]diffOp, 0, n+m)
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i]})
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			ops = append(ops, diffOp{'-', a[i]})
			i++
		default:
			ops = append(ops, diffOp{'+', b[j]})
			j++
		}
	}
	for ; i < n; i++ {
		ops = append(ops, diffOp{'-', a[i]})
	}
	for ; j < m; j++ {
		ops = append(ops, diffOp{'+', b[j]})
	}
	return ops
}

// hunk is one contiguous region of changes with surrounding context.
type hunk struct {
	aStart int // 1-based line in a
	aLen   int
	bStart int // 1-based line in b
	bLen   int
	ops    []diffOp
}

// splitHunks groups diff ops into hunks: changes closer together than
// 2*context lines merge into one hunk; each hunk carries `context` common
// lines around its changes.
func splitHunks(ops []diffOp, context int) []hunk {
	if context < 0 {
		context = 0
	}
	var changeIdx []int
	for i, op := range ops {
		if op.kind != ' ' {
			changeIdx = append(changeIdx, i)
		}
	}
	if len(changeIdx) == 0 {
		return nil
	}
	var out []hunk
	groupStart := 0 // index into changeIdx of the current hunk's first change
	for k := 1; k <= len(changeIdx); k++ {
		if k < len(changeIdx) && changeIdx[k]-changeIdx[k-1] <= 2*context+1 {
			continue // same hunk: changes overlap through the context window
		}
		first, last := changeIdx[groupStart], changeIdx[k-1]
		lo := first - context
		if lo < 0 {
			lo = 0
		}
		hi := last + context + 1
		if hi > len(ops) {
			hi = len(ops)
		}
		h := hunk{ops: ops[lo:hi]}
		for _, op := range ops[lo:hi] {
			if op.kind != '+' {
				h.aLen++
			}
			if op.kind != '-' {
				h.bLen++
			}
		}
		// 1-based starts: count lines before lo on each side.
		for _, op := range ops[:lo] {
			if op.kind != '+' {
				h.aStart++
			}
			if op.kind != '-' {
				h.bStart++
			}
		}
		h.aStart++
		h.bStart++
		out = append(out, h)
		groupStart = k
	}
	return out
}

// renderUnified renders ops as a unified diff body for the named files
// (without the ---/+++ file headers; the caller adds those).
func renderUnified(aName, bName string, ops []diffOp, context int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "--- a/%s\n+++ b/%s\n", aName, bName)
	for _, h := range splitHunks(ops, context) {
		fmt.Fprintf(&b, "@@ -%d,%d +%d,%d @@\n", h.aStart, h.aLen, h.bStart, h.bLen)
		for _, op := range h.ops {
			b.WriteByte(op.kind)
			b.WriteString(op.text)
			if !strings.HasSuffix(op.text, "\n") {
				b.WriteByte('\n')
			}
		}
	}
	return b.String()
}

// diffCounts returns the number of added and removed lines in ops.
func diffCounts(ops []diffOp) (added, removed int) {
	for _, op := range ops {
		switch op.kind {
		case '+':
			added++
		case '-':
			removed++
		}
	}
	return added, removed
}

// readLines reads a file as a slice of lines (final newline dropped).
// A missing file yields nil, diffing as "everything added".
func readLines(path string) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s := strings.ReplaceAll(string(raw), "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return []string{}, nil
	}
	return strings.Split(s, "\n"), nil
}

// promptsDelta compares the exemplar and target prompts/ directories and
// returns one summary line per file that differs (plus files present on
// only one side). Identical files are omitted: unchanged doctrine is
// exemplar doctrine, already reviewed.
func promptsDelta(exemplarDir, targetDir string) []string {
	exFiles := listMarkdown(filepath.Join(exemplarDir, "prompts"))
	tgFiles := listMarkdown(filepath.Join(targetDir, "prompts"))
	names := unionSorted(exFiles, tgFiles)
	var out []string
	for _, name := range names {
		exPath := filepath.Join(exemplarDir, "prompts", name)
		tgPath := filepath.Join(targetDir, "prompts", name)
		_, inEx := exFiles[name]
		_, inTg := tgFiles[name]
		switch {
		case inEx && !inTg:
			out = append(out, fmt.Sprintf("  prompts/%s: MISSING in target pack", name))
		case !inEx && inTg:
			lines, _ := readLines(tgPath)
			out = append(out, fmt.Sprintf("  prompts/%s: new in target pack (%d lines)", name, len(lines)))
		default:
			exLines, _ := readLines(exPath)
			tgLines, _ := readLines(tgPath)
			if tooLargeToDiff(exLines, tgLines) {
				// Giant generated file: degrade to the summary block (its
				// lines land in the per-file list, one per line).
				summary := degradedDiffSummary("prompts/"+name, fileSize(exPath), exLines,
					"prompts/"+name, fileSize(tgPath), tgLines)
				out = append(out, strings.Split(strings.TrimRight(summary, "\n"), "\n")...)
				continue
			}
			ops := lineDiff(exLines, tgLines)
			if added, removed := diffCounts(ops); added > 0 || removed > 0 {
				out = append(out, fmt.Sprintf("  prompts/%s: %d line(s) changed (+%d/-%d)", name, added+removed, added, removed))
			}
		}
	}
	return out
}

// listMarkdown returns the set of .md file names in dir (not recursive).
func listMarkdown(dir string) map[string]bool {
	out := map[string]bool{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".md") {
			out[e.Name()] = true
		}
	}
	return out
}

func unionSorted(a, b map[string]bool) []string {
	seen := map[string]bool{}
	var names []string
	for k := range a {
		if !seen[k] {
			seen[k] = true
			names = append(names, k)
		}
	}
	for k := range b {
		if !seen[k] {
			seen[k] = true
			names = append(names, k)
		}
	}
	sort.Strings(names)
	return names
}

// reviewCapLines caps how many diff lines are printed inline; the full diff
// goes to -diff-out when set.
const reviewCapLines = 40

// presentDiff writes the exemplar-vs-target review report: the unified diff
// of pack.yaml (printed up to reviewCapLines) and the prompts delta summary.
// The report text is returned (and callers may persist it via -diff-out);
// what is printed and what is returned are identical, except that the
// inline print truncates the diff body at reviewCapLines. When the exemplar
// has no pack.yaml the report points at the target pack's REVIEW.md instead
// — there is nothing to diff against.
func presentDiff(out io.Writer, exemplarDir, targetDir string) string {
	var full strings.Builder
	// reportf writes to the console and to the report text in lockstep.
	reportf := func(format string, args ...any) {
		fmt.Fprintf(out, format, args...)
		fmt.Fprintf(&full, format, args...)
	}

	exPack := filepath.Join(exemplarDir, "pack.yaml")
	if _, err := os.Stat(exPack); err != nil {
		reportf("exemplar pack not found at %s (pass -exemplar \"\" to skip the diff); review the generated pack directly:\n  %s\n",
			exPack, filepath.Join(targetDir, "REVIEW.md"))
		return full.String()
	}

	reportf("=== diff vs exemplar (%s) ===\n", exemplarDir)
	reportf("Review the diff, not the artifact: everything unchanged from the exemplar is already validated.\n")

	tgPack := filepath.Join(targetDir, "pack.yaml")
	exLines, err := readLines(exPack)
	tgLines, err2 := readLines(tgPack)
	if err != nil || err2 != nil {
		reportf("verify-pack: reading pack.yaml for diff: %v\n", firstErr(err, err2))
		return full.String()
	}

	if tooLargeToDiff(exLines, tgLines) {
		// Past the LCS budget the unified diff would need an O(n*m) table —
		// print the degraded summary block in its place (full report and
		// -diff-out get the same block; there is no hidden full diff).
		reportf("\npack.yaml: too large to diff — degraded summary\n")
		reportf("%s", degradedDiffSummary("pack.yaml", fileSize(exPack), exLines,
			"pack.yaml", fileSize(tgPack), tgLines))
	} else {
		ops := lineDiff(exLines, tgLines)
		diff := renderUnified("pack.yaml", "pack.yaml", ops, 3)
		added, removed := diffCounts(ops)
		reportf("\npack.yaml: %d line(s) changed (+%d/-%d)\n", added+removed, added, removed)

		lines := strings.Split(strings.TrimRight(diff, "\n"), "\n")
		printed := 0
		for _, l := range lines {
			if printed == reviewCapLines {
				reportf("... (%d more diff lines truncated; write them with -diff-out)\n", len(lines)-printed)
				break
			}
			reportf("%s\n", l)
			printed++
		}
		if printed < len(lines) { // the inline print is capped; the report is not
			for _, l := range lines[printed:] {
				full.WriteString(l + "\n")
			}
		}
	}

	if pd := promptsDelta(exemplarDir, targetDir); len(pd) > 0 {
		reportf("\nprompts/ delta (%d file(s) differ):\n", len(pd))
		for _, l := range pd {
			reportf("%s\n", l)
		}
	} else {
		reportf("\nprompts/: identical to exemplar\n")
	}
	return full.String()
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}
