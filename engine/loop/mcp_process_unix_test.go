//go:build !windows

package loop

import (
	"os"
	"syscall"
)

// processAlive reports whether the fixture child with this pid is still
// running (signal 0 probe; the norma stdio client reaps the process it
// kills, so no zombie shows up here).
func processAlive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	return p.Signal(syscall.Signal(0)) == nil
}
