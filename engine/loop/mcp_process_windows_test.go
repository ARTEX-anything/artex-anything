//go:build windows

package loop

import (
	"fmt"
	"os/exec"
	"strings"
)

// processAlive reports whether the fixture child with this pid is still
// running (tasklist probe — Windows has no signal-based liveness check).
func processAlive(pid int) bool {
	out, err := exec.Command("tasklist", "/FI", fmt.Sprintf("PID eq %d", pid), "/NH", "/FO", "CSV").Output()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), fmt.Sprintf("%d", pid))
}
