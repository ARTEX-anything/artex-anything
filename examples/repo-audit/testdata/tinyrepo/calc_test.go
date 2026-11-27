package tinyaudit

import "testing"

// TestAdd is the ONLY test in the repository.
//
// KNOWN ISSUE (test-coverage): Divide, LoadConfig, Fetch, RenderBadge,
// RunApp, and everything else have zero test coverage, although README.md
// claims full coverage.
func TestAdd(t *testing.T) {
	if got := Add(2, 3); got != 5 {
		t.Fatalf("Add(2, 3) = %d, want 5", got)
	}
}
