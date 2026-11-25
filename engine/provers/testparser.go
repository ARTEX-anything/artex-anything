package provers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"

	"github.com/artex-anything/artex-anything/pack"
)

// testParserProver is the builtin "test-parser" prover kind: run a command and
// parse its output into a typed per-test verdict.
//
// Formats:
//
//	go-test-json — the `go test -json` event stream (v1 event objects with
//	    Action/Package/Test/Output/Elapsed/FailedBuild). Non-JSON preamble
//	    lines (the ~7-line `go env` / build banner `go test -json` may print
//	    before the stream, notably on build failure in older toolchains) are
//	    skipped robustly: any line that does not decode as a JSON event object
//	    is treated as preamble and surfaced only in the summary.
//	junit    — JUnit XML (testsuites/testsuite/testcase with failure/error/
//	    skipped children), parsed with encoding/xml.
//	jest     — parsed as junit: `jest --jestOutputPath` emits JUnit XML, so a
//	    separate parser buys nothing. Documented decision; if a pack wants
//	    jest's native JSON instead, that becomes a new format value.
type testParserProver struct {
	builtin
}

func newTestParserProver(spec pack.ProverSpec, cfg config) (Prover, error) {
	if len(spec.Command) == 0 {
		return nil, fmt.Errorf("provers: prover %q (kind test-parser): command is required", spec.Name)
	}
	switch f := spec.Format; f {
	case "go-test-json", "junit", "jest":
	default:
		return nil, fmt.Errorf("provers: prover %q (kind test-parser): format %q unsupported (want go-test-json | junit | jest)", spec.Name, f)
	}
	t := &testParserProver{builtin{spec: spec, cfg: cfg}}
	t.verifyFn = t.verify
	return t, nil
}

func (t *testParserProver) verify(ctx context.Context, req pack.VerifyRequest) (pack.Verdict, error) {
	spec := t.spec
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = DefaultVerifyTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, spec.Command[0], spec.Command[1:]...)
	if spec.Workdir != "" {
		cmd.Dir = spec.Workdir
	}
	cmd.WaitDelay = waitDelayAfterKill
	cmd.Env = append(os.Environ(), "ARTIFACTS_DIR="+req.ArtifactsDir)

	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	if err := cmd.Start(); err != nil {
		return pack.Verdict{}, fmt.Errorf("provers: prover %q: starting command %v: %w", spec.Name, spec.Command, err)
	}
	runErr := cmd.Wait()

	if runCtx.Err() == context.DeadlineExceeded {
		return pack.Verdict{
			Result:  pack.VerdictError,
			Summary: fmt.Sprintf("test-parser command %v timed out after %s", spec.Command, timeout),
		}, nil
	}

	var v pack.Verdict
	var perr error
	switch spec.Format {
	case "go-test-json":
		v, perr = ParseGoTestJSON(&out)
	case "junit", "jest":
		v, perr = ParseJUnit(&out)
	}
	if perr != nil {
		return pack.Verdict{
			Result:  pack.VerdictError,
			Summary: fmt.Sprintf("test-parser could not parse output of %v as %s: %v; raw tail:\n%s", spec.Command, spec.Format, perr, tail(out.String(), summaryTailBytes)),
		}, nil
	}

	// The process exit code still matters: a zero exit with zero parsed tests
	// is at most inconclusive-side information, and a non-zero exit with all
	// green tests usually means the harness itself died (e.g. panicking
	// TestMain). Prefer the harness verdict, but downgrade on mismatch.
	if v.Result == pack.VerdictPass && runErr != nil {
		v.Result = pack.VerdictError
		v.Summary = "all parsed tests passed but the test command exited non-zero (harness failure?); " + v.Summary
	}
	return v, nil
}

// goTestEvent is one line of the `go test -json` stream.
type goTestEvent struct {
	Action      string  `json:"Action"`
	Package     string  `json:"Package"`
	Test        string  `json:"Test"`
	Output      string  `json:"Output"`
	Elapsed     float64 `json:"Elapsed"`
	FailedBuild string  `json:"FailedBuild"` // set on package-fail events when a dependency failed to build
}

// ParseGoTestJSON parses a `go test -json` stream from r into a typed verdict.
// Exposed separately from the exec path so tests can feed canned fixtures.
//
// Result: fail if any build failure or any test failed; pass otherwise (an
// empty stream with no failures is reported as pass with a "no test results"
// summary — the exit-code downgrade in verify catches harness death).
// Score: passed/total over all per-test results (nil when no tests ran).
func ParseGoTestJSON(r io.Reader) (pack.Verdict, error) {
	type testKey struct{ pkg, name string }

	states := map[testKey]string{} // terminal action per test
	var order []testKey
	var failedTests []string
	var pkgFailed []string // packages whose overall event was fail
	var pkgWithTests = map[string]bool{}
	var buildPkgs []string
	var buildOut strings.Builder
	var preamble []string

	// go test -json emits one JSON object per line; anything that is not a
	// decodable object on its own line is preamble/banner noise and is
	// skipped (robust against the ~7-line `go env` banner printed before the
	// stream on build failure with older toolchains and 2>&1 redirection).
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024) // long output lines (dumps) survive
	line := 0
	for sc.Scan() {
		line++
		text := strings.TrimSpace(sc.Text())
		if text == "" || !strings.HasPrefix(text, "{") {
			if text != "" {
				preamble = append(preamble, text)
			}
			continue
		}
		var ev goTestEvent
		if err := json.Unmarshal([]byte(text), &ev); err != nil {
			preamble = append(preamble, fmt.Sprintf("line %d (unparseable)", line))
			continue
		}
		key := testKey{ev.Package, ev.Test}
		switch {
		case ev.Action == "build-output" || ev.Action == "build-fail":
			if ev.Output != "" {
				buildOut.WriteString(ev.Output)
			}
			if ev.Action == "build-fail" {
				buildPkgs = appendUnique(buildPkgs, ev.Package)
			}
		case ev.Test == "":
			// Package-level event. Note: a package whose tests ran and failed
			// ALSO emits a package-level "fail" summary event — that is not a
			// build failure. A build failure is: build-output/build-fail
			// events, a FailedBuild field, or a package-level fail with no
			// per-test events for that package (test binary never ran).
			switch ev.Action {
			case "fail":
				pkgFailed = appendUnique(pkgFailed, ev.Package)
			case "output":
				if ev.Output != "" && looksLikeBuildError(ev.Output) {
					buildOut.WriteString(ev.Output)
				}
			}
		default:
			// Per-test event.
			switch ev.Action {
			case "pass", "fail", "skip":
				if _, ok := states[key]; !ok {
					order = append(order, key)
				}
				prev := states[key]
				states[key] = ev.Action
				pkgWithTests[ev.Package] = true
				if ev.Action == "fail" && prev != "fail" {
					failedTests = append(failedTests, key.pkg+"/"+key.name)
				}
			}
		}
		if ev.FailedBuild != "" {
			buildPkgs = appendUnique(buildPkgs, ev.FailedBuild)
		}
	}
	if err := sc.Err(); err != nil {
		return pack.Verdict{}, err
	}
	// Packages that "failed" without ever running a test => build failure.
	for _, pkg := range pkgFailed {
		if !pkgWithTests[pkg] {
			buildPkgs = appendUnique(buildPkgs, pkg)
		}
	}

	v := pack.Verdict{}
	pass, fail, skip := 0, 0, 0
	for _, k := range order {
		switch states[k] {
		case "pass":
			pass++
			v.Items = append(v.Items, pack.ItemVerdict{Name: k.pkg + "/" + k.name, Pass: true})
		case "fail":
			fail++
			v.Items = append(v.Items, pack.ItemVerdict{Name: k.pkg + "/" + k.name, Pass: false, Detail: "test failed (see harness output)"})
		case "skip":
			skip++
			v.Items = append(v.Items, pack.ItemVerdict{Name: k.pkg + "/" + k.name, Pass: true, Detail: "skipped"})
		}
	}
	total := pass + fail + skip
	if total > 0 {
		score := float64(pass) / float64(total)
		v.Score = &score
	}
	v.Metrics = map[string]float64{"tests_passed": float64(pass), "tests_total": float64(total)}

	var parts []string
	if len(buildPkgs) > 0 {
		v.Result = pack.VerdictFail
		first := strings.TrimSpace(buildOut.String())
		if first == "" {
			sort.Strings(buildPkgs)
			first = "packages failed to build: " + strings.Join(buildPkgs, ", ")
		}
		parts = append(parts, fmt.Sprintf("build failures: %d package(s)", len(buildPkgs)),
			"first build error:\n"+first)
	} else if fail > 0 {
		v.Result = pack.VerdictFail
		parts = append(parts, fmt.Sprintf("%d/%d tests failed: %s", fail, total, strings.Join(failedTests, ", ")))
	} else {
		v.Result = pack.VerdictPass
		if total == 0 {
			parts = append(parts, "no test results parsed from go-test-json stream")
			if len(preamble) > 0 {
				parts = append(parts, fmt.Sprintf("non-JSON preamble lines skipped: %d", len(preamble)))
			}
		} else {
			parts = append(parts, fmt.Sprintf("all %d tests passed (%d skipped)", total, skip))
		}
	}
	v.Summary = fmt.Sprintf("go-test-json: pass=%d fail=%d skip=%d. %s", pass, fail, skip, strings.Join(parts, "; "))
	return v, nil
}

// looksLikeBuildError heuristically detects build/compiler output inside
// package-level `output` events (pre-1.24 toolchains emit plain compiler
// lines there instead of build-output events).
func looksLikeBuildError(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "# ") || strings.HasPrefix(s, "./") {
		return true
	}
	for _, marker := range []string{": undefined", "cannot find", "declared and not used", "build failed", "compile error"} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}

func appendUnique(s []string, v string) []string {
	if v == "" {
		return s
	}
	for _, x := range s {
		if x == v {
			return s
		}
	}
	return append(s, v)
}

// junitXML models the JUnit report family: <testsuites> wrapping one or more
// <testsuite>, each with <testcase> children carrying <failure>/<error>/
// <skipped>. Attributes are optional in practice, so counts are recomputed
// from the cases rather than trusted from the suite attributes.
type junitXML struct {
	// No XMLName: a bare <testsuite> root must not be rejected outright; it
	// yields no <testsuite> child here and falls back to single-suite parsing.
	Suites []junitSuite `xml:"testsuite"`
}

type junitSuite struct {
	Name     string      `xml:"name,attr"`
	Tests    int         `xml:"tests,attr"`
	Failures int         `xml:"failures,attr"`
	Errors   int         `xml:"errors,attr"`
	Cases    []junitCase `xml:"testcase"`
}

type junitCase struct {
	Name      string        `xml:"name,attr"`
	Classname string        `xml:"classname,attr"`
	Failures  []junitMsg    `xml:"failure"`
	Errors    []junitMsg    `xml:"error"`
	Skips     []junitMsg    `xml:"skipped"`
	SystemOut []junitSystem `xml:"system-out"`
}

type junitMsg struct {
	Message string `xml:"message,attr"`
	Text    string `xml:",chardata"`
}

type junitSystem struct {
	Text string `xml:",chardata"`
}

// ParseJUnit parses JUnit XML from r into a typed verdict. Same verdict
// contract as ParseGoTestJSON.
func ParseJUnit(r io.Reader) (pack.Verdict, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return pack.Verdict{}, err
	}
	var suites junitXML
	if err := xml.Unmarshal(raw, &suites); err != nil {
		return pack.Verdict{}, err
	}
	all := suites.Suites
	if len(all) == 0 {
		// Bare <testsuite> root.
		var one junitSuite
		if err := xml.Unmarshal(raw, &one); err != nil {
			return pack.Verdict{}, fmt.Errorf("no testsuites or testsuite element found")
		}
		if len(one.Cases) > 0 || one.Name != "" {
			all = []junitSuite{one}
		}
	}

	v := pack.Verdict{}
	pass, fail, skip := 0, 0, 0
	var failed []string
	for _, s := range all {
		for _, c := range s.Cases {
			name := c.Name
			if c.Classname != "" {
				name = c.Classname + "/" + c.Name
			}
			var detail string
			isFail, isSkip := false, false
			if len(c.Failures) > 0 || len(c.Errors) > 0 {
				isFail = true
				m := junitMsg{}
				if len(c.Failures) > 0 {
					m = c.Failures[0]
				} else {
					m = c.Errors[0]
				}
				detail = strings.TrimSpace(m.Message)
				if detail == "" {
					detail = strings.TrimSpace(firstLine(m.Text))
				}
			} else if len(c.Skips) > 0 {
				isSkip = true
			}
			switch {
			case isFail:
				fail++
				failed = append(failed, name)
				v.Items = append(v.Items, pack.ItemVerdict{Name: name, Pass: false, Detail: detail})
			case isSkip:
				skip++
				v.Items = append(v.Items, pack.ItemVerdict{Name: name, Pass: true, Detail: "skipped"})
			default:
				pass++
				v.Items = append(v.Items, pack.ItemVerdict{Name: name, Pass: true})
			}
		}
	}
	total := pass + fail + skip
	if total > 0 {
		score := float64(pass) / float64(total)
		v.Score = &score
	}
	v.Metrics = map[string]float64{"tests_passed": float64(pass), "tests_total": float64(total)}

	if fail > 0 {
		v.Result = pack.VerdictFail
	} else if total == 0 {
		v.Result = pack.VerdictError
		v.Summary = "junit: no testcases found in report"
		return v, nil
	} else {
		v.Result = pack.VerdictPass
	}
	v.Summary = fmt.Sprintf("junit: pass=%d fail=%d skip=%d.", pass, fail, skip)
	if fail > 0 {
		v.Summary += fmt.Sprintf(" Failed: %s", strings.Join(failed, ", "))
	}
	return v, nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
