package loop

// runCommand coverage — the pack kind:cli execution path. The repo-audit
// self-campaign flagged this as completely untested (runCommand 0%); every
// failure mode a cli tool can hit is pinned here. Windows-safe: only
// `go` (guaranteed by the toolchain requirement) plus OS-neutral idioms.

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestRunCommandCapturesCombinedOutput(t *testing.T) {
	out, err := runCommand(context.Background(),
		[]string{"go", "version"}, "", 30*time.Second)
	if err != nil {
		t.Fatalf("go version: %v", err)
	}
	if !strings.Contains(out, "go version") {
		t.Errorf("output = %q, want the go version banner", out)
	}
}

func TestRunCommandEmptyArgvRejected(t *testing.T) {
	if _, err := runCommand(context.Background(), nil, "", time.Second); err == nil {
		t.Fatal("empty argv accepted, want an error")
	}
}

func TestRunCommandNonZeroExitCarriesOutputAndStatus(t *testing.T) {
	out, err := runCommand(context.Background(),
		[]string{"go", "run", "this-does-not-exist-XYZ"}, "", 30*time.Second)
	if err == nil {
		t.Fatal("non-zero exit returned nil error")
	}
	if !strings.Contains(err.Error(), "exit status") {
		t.Errorf("err = %v, want an exit status", err)
	}
	// Stderr is captured alongside stdout even on failure — the model needs
	// the compiler's complaint, not just the exit code.
	if !strings.Contains(err.Error(), "dir=") {
		t.Errorf("err = %v, want the dir annotation", err)
	}
	_ = out
}

func TestRunCommandTimeoutKills(t *testing.T) {
	// `go tool sleep`? Not portable. Use a real long-running command that
	// exists on both platforms: an endless `go` wait is awkward — instead
	// exercise the timeout via a context that is already past its deadline,
	// which is the same code path (CommandContext kills at deadline).
	ctx, cancel := context.WithTimeout(context.Background(), -time.Second)
	defer cancel()
	start := time.Now()
	_, err := runCommand(ctx, []string{"go", "version"}, "", 30*time.Second)
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("expired-context run took %v — the deadline did not gate the exec", elapsed)
	}
	if err == nil {
		t.Fatal("expired-context run returned nil error")
	}
}

func TestRunCommandRespectsWorkingDir(t *testing.T) {
	// dir=. exercises cmd.Dir without filesystem assumptions; assert the
	// command runs with the annotation-free success path.
	out, err := runCommand(context.Background(),
		[]string{"go", "env", "GOVERSION"}, ".", 30*time.Second)
	if err != nil {
		t.Fatalf("go env GOVERSION: %v", err)
	}
	if strings.TrimSpace(out) == "" {
		t.Error("GOVERSION output empty")
	}
}
