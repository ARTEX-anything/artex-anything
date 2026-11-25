package provers

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/pack"
)

// proverRunner mirrors graphtools.ProverRunner's method set (kept local so
// the test does not import the Phase-2 graphtools package, which is
// mid-write). Structural satisfaction is the whole point: a provers.Prover
// value drops into graphtools.Deps.Provers unchanged.
type proverRunner interface {
	Run(ctx context.Context, taskID int64, goal engine.Node, evidence []engine.Node) (bool, string, error)
}

// namedRunner is the engine-facing resolution entry point (Registry.Run).
type namedRunner interface {
	Run(ctx context.Context, name string, taskID int64, goal engine.Node, evidence []engine.Node) (bool, string, error)
}

var (
	_ proverRunner = Prover(nil)
	_ namedRunner  = (*Registry)(nil)
)

var noopGoal = engine.Node{ID: 1, Kind: "goal", State: "open", Payload: map[string]any{"criteria": "build passes"}}

// goToolPath is "" when no go toolchain is on PATH (tests then skip).
var goToolPath = func() string {
	p, err := exec.LookPath("go")
	if err != nil {
		return ""
	}
	return p
}()

func goBin(t *testing.T) []string {
	t.Helper()
	if _, err := os.Stat(goToolPath); err != nil {
		t.Skipf("go toolchain not found: %v", err)
	}
	return []string{goToolPath}
}

func TestCommandPass(t *testing.T) {
	p, err := New(pack.ProverSpec{
		Name: "build", Kind: "command",
		Command: append(goBin(t), "version"),
	}, WithArtifactsDir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	ok, summary, err := p.Run(context.Background(), 7, noopGoal, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("expected pass, got fail; summary: %s", summary)
	}
	if !strings.Contains(summary, "go version") {
		t.Fatalf("summary should include command output tail, got: %s", summary)
	}
	if !strings.Contains(summary, "exited 0") {
		t.Fatalf("summary should mention exit status, got: %s", summary)
	}
}

func TestCommandFailWithTail(t *testing.T) {
	p, err := New(pack.ProverSpec{
		Name: "build", Kind: "command",
		Command: append(goBin(t), "this-is-not-a-go-command"),
	})
	if err != nil {
		t.Fatal(err)
	}
	ok, summary, err := p.Run(context.Background(), 7, noopGoal, nil)
	if err != nil {
		t.Fatal(err) // non-zero exit is a verdict, not an error
	}
	if ok {
		t.Fatalf("expected fail, got pass; summary: %s", summary)
	}
	if !strings.Contains(summary, "unknown command") {
		t.Fatalf("summary should include stderr tail, got: %s", summary)
	}
	if !strings.Contains(summary, "exited") {
		t.Fatalf("summary should mention the exit code, got: %s", summary)
	}
}

func TestCommandPassWhenValidation(t *testing.T) {
	_, err := New(pack.ProverSpec{Name: "x", Kind: "command", Command: goBin(t), PassWhen: "outputContains"})
	if err == nil || !strings.Contains(err.Error(), `passWhen "outputContains" not supported`) {
		t.Fatalf("want unsupported passWhen error, got: %v", err)
	}
	if _, err := New(pack.ProverSpec{Name: "x", Kind: "command"}); err == nil {
		t.Fatal("want error for empty command")
	}
}

// writeHelper writes a tiny Go program into dir and returns the exec argv
// (go run) for it. Used to test env passthrough, workdir, and timeouts in a
// Windows-safe, cross-platform way (no shell involved).
func writeHelper(t *testing.T, body string) []string {
	t.Helper()
	dir := t.TempDir()
	src := "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc main() {\n\t" + body + "\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return append(goBin(t), "run", filepath.Join(dir, "main.go"))
}

func TestCommandArtifactsDirEnv(t *testing.T) {
	artDir := t.TempDir()
	cmd := writeHelper(t, `fmt.Println("ARTIFACTS_DIR=" + os.Getenv("ARTIFACTS_DIR")); os.Exit(1)`)
	p, err := New(pack.ProverSpec{Name: "env", Kind: "command", Command: cmd}, WithArtifactsDir(artDir))
	if err != nil {
		t.Fatal(err)
	}
	ok, summary, err := p.Run(context.Background(), 7, noopGoal, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("helper exits 1, expected fail")
	}
	if !strings.Contains(summary, "ARTIFACTS_DIR="+artDir) {
		t.Fatalf("ARTIFACTS_DIR not passed through; summary: %s", summary)
	}
}

func TestCommandTimeout(t *testing.T) {
	dir := t.TempDir()
	src := "package main\n\nimport (\n\t\"fmt\"\n\t\"time\"\n)\n\nfunc main() {\n\tfmt.Println(\"sleeping\")\n\ttime.Sleep(10 * time.Second)\n}\n"
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := append(goBin(t), "run", filepath.Join(dir, "main.go"))

	p, err := New(pack.ProverSpec{Name: "slow", Kind: "command", Command: cmd}, WithTimeout(300*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	ok, summary, err := p.Run(context.Background(), 7, noopGoal, nil)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("timeout not enforced (took %s)", time.Since(start))
	}
	if ok {
		t.Fatal("timed-out run must not pass")
	}
	if !strings.Contains(summary, "timed out") {
		t.Fatalf("summary should mention the timeout, got: %s", summary)
	}
}

func TestNewUnimplementedKinds(t *testing.T) {
	for _, kind := range []string{"manual", "scheduled", "custom"} {
		_, err := New(pack.ProverSpec{Name: "x", Kind: kind})
		if err == nil || !strings.Contains(err.Error(), `has no builtin implementation`) {
			t.Fatalf("kind %s: want no-builtin error, got: %v", kind, err)
		}
	}
}

func TestRegistry(t *testing.T) {
	specs := []pack.ProverSpec{
		{Name: "build", Kind: "command", Command: append(goBin(t), "version")},
		{Name: "nop", Kind: "command", Command: append(goBin(t), "this-is-not-a-go-command")},
	}
	reg, err := NewRegistry(specs, WithArtifactsDir(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	if names := reg.Names(); len(names) != 2 || names[0] != "build" || names[1] != "nop" {
		t.Fatalf("Names() = %v", names)
	}
	ok, _, err := reg.Run(context.Background(), "build", 7, noopGoal, nil)
	if err != nil || !ok {
		t.Fatalf("Run(build): ok=%v err=%v", ok, err)
	}
	// Runner(name) yields a graphtools.ProverRunner-compatible view.
	runner, err := reg.Runner("build")
	if err != nil {
		t.Fatal(err)
	}
	if ok2, _, _ := runner.Run(context.Background(), 7, noopGoal, nil); !ok2 {
		t.Fatal("Runner(build).Run should pass")
	}
	if _, err := reg.Runner("nosuch"); err == nil || !strings.Contains(err.Error(), `unknown prover "nosuch"`) {
		t.Fatalf("Runner(nosuch) error, got: %v", err)
	}
	ok, summary, err := reg.Run(context.Background(), "nop", 7, noopGoal, nil)
	if err != nil {
		t.Fatal(err) // non-zero exit is a verdict, not an error
	}
	if ok {
		t.Fatal("nop must fail")
	}
	if !strings.Contains(summary, "exited") {
		t.Fatalf("nop fail summary should carry exit status, got: %s", summary)
	}
	if _, _, err := reg.Run(context.Background(), "nosuch", 7, noopGoal, nil); err == nil || !strings.Contains(err.Error(), `unknown prover "nosuch"`) {
		t.Fatalf("want unknown-prover error, got: %v", err)
	}
}

func TestRegistryRejectsUnimplementedKind(t *testing.T) {
	_, err := NewRegistry([]pack.ProverSpec{
		{Name: "build", Kind: "command", Command: goBin(t)},
		{Name: "signoff", Kind: "manual", Approvers: []string{"main"}},
	})
	if err == nil || !strings.Contains(err.Error(), `has no builtin implementation`) {
		t.Fatalf("want aggregate error mentioning manual, got: %v", err)
	}
}

func TestRegistryRegisterCustom(t *testing.T) {
	reg, err := NewRegistry(nil)
	if err != nil {
		t.Fatal(err)
	}
	err = reg.Register(&stubProver{spec: pack.ProverSpec{Name: "custom-thing", Kind: "custom"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := reg.Run(context.Background(), "custom-thing", 7, noopGoal, nil); err != nil {
		t.Fatalf("registered stub should resolve: %v", err)
	}
	if err := reg.Register(nil); err == nil {
		t.Fatal("want error registering nil prover")
	}
}

// stubProver is a minimal Prover for Register tests.
type stubProver struct{ spec pack.ProverSpec }

func (s *stubProver) Spec() pack.ProverSpec { return s.spec }
func (s *stubProver) Run(ctx context.Context, taskID int64, goal engine.Node, evidence []engine.Node) (bool, string, error) {
	return true, "stub pass", nil
}
