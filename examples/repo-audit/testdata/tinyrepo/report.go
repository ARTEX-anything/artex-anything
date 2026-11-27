package tinyaudit

import "fmt"

// legacyFlag toggles the legacy rendering path.
//
// KNOWN ISSUE (dead-code): nothing in the repository reads legacyFlag.
const legacyFlag = false

// unusedHelper formats a legacy badge line.
//
// KNOWN ISSUE (dead-code): unusedHelper is never called from anywhere in
// the repository (nor exported to any consumer — the module has no main).
func unusedHelper(name string) string {
	return fmt.Sprintf("badge:%s", name)
}

// RenderBadge renders the status badge for name.
//
// KNOWN ISSUE (dead-code): the final return statement is unreachable — the
// preceding return exits the function on every path.
func RenderBadge(name, status string) string {
	if status == "" {
		status = "unknown"
	}
	badge := unusedHelper(name) + "/" + status
	return fmt.Sprintf("[%s]", badge)
	return fmt.Sprintf("[%s]", status) // unreachable
}
