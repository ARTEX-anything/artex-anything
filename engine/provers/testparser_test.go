package provers

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/pack"
)

func TestParseGoTestJSONReader(t *testing.T) {
	stream := strings.Join([]string{
		// The `go test -json` preamble/banner noise (here 7 non-JSON lines,
		// as printed by some toolchains on 2>&1 with build failure): must be
		// skipped robustly.
		"go env GOWORK",
		"GOARCH='amd64'",
		"GOOS='windows'",
		"GOVERSION='go1.27.4'",
		"GCCGO='gccgo'",
		"CC='gcc'",
		"CGO_ENABLED='0'",
		`{"Action":"start","Package":"tinyrepo"}`,
		`{"Action":"run","Package":"tinyrepo","Test":"TestSum"}`,
		`{"Action":"output","Package":"tinyrepo","Test":"TestSum","Output":"=== RUN   TestSum"}`,
		`{"Action":"output","Package":"tinyrepo","Test":"TestSum","Output":"    calc_test.go:10: Sum(2,3) = 6, want 5"}`,
		`{"Action":"fail","Package":"tinyrepo","Test":"TestSum","Elapsed":0.01}`,
		`{"Action":"run","Package":"tinyrepo","Test":"TestZero"}`,
		`{"Action":"pass","Package":"tinyrepo","Test":"TestZero","Elapsed":0}`,
		`{"Action":"run","Package":"tinyrepo","Test":"TestSkipped"}`,
		`{"Action":"skip","Package":"tinyrepo","Test":"TestSkipped","Elapsed":0}`,
		`{"Action":"pass","Package":"tinyrepo","Elapsed":0.02}`,
		"",
	}, "\n")

	v, err := ParseGoTestJSON(strings.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if v.Result != pack.VerdictFail {
		t.Fatalf("want fail, got %s; summary: %s", v.Result, v.Summary)
	}
	if len(v.Items) != 3 {
		t.Fatalf("want 3 items, got %d: %+v", len(v.Items), v.Items)
	}
	if v.Score == nil || *v.Score != 1.0/3.0 {
		t.Fatalf("want score 1/3, got %v", v.Score)
	}
	if v.Metrics["tests_total"] != 3 || v.Metrics["tests_passed"] != 1 {
		t.Fatalf("metrics wrong: %v", v.Metrics)
	}
	var failItem *pack.ItemVerdict
	for i := range v.Items {
		if !v.Items[i].Pass {
			failItem = &v.Items[i]
		}
	}
	if failItem == nil || failItem.Name != "tinyrepo/TestSum" {
		t.Fatalf("want failing item tinyrepo/TestSum, items: %+v", v.Items)
	}
	if !strings.Contains(v.Summary, "1/3 tests failed") {
		t.Fatalf("summary wrong: %s", v.Summary)
	}
}

func TestParseGoTestJSONBuildFailure(t *testing.T) {
	stream := strings.Join([]string{
		`{"Action":"build-output","Package":"tinyrepo","Output":"# tinyrepo"}`,
		`{"Action":"build-output","Package":"tinyrepo","Output":"./calc.go:5:9: invalid operation: a * b (mismatched types)"}`,
		`{"Action":"fail","Package":"tinyrepo","Elapsed":0,"FailedBuild":"tinyrepo"}`,
		"",
	}, "\n")

	v, err := ParseGoTestJSON(strings.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if v.Result != pack.VerdictFail {
		t.Fatalf("want fail on build failure, got %s", v.Result)
	}
	if len(v.Items) != 0 {
		t.Fatalf("build failure has no per-test items, got %+v", v.Items)
	}
	if v.Score != nil {
		t.Fatalf("score must be nil with zero tests, got %v", v.Score)
	}
	if !strings.Contains(v.Summary, "invalid operation") {
		t.Fatalf("summary should carry first build-error output, got: %s", v.Summary)
	}
}

func TestParseGoTestJSONAllPass(t *testing.T) {
	stream := strings.Join([]string{
		`{"Action":"run","Package":"tinyrepo","Test":"TestA"}`,
		`{"Action":"pass","Package":"tinyrepo","Test":"TestA","Elapsed":0}`,
		`{"Action":"pass","Package":"tinyrepo","Elapsed":0.01}`,
		"",
	}, "\n")
	v, err := ParseGoTestJSON(strings.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if v.Result != pack.VerdictPass {
		t.Fatalf("want pass, got %s: %s", v.Result, v.Summary)
	}
	if v.Score == nil || *v.Score != 1 {
		t.Fatalf("want score 1, got %v", v.Score)
	}
}

func TestParseJUnitReader(t *testing.T) {
	xml := `<?xml version="1.0" encoding="UTF-8"?>
<testsuites tests="3" failures="1">
  <testsuite name="tinyrepo" tests="3" failures="1" skipped="1">
    <testcase classname="calc" name="TestSum" time="0.01">
      <failure message="Sum(2,3) = 6, want 5">calc_test.go:10: Sum(2,3) = 6, want 5</failure>
    </testcase>
    <testcase classname="calc" name="TestZero" time="0.00"/>
    <testcase classname="calc" name="TestSkipped">
      <skipped/>
    </testcase>
  </testsuite>
</testsuites>`
	v, err := ParseJUnit(strings.NewReader(xml))
	if err != nil {
		t.Fatal(err)
	}
	if v.Result != pack.VerdictFail {
		t.Fatalf("want fail, got %s: %s", v.Result, v.Summary)
	}
	if len(v.Items) != 3 {
		t.Fatalf("want 3 items, got %d", len(v.Items))
	}
	if v.Score == nil || math.Abs(*v.Score-1.0/3.0) > 1e-9 {
		t.Fatalf("want score 1/3, got %v; summary=%s items=%+v", v.Score, v.Summary, v.Items)
	}
	if !strings.Contains(v.Items[0].Detail, "want 5") {
		t.Fatalf("failure detail lost: %+v", v.Items[0])
	}
	if !strings.Contains(v.Summary, "calc/TestSum") {
		t.Fatalf("summary should name the failing test: %s", v.Summary)
	}
}

func TestParseJUnitBareRoot(t *testing.T) {
	xml := `<testsuite name="s" tests="1">
  <testcase name="Only" time="0"/>
</testsuite>`
	v, err := ParseJUnit(strings.NewReader(xml))
	if err != nil {
		t.Fatal(err)
	}
	if v.Result != pack.VerdictPass || len(v.Items) != 1 {
		t.Fatalf("want pass with 1 item, got %s / %d items", v.Result, len(v.Items))
	}
	if !strings.Contains(v.Summary, "no testcases") && v.Result == pack.VerdictError {
		t.Fatalf("unexpected: %s", v.Summary)
	}
}

// TestGoTestJSONExec runs the exec path against a real tiny `go test -json`
// module (one passing, one failing test) — the golden task's starting state.
func TestGoTestJSONExec(t *testing.T) {
	if goToolPath == "" {
		t.Skip("go toolchain not available")
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":       "module tinyfail\n\ngo 1.26\n",
		"calc.go":      "package tinyfail\n\nfunc Sum(a, b int) int {\n\treturn a * b\n}\n",
		"calc_test.go": "package tinyfail\n\nimport \"testing\"\n\nfunc TestSum(t *testing.T) {\n\tif got := Sum(2, 3); got != 5 {\n\t\tt.Errorf(\"Sum(2,3) = %d, want 5\", got)\n\t}\n}\n\nfunc TestZero(t *testing.T) {\n\tif got := Sum(0, 0); got != 0 {\n\t\tt.Errorf(\"Sum(0,0) = %d, want 0\", got)\n\t}\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, err := New(pack.ProverSpec{
		Name: "tests", Kind: "test-parser",
		Command: []string{goToolPath, "test", "-json", "./..."},
		Workdir: dir,
		Format:  "go-test-json",
	})
	if err != nil {
		t.Fatal(err)
	}
	ok, summary, err := p.Run(context.Background(), 7, engine.Node{Kind: "goal"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatalf("buggy Sum must fail: %s", summary)
	}
	if !strings.Contains(summary, "TestSum") {
		t.Fatalf("summary should name the failing test: %s", summary)
	}
}

// TestGoTestJSONExecBuildFailure covers the non-JSON build-error path: a
// module whose package does not compile. Newer toolchains emit build-output
// JSON events; older ones emit plain text — the parser must survive both.
func TestGoTestJSONExecBuildFailure(t *testing.T) {
	if goToolPath == "" {
		t.Skip("go toolchain not available")
	}
	dir := t.TempDir()
	files := map[string]string{
		"go.mod":    "module brokenmod\n\ngo 1.26\n",
		"b.go":      "package brokenmod\n\nfunc F() int {\n\treturn undefinedSymbol\n}\n",
		"b_test.go": "package brokenmod\n\nimport \"testing\"\n\nfunc TestF(t *testing.T) {\n\t_ = F()\n}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, err := New(pack.ProverSpec{
		Name: "tests", Kind: "test-parser",
		Command: []string{goToolPath, "test", "-json", "./..."},
		Workdir: dir,
		Format:  "go-test-json",
	})
	if err != nil {
		t.Fatal(err)
	}
	ok, summary, err := p.Run(context.Background(), 7, engine.Node{Kind: "goal"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatalf("build failure must fail: %s", summary)
	}
	if !strings.Contains(summary, "undefined") {
		t.Fatalf("summary should carry the build error: %s", summary)
	}
}

func TestTestParserValidation(t *testing.T) {
	if _, err := New(pack.ProverSpec{Name: "t", Kind: "test-parser", Command: goBin(t), Format: "xml"}); err == nil ||
		!strings.Contains(err.Error(), "format \"xml\" unsupported") {
		t.Fatalf("want unsupported-format error, got: %v", err)
	}
	// jest is accepted and parsed as junit (documented decision).
	if _, err := New(pack.ProverSpec{Name: "t", Kind: "test-parser", Command: goBin(t), Format: "jest"}); err != nil {
		t.Fatalf("jest should be accepted: %v", err)
	}
}
