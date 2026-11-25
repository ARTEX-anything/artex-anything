package main

// Gate tests. L0/L1 are hermetic: provider CONSTRUCTION never touches the
// network (norma builds the Anthropic client eagerly; requests happen only
// at Run time), and prover construction only reads the pack bundle. The L2
// integration test runs a real golden task through the engine loop and is
// therefore guarded on ANTHROPIC_AUTH_TOKEN; when running it, give go test
// a matching budget: go test -timeout 20m ./cmd/verify-pack/

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/pack"
	"github.com/artex-anything/artex-anything/wizard"
)

// repoRoot resolves the repo root from this source file (same trick as
// cmd/golden and the main command) so tests find examples/dev from any cwd.
func testRepoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve repo root")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

// commandAnswers returns a minimal valid Answers with the given prover kind.
func commandAnswers(kind string) *wizard.Answers {
	a := &wizard.Answers{
		APIVersion: wizard.SurveyAPIVersion,
		Domain: wizard.DomainAnswers{
			Name:        "verify-pack-demo",
			Description: "A small demo domain used to exercise the verify-pack gate.",
			Language:    "en",
		},
		Entities: []wizard.EntityAnswers{
			{Name: "widget", Label: "Widget", DedupKey: []string{"sku"}},
		},
		Goal: wizard.GoalAnswers{AutoProve: true, ProverKind: kind},
	}
	switch kind {
	case "command":
		a.Goal.Command = []string{"go", "version"}
	case "test-parser":
		a.Goal.Command = []string{"go", "test", "-json", "./..."}
		a.Goal.Format = "go-test-json"
	}
	return a
}

// generatePack runs wizard.Generate into a fresh temp directory and fails
// the test if generation does not produce a pack.
func generatePack(t *testing.T, a *wizard.Answers) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "pack")
	if err := wizard.Generate(a, dir); err != nil {
		t.Fatalf("wizard.Generate: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// mustPack loads the pack at dir, failing the test on error.
func mustPack(t *testing.T, dir string) *pack.Pack {
	t.Helper()
	p, err := pack.Load(dir)
	if err != nil {
		t.Fatalf("pack.Load: %v", err)
	}
	return p
}

func run(t *testing.T, o Options) (string, Report) {
	t.Helper()
	var buf strings.Builder
	o.Stdout = &buf
	rep, err := Run(context.Background(), o)
	if err != nil {
		t.Fatalf("Run usage error: %v", err)
	}
	return buf.String(), rep
}

// --- L0 structural ---------------------------------------------------------

func TestLevel0GeneratedPackPasses(t *testing.T) {
	dir := generatePack(t, commandAnswers("command"))
	_, rep := run(t, Options{PackDir: dir, Level: 0})
	if !rep.Pass {
		t.Fatalf("level 0 should pass on a generated pack; problems:\n%s", rep.problemText())
	}
	if rep.LevelReached != 0 {
		t.Fatalf("LevelReached = %d, want 0", rep.LevelReached)
	}
}

func TestLevel0BrokenPackFailsWithProblem(t *testing.T) {
	dir := generatePack(t, commandAnswers("command"))
	if err := os.Remove(filepath.Join(dir, "prompts", "worker.md")); err != nil {
		t.Fatal(err)
	}
	_, rep := run(t, Options{PackDir: dir, Level: 0})
	if rep.Pass {
		t.Fatal("level 0 must fail when a role prompt file is missing")
	}
	if !strings.Contains(rep.problemText(), "file not found: prompts/worker.md") {
		t.Fatalf("problems must name the missing file, got:\n%s", rep.problemText())
	}
}

func TestLevel0UnknownToolFailsWithName(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "prompts"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"planner", "worker", "main"} {
		if err := os.WriteFile(filepath.Join(dir, "prompts", role+".md"), []byte("doctrine\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	packYAML := strings.Join([]string{
		"apiVersion: artex-anything.dev/v1alpha1",
		"name: broken-tools",
		"version: 0.1.0",
		"domain:",
		"  entities:",
		"    - {name: thing, dedupKey: [id]}",
		"roles:",
		"  - {key: planner, kind: planner, prompt: prompts/planner.md, tools: [graph_overview, mystery_tool]}",
		"  - {key: worker, kind: worker, prompt: prompts/worker.md}",
		"  - {key: main, kind: main, prompt: prompts/main.md}",
		"",
	}, "\n")
	if err := os.WriteFile(filepath.Join(dir, "pack.yaml"), []byte(packYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	_, rep := run(t, Options{PackDir: dir, Level: 0})
	if rep.Pass {
		t.Fatal("level 0 must fail on an unresolvable role tool")
	}
	if !strings.Contains(rep.problemText(), "mystery_tool") {
		t.Fatalf("problems must name the unknown tool, got:\n%s", rep.problemText())
	}
}

// norma default tools (Read, Write, Edit, MultiEdit, LS, Glob, Grep, Bash,
// Sleep) are legal role tools even though packs rarely reference them.
func TestLevel0AcceptsNormaDefaultTools(t *testing.T) {
	dir := generatePack(t, commandAnswers("command"))
	packYAML := filepath.Join(dir, "pack.yaml")
	raw, err := os.ReadFile(packYAML)
	if err != nil {
		t.Fatal(err)
	}
	var p pack.Pack
	if err := yaml.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	mainRole, ok := p.RoleByKey("main")
	if !ok {
		t.Fatal("generated pack has no main role")
	}
	mainRole.Tools = append(mainRole.Tools, "Grep") // a norma default tool
	for i := range p.Roles {
		if p.Roles[i].Key == "main" {
			p.Roles[i] = mainRole
		}
	}
	out, err := yaml.Marshal(&p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(packYAML, out, 0o644); err != nil {
		t.Fatal(err)
	}
	_, rep := run(t, Options{PackDir: dir, Level: 0})
	if !rep.Pass {
		t.Fatalf("level 0 should accept a norma default tool; problems:\n%s", rep.problemText())
	}
}

// --- L1 provers build --------------------------------------------------------

func TestLevel1CommandAndTestParserPacksPass(t *testing.T) {
	for _, kind := range []string{"command", "test-parser"} {
		t.Run(kind, func(t *testing.T) {
			dir := generatePack(t, commandAnswers(kind))
			_, rep := run(t, Options{PackDir: dir, Level: 1})
			if !rep.Pass {
				t.Fatalf("level 1 should pass for kind %s; problems:\n%s", kind, rep.problemText())
			}
			if rep.LevelReached != 1 {
				t.Fatalf("LevelReached = %d, want 1", rep.LevelReached)
			}
		})
	}
}

func TestLevel1JudgePack(t *testing.T) {
	dir := generatePack(t, commandAnswers("judge"))
	out, rep := run(t, Options{PackDir: dir, Level: 1})
	// Judge is a builtin kind now (engine/provers/judge.go): the pack must
	// build — the generated rubric exists and the provider is injected.
	if !rep.Pass {
		t.Fatalf("level 1 should pass for a judge pack; output:\n%s", out)
	}
}

func TestLevel1ManualPackFailsWithKindNamed(t *testing.T) {
	dir := generatePack(t, commandAnswers("manual"))
	_, rep := run(t, Options{PackDir: dir, Level: 1})
	if rep.Pass {
		t.Fatal("level 1 must fail while kind manual has no builtin implementation")
	}
	if !strings.Contains(rep.problemText(), `"manual"`) {
		t.Fatalf("problems must name the manual kind, got:\n%s", rep.problemText())
	}
}

// Stub-kind specs are filtered before the strict NewRegistry and classified
// by kind, not by registry error text; judge builds, manual is a stub.
func TestLevel1SeparatesStubFromRealProblems(t *testing.T) {
	provider, err := engine.ProviderFromEnv("")
	if err != nil {
		t.Fatal(err)
	}
	artifacts := t.TempDir()

	judgeDir := generatePack(t, commandAnswers("judge"))
	probs, stubs := level1(mustPack(t, judgeDir), judgeDir, provider, artifacts)
	if len(probs) != 0 || len(stubs) != 0 {
		t.Fatalf("judge pack: problems=%q stubs=%q, want none", probs, stubs)
	}

	manualDir := generatePack(t, commandAnswers("manual"))
	probs, stubs = level1(mustPack(t, manualDir), manualDir, provider, artifacts)
	if len(probs) != 0 {
		t.Fatalf("manual pack produced real problems %q, want none (stub classification only)", probs)
	}
	if len(stubs) != 1 || !strings.Contains(stubs[0], `"manual"`) {
		t.Fatalf("stubs = %v, want exactly the manual declaration", stubs)
	}
}

// --- L2 golden run -----------------------------------------------------------

func TestLevel2RequiresWorkdir(t *testing.T) {
	dir := generatePack(t, commandAnswers("command"))
	_, rep := run(t, Options{PackDir: dir, Level: 2})
	if rep.Pass {
		t.Fatal("level 2 without -workdir must fail")
	}
	if !strings.Contains(rep.problemText(), "level 2 requires -workdir") {
		t.Fatalf("problems must explain the missing workdir, got:\n%s", rep.problemText())
	}
}

// TestLevel2GoldenRunIntegration is the real smoke: a copy of the tiny
// fixture repo with a known-broken Sum is handed to the engine loop under
// the exemplar dev pack; the gate must settle reason=goal_met. Needs a live
// provider (ANTHROPIC_AUTH_TOKEN) and a matching go-test budget:
//
//	go test -timeout 20m -run TestLevel2GoldenRunIntegration ./cmd/verify-pack/
func TestLevel2GoldenRunIntegration(t *testing.T) {
	if os.Getenv("ANTHROPIC_AUTH_TOKEN") == "" {
		t.Skip("ANTHROPIC_AUTH_TOKEN not set; the L2 golden run needs a live provider (set it, then: go test -timeout 20m -run TestLevel2GoldenRunIntegration ./cmd/verify-pack/)")
	}
	// The run budget below is 15m; a go-test deadline tighter than that
	// (the 10m default) cannot fit the run — skip instead of being killed
	// mid-run. An explicit `go test -timeout 20m` runs it for real.
	if dl, ok := t.Deadline(); ok && time.Until(dl) < 16*time.Minute {
		t.Skip("go-test deadline too tight for a 15m golden run; rerun with -timeout 20m")
	}

	repo := filepath.Join(t.TempDir(), "tinyrepo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	copyFile(t, filepath.Join(testRepoRoot(t), "examples", "dev", "testdata", "tinyrepo", "go.mod"), filepath.Join(repo, "go.mod"))
	copyFile(t, filepath.Join(testRepoRoot(t), "examples", "dev", "testdata", "tinyrepo", "calc_test.go"), filepath.Join(repo, "calc_test.go"))
	// Write the broken Sum deliberately — the fixture's checked-in state must
	// not be load-bearing: a*b fails TestSum, so `go test ./...` is red.
	broken := "package tinyrepo\n\n// Sum returns the sum of a and b.\nfunc Sum(a, b int) int {\n\treturn a * b\n}\n"
	if err := os.WriteFile(filepath.Join(repo, "calc.go"), []byte(broken), 0o644); err != nil {
		t.Fatal(err)
	}

	out, rep := run(t, Options{
		PackDir:  filepath.Join(testRepoRoot(t), "examples", "dev"),
		Level:    2,
		WorkDir:  repo,
		Goal:     "Make `go test ./...` pass in the target repository.",
		Timeout:  15 * time.Minute,
		Exemplar: "", // diff presentation is covered by the diff tests
	})
	if !rep.Pass {
		t.Fatalf("L2 golden run failed (reason=%s goals=%d/%d); output:\n%s",
			rep.Reason, rep.Result.GoalsMet, rep.Result.GoalsTotal, out)
	}
	if rep.Reason != "goal_met" || rep.Result.GoalsMet < 1 {
		t.Fatalf("want reason=goal_met goals_met>=1, got reason=%s goals=%d/%d",
			rep.Reason, rep.Result.GoalsMet, rep.Result.GoalsTotal)
	}
	if !strings.Contains(out, "goal_met") {
		t.Fatalf("output must print the terminal reason, got:\n%s", out)
	}
	if !strings.Contains(out, "verify-pack: PASS") {
		t.Fatalf("output must carry the passing verdict block, got:\n%s", out)
	}
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	raw, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// --- default resolution (flag > $ARTEX_PACK_DIR > cwd-relative) --------------

// The -exemplar default used to come from runtime.Caller(0) (the source
// tree), which an installed binary does not have. It must resolve from the
// flag, then $ARTEX_PACK_DIR, then ./examples/dev under the cwd.
func TestResolveDefaultDirFlagEnvCwd(t *testing.T) {
	envDir := filepath.Join(t.TempDir(), "from-env")
	t.Setenv("ARTEX_PACK_DIR", envDir)

	got, err := resolveDefaultDir("/explicit", "ARTEX_PACK_DIR", filepath.Join("examples", "dev"))
	if err != nil {
		t.Fatalf("explicit flag: %v", err)
	}
	if got != "/explicit" {
		t.Fatalf("explicit flag: got %q, want /explicit", got)
	}

	got, err = resolveDefaultDir("", "ARTEX_PACK_DIR", filepath.Join("examples", "dev"))
	if err != nil {
		t.Fatalf("env: %v", err)
	}
	if got != envDir {
		t.Fatalf("env: got %q, want the $ARTEX_PACK_DIR value %q", got, envDir)
	}

	wd := t.TempDir()
	t.Chdir(wd)
	t.Setenv("ARTEX_PACK_DIR", "")
	got, err = resolveDefaultDir("", "ARTEX_PACK_DIR", filepath.Join("examples", "dev"))
	if err != nil {
		t.Fatalf("cwd fallback: %v", err)
	}
	if want := filepath.Join(wd, "examples", "dev"); got != want {
		t.Fatalf("cwd fallback: got %q, want %q", got, want)
	}
}
