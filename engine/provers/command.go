package provers

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/artex-anything/artex-anything/pack"
)

// commandProver is the builtin "command" prover kind: run a command in the
// pack-declared workdir and pass iff it exits zero (passWhen: exitZero, the
// only supported value for this kind). Stdout and stderr are merged; the last
// summaryTailBytes of the combined output become the verdict summary so the
// planner can read the failure reason without re-running anything.
type commandProver struct {
	builtin
}

func newCommandProver(spec pack.ProverSpec, cfg config) (Prover, error) {
	if len(spec.Command) == 0 {
		return nil, fmt.Errorf("provers: prover %q (kind command): command is required", spec.Name)
	}
	switch pw := spec.PassWhen; pw {
	case "", "exitZero":
		// default is exitZero
	default:
		return nil, fmt.Errorf("provers: prover %q (kind command): passWhen %q not supported (only \"exitZero\")", spec.Name, pw)
	}
	c := &commandProver{builtin{spec: spec, cfg: cfg}}
	c.verifyFn = c.verify
	return c, nil
}

func (c *commandProver) verify(ctx context.Context, req pack.VerifyRequest) (pack.Verdict, error) {
	spec := c.spec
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
	// The deadline kill takes down the direct child; grandchildren (e.g. the
	// test binary under `go run`/`go test`) can keep the output pipes open
	// forever. WaitDelay forces Wait to return so the timeout is real.
	cmd.WaitDelay = waitDelayAfterKill
	// Pass the host environment through (go toolchain, PATH, tokens the
	// prover legitimately needs) plus ARTIFACTS_DIR per the pack spec.
	cmd.Env = append(os.Environ(), "ARTIFACTS_DIR="+req.ArtifactsDir)

	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out

	if err := cmd.Start(); err != nil {
		// Prover never ran: infrastructure failure, not a failed check.
		return pack.Verdict{}, fmt.Errorf("provers: prover %q: starting command %v: %w", spec.Name, spec.Command, err)
	}
	runErr := cmd.Wait()

	summary := tail(strings.TrimSpace(out.String()), summaryTailBytes)

	if runCtx.Err() == context.DeadlineExceeded {
		// Verdict discipline (ARTEX retester.go): a check that could not
		// complete is inconclusive-side (error), never a silent pass.
		return pack.Verdict{
			Result:  pack.VerdictError,
			Summary: fmt.Sprintf("command %v timed out after %s; output tail:\n%s", spec.Command, timeout, summary),
		}, nil
	}

	exitCode := 0
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			exitCode = ee.ExitCode()
		} else {
			return pack.Verdict{}, fmt.Errorf("provers: prover %q: running command %v: %w", spec.Name, spec.Command, runErr)
		}
	}

	if exitCode == 0 {
		return pack.Verdict{
			Result: pack.VerdictPass,
			Summary: fmt.Sprintf("command %v exited 0 (pass); output tail:\n%s",
				spec.Command, summary),
		}, nil
	}
	return pack.Verdict{
		Result: pack.VerdictFail,
		Summary: fmt.Sprintf("command %v exited %d (fail); output tail:\n%s",
			spec.Command, exitCode, summary),
	}, nil
}
