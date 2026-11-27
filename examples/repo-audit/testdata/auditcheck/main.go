// Command auditcheck is the repo-audit pack's acceptance prover target: a
// deterministic checker for an evidence-linked audit report. The pack's
// command prover runs it (passWhen: exitZero); exit 0 means the audit report
// structurally covers every declared dimension with file:line-evidenced
// facts and findings.
//
// Inputs (the prover gives the checker no arguments, only the environment):
//
//   - ARTIFACTS_DIR (set by the engine, both for agent prompts and prover
//     child processes): the run's artifacts directory. Workers write one
//     manifest fragment per audit dimension at
//     ARTIFACTS_DIR/audit-manifest/<dimension>.json; this checker never
//     trusts worker narration — it reads those fragments and the report
//     itself.
//   - The manifest fragments carry repo_root (the audited repository's
//     absolute path) and optionally report_path (default REPORT.md at the
//     repository root).
//
// Checks (any failure prints one "FAIL:" line and exits 1):
//
//  1. every manifest fragment parses and names a dimension; exactly one
//     fragment per dimension;
//  2. the report file exists;
//  3. the report has a section (## heading) per declared dimension;
//  4. every declared dimension has >= 1 fact in its fragment;
//  5. every fact and finding cites file:line, the file exists under
//     repo_root, the line is within the file, and the citation string
//     appears in that dimension's report section;
//  6. every finding carries a severity in the declared enum.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// severities is the accepted finding severity enum (pack doctrine mirrors it).
var severities = map[string]bool{
	"info": true, "low": true, "medium": true, "high": true, "critical": true,
}

// fragment is one worker's manifest fragment: one audit dimension's
// evidence, written to ARTIFACTS_DIR/audit-manifest/<dimension>.json.
type fragment struct {
	// Dimension is the audit dimension slug (e.g. "security-patterns").
	Dimension string `json:"dimension"`
	// RepoRoot is the audited repository's absolute path.
	RepoRoot string `json:"repo_root"`
	// ReportPath optionally names the report file (absolute, or relative
	// to RepoRoot; default "REPORT.md").
	ReportPath string `json:"report_path,omitempty"`
	// Facts are evidence-linked observations.
	Facts []evidence `json:"facts"`
	// Findings are reported issues.
	Findings []finding `json:"findings"`
}

// evidence is one fact: a claim anchored to a file:line citation.
type evidence struct {
	Claim string `json:"claim"`
	File  string `json:"file"`
	Line  int    `json:"line"`
}

// finding is one reported issue.
type finding struct {
	Title    string `json:"title"`
	Severity string `json:"severity"`
	File     string `json:"file"`
	Line     int    `json:"line"`
}

func main() {
	if err := run(); err != nil {
		fmt.Printf("FAIL: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("PASS: audit report covers every declared dimension with file:line-evidenced facts and findings")
}

func run() error {
	artifacts := os.Getenv("ARTIFACTS_DIR")
	if artifacts == "" {
		return fmt.Errorf("ARTIFACTS_DIR is not set — the checker reads worker-written manifest fragments from $ARTIFACTS_DIR/audit-manifest/")
	}
	dir := filepath.Join(artifacts, "audit-manifest")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("reading manifest dir %s: %v (workers must write one JSON fragment per dimension there)", dir, err)
	}

	frags := map[string]fragment{}
	var order []string
	var root, reportPath string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return fmt.Errorf("reading fragment %s: %v", e.Name(), err)
		}
		var f fragment
		if err := json.Unmarshal(b, &f); err != nil {
			return fmt.Errorf("parsing fragment %s: %v", e.Name(), err)
		}
		if f.Dimension == "" {
			return fmt.Errorf("fragment %s: dimension is required", e.Name())
		}
		if _, dup := frags[f.Dimension]; dup {
			return fmt.Errorf("duplicate fragment for dimension %q (exactly one fragment per dimension)", f.Dimension)
		}
		if f.RepoRoot == "" {
			return fmt.Errorf("dimension %s: repo_root is required (the audited repository's absolute path)", f.Dimension)
		}
		if root == "" {
			root = f.RepoRoot
		} else if root != f.RepoRoot {
			return fmt.Errorf("fragments disagree on repo_root: %q vs %q", root, f.RepoRoot)
		}
		if reportPath == "" && f.ReportPath != "" {
			reportPath = f.ReportPath
		}
		frags[f.Dimension] = f
		order = append(order, f.Dimension)
	}
	if len(frags) == 0 {
		return fmt.Errorf("no manifest fragments under %s", dir)
	}
	sort.Strings(order)

	if reportPath == "" {
		reportPath = "REPORT.md"
	}
	if !filepath.IsAbs(reportPath) {
		reportPath = filepath.Join(root, filepath.FromSlash(reportPath))
	}
	report, err := os.ReadFile(reportPath)
	if err != nil {
		return fmt.Errorf("reading audit report %s: %v", reportPath, err)
	}
	// Normalize path separators so citations match on Windows and Unix.
	reportNorm := strings.ReplaceAll(string(report), "\\", "/")
	sections := splitSections(reportNorm)

	for _, dim := range order {
		f := frags[dim]
		if len(f.Facts) == 0 {
			return fmt.Errorf("dimension %s: at least one fact is required (recorded observations with file:line evidence)", dim)
		}
		sec, ok := sections[normalizeHeading(dim)]
		if !ok {
			return fmt.Errorf("report %s has no section for dimension %q (want a '##' heading naming it)", reportPath, dim)
		}
		for i, ev := range f.Facts {
			if err := checkEvidence("fact", fmt.Sprintf("%s[%d]", dim, i), ev, sec, root); err != nil {
				return err
			}
		}
		for i, fd := range f.Findings {
			if fd.Title == "" {
				return fmt.Errorf("finding %s[%d]: title is required", dim, i)
			}
			if !severities[fd.Severity] {
				return fmt.Errorf("finding %s[%d] (%s): severity %q is not one of info|low|medium|high|critical", dim, i, fd.Title, fd.Severity)
			}
			if err := checkEvidence("finding", fmt.Sprintf("%s[%d] %q", dim, i, fd.Title), evidence{File: fd.File, Line: fd.Line}, sec, root); err != nil {
				return err
			}
		}
	}
	return nil
}

// checkEvidence validates one fact/finding citation: file:line present, the
// file exists under the repository root, the line is within the file, and
// the citation string appears in the dimension's report section.
func checkEvidence(kind, label string, ev evidence, section, root string) error {
	where := fmt.Sprintf("%s %s", kind, label)
	if ev.File == "" || ev.Line <= 0 {
		return fmt.Errorf("%s: file:line evidence is required (got file=%q line=%d)", where, ev.File, ev.Line)
	}
	full := filepath.Join(root, filepath.FromSlash(ev.File))
	fi, err := os.Stat(full)
	if err != nil {
		return fmt.Errorf("%s: cited file %s does not exist under %s", where, ev.File, root)
	}
	if fi.IsDir() {
		return fmt.Errorf("%s: cited path %s is a directory", where, ev.File)
	}
	b, err := os.ReadFile(full)
	if err != nil {
		return fmt.Errorf("%s: reading cited file %s: %v", where, ev.File, err)
	}
	if ev.Line > strings.Count(string(b), "\n")+1 {
		return fmt.Errorf("%s: cited line %d is past the end of %s (%d lines)", where, ev.Line, ev.File, strings.Count(string(b), "\n")+1)
	}
	cite := ev.File + ":" + fmt.Sprint(ev.Line)
	if !strings.Contains(section, cite) {
		return fmt.Errorf("%s: citation %s does not appear in the report section (cite findings as path:line with forward slashes)", where, cite)
	}
	return nil
}

// splitSections maps a report's "##" headings (normalized: lowercase
// alphanumeric only, so "Dependency Hygiene" matches "dependency-hygiene")
// to the section body (heading line through the next "##" heading).
func splitSections(report string) map[string]string {
	out := map[string]string{}
	cur := ""
	var body strings.Builder
	for _, line := range strings.Split(report, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") && !strings.HasPrefix(trimmed, "###") {
			if cur != "" {
				out[cur] = body.String()
			}
			cur = normalizeHeading(strings.TrimPrefix(trimmed, "## "))
			body.Reset()
			continue
		}
		if cur != "" {
			body.WriteString(line)
			body.WriteString("\n")
		}
	}
	if cur != "" {
		out[cur] = body.String()
	}
	return out
}

// normalizeHeading reduces a heading/slug to lowercase alphanumerics so
// dimension slugs and report headings compare equal across punctuation.
func normalizeHeading(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}
