package main

// Gate tests ported from cmd/verify-pack's main_test.go (the levels the
// seeded-dev-pack smoke tests in main_test.go don't cover): L0 structural
// matrix on generated packs, L1 prover construction, the L2 missing-workdir
// usage gate. The L2 live golden run is covered by TestRunTinyrepoGoldenLive
// (main_test.go) — same oracle, one fewer duplicate live test.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/pack"
	"github.com/artex-anything/artex-anything/wizard"
)

// gateAnswers returns a minimal valid Answers with the given prover kind.
func gateAnswers(kind string) *wizard.Answers {
	a := &wizard.Answers{
		APIVersion: wizard.SurveyAPIVersion,
		Domain: wizard.DomainAnswers{
			Name:        "verify-gate-demo",
			Description: "A small demo domain used to exercise the verify gate.",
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

// generateGatePack runs wizard.Generate into a fresh temp directory and
// fails the test if generation does not produce a pack.
func generateGatePack(t *testing.T, a *wizard.Answers) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "pack")
	if err := wizard.Generate(a, dir); err != nil {
		t.Fatalf("wizard.Generate: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

// mustGatePack loads the pack at dir, failing the test on error.
func mustGatePack(t *testing.T, dir string) *pack.Pack {
	t.Helper()
	p, err := pack.Load(dir)
	if err != nil {
		t.Fatalf("pack.Load: %v", err)
	}
	return p
}

func runGate(t *testing.T, o Options) (string, Report) {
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
	dir := generateGatePack(t, gateAnswers("command"))
	_, rep := runGate(t, Options{PackDir: dir, Level: 0})
	if !rep.Pass {
		t.Fatalf("level 0 should pass on a generated pack; problems:\n%s", rep.problemText())
	}
	if rep.LevelReached != 0 {
		t.Fatalf("LevelReached = %d, want 0", rep.LevelReached)
	}
}

func TestLevel0BrokenPackFailsWithProblem(t *testing.T) {
	dir := generateGatePack(t, gateAnswers("command"))
	if err := os.Remove(filepath.Join(dir, "prompts", "worker.md")); err != nil {
		t.Fatal(err)
	}
	_, rep := runGate(t, Options{PackDir: dir, Level: 0})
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

	_, rep := runGate(t, Options{PackDir: dir, Level: 0})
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
	dir := generateGatePack(t, gateAnswers("command"))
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
	_, rep := runGate(t, Options{PackDir: dir, Level: 0})
	if !rep.Pass {
		t.Fatalf("level 0 should accept a norma default tool; problems:\n%s", rep.problemText())
	}
}

// --- L1 provers build --------------------------------------------------------

func TestLevel1CommandAndTestParserPacksPass(t *testing.T) {
	for _, kind := range []string{"command", "test-parser"} {
		t.Run(kind, func(t *testing.T) {
			dir := generateGatePack(t, gateAnswers(kind))
			_, rep := runGate(t, Options{PackDir: dir, Level: 1})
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
	dir := generateGatePack(t, gateAnswers("judge"))
	out, rep := runGate(t, Options{PackDir: dir, Level: 1})
	// Judge is a builtin kind now (engine/provers/judge.go): the pack must
	// build — the generated rubric exists and the provider is injected.
	if !rep.Pass {
		t.Fatalf("level 1 should pass for a judge pack; output:\n%s", out)
	}
}

func TestLevel1ManualPackFailsWithKindNamed(t *testing.T) {
	dir := generateGatePack(t, gateAnswers("manual"))
	_, rep := runGate(t, Options{PackDir: dir, Level: 1})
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

	judgeDir := generateGatePack(t, gateAnswers("judge"))
	probs, stubs := level1(mustGatePack(t, judgeDir), judgeDir, provider, artifacts)
	if len(probs) != 0 || len(stubs) != 0 {
		t.Fatalf("judge pack: problems=%q stubs=%q, want none", probs, stubs)
	}

	manualDir := generateGatePack(t, gateAnswers("manual"))
	probs, stubs = level1(mustGatePack(t, manualDir), manualDir, provider, artifacts)
	if len(probs) != 0 {
		t.Fatalf("manual pack produced real problems %q, want none (stub classification only)", probs)
	}
	if len(stubs) != 1 || !strings.Contains(stubs[0], `"manual"`) {
		t.Fatalf("stubs = %v, want exactly the manual declaration", stubs)
	}
}

// --- L2 golden run -----------------------------------------------------------

func TestLevel2RequiresWorkdir(t *testing.T) {
	dir := generateGatePack(t, gateAnswers("command"))
	_, rep := runGate(t, Options{PackDir: dir, Level: 2})
	if rep.Pass {
		t.Fatal("level 2 without -workdir must fail")
	}
	if !strings.Contains(rep.problemText(), "level 2 requires -workdir") {
		t.Fatalf("problems must explain the missing workdir, got:\n%s", rep.problemText())
	}
}

// --- default resolution (flag > $ARTEX_PACK_DIR > cwd-relative) --------------

// resolveDefaultDir: the explicit flag beats the environment.
func TestResolveDefaultDirExplicitFlagWins(t *testing.T) {
	t.Setenv("ARTEX_PACK_DIR", t.TempDir())
	got, err := resolveDefaultDir("/some/explicit/pack", "ARTEX_PACK_DIR", filepath.Join("examples", "dev"))
	if err != nil {
		t.Fatalf("resolveDefaultDir: %v", err)
	}
	if got != "/some/explicit/pack" {
		t.Fatalf("got %q, want the explicit flag value", got)
	}
}

// resolveDefaultDir: with no flag, the environment variable supplies the
// value.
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

// resolveDefaultDir: neither flag nor env — the documented default is
// <cwd>/<defaultRel>, even when the flag value is whitespace only.
func TestResolveDefaultDirCwdRelativeFallback(t *testing.T) {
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

// The whole point of the resolution change: defaults must not depend on
// where the binary was built. Resolve from a cwd that has no examples/dev
// at all and check the returned path is cwd-anchored, not some source-tree
// path.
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
