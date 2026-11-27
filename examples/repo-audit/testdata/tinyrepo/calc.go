// Package tinyaudit is a deliberately flawed fixture repository for the
// repo-audit example pack. Every file plants known issues across the six
// audit dimensions (dependency hygiene, error handling, test coverage,
// documentation accuracy, security-sensitive patterns, dead code) so an
// audit campaign has real findings to discover. Do NOT fix these issues in
// place — the pack's golden run expects them.
package tinyaudit

// Add returns the sum of a and b. (Healthy reference point: Add is tested.)
func Add(a, b int) int {
	return a + b
}

// Divide returns a / b.
//
// KNOWN ISSUE (error-handling): Divide divides by zero without a guard and
// panics on Divide(x, 0), although README.md claims it returns
// ErrDivideByZero — which does not exist anywhere in this package.
func Divide(a, b int) int {
	return a / b
}
