// Package textutil holds small text helpers shared across the engine
// packages (loop, provers) and internal/manager.
package textutil

// TruncRunes truncates s to at most n runes, appending an explicit marker
// when content was cut. Rune-boundary safe: n counts runes, not bytes, so
// multi-byte text (CJK, emoji) never splits mid-character. The marker is
// deliberate — these results land in logs and activity rows, and a
// silently shortened line must be distinguishable from a complete one.
func TruncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + " …(truncated)"
}
