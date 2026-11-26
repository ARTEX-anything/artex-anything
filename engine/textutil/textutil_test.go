package textutil

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncRunesShortInputUnchanged(t *testing.T) {
	for _, s := range []string{"", "abc", " hello "} {
		if got := TruncRunes(s, 10); got != s {
			t.Fatalf("TruncRunes(%q, 10) = %q, want unchanged", s, got)
		}
	}
}

func TestTruncRunesExactLengthUnchanged(t *testing.T) {
	s := "abcdef"
	if got := TruncRunes(s, 6); got != s {
		t.Fatalf("exact-length input was marked truncated: %q", got)
	}
}

func TestTruncRunesCutsAtRuneBoundary(t *testing.T) {
	// 4 CJK runes (multi-byte each): n=2 must keep exactly the first 2
	// runes — no split characters, no byte-count confusion.
	s := "世界你好"
	got := TruncRunes(s, 2)
	if !utf8.ValidString(got) {
		t.Fatalf("result is not valid UTF-8: %q", got)
	}
	if !strings.HasPrefix(got, "世界") || strings.Contains(got, "你好") {
		t.Fatalf("TruncRunes(%q, 2) = %q, want 世界 + marker", s, got)
	}
	if !strings.Contains(got, "…(truncated)") {
		t.Fatalf("truncated result must carry the marker, got %q", got)
	}
}

func TestTruncRunesMixedScriptCountsRunesNotBytes(t *testing.T) {
	// "a世界b" is 4 runes / 7 bytes; an n of 4 must keep the whole string
	// even though its byte length exceeds 4.
	s := "a世界b"
	if got := TruncRunes(s, 4); got != s {
		t.Fatalf("TruncRunes(%q, 4) = %q, want unchanged (n counts runes)", s, got)
	}
	if got := TruncRunes(s, 3); !strings.HasPrefix(got, "a世界") || strings.Contains(got, "b") {
		t.Fatalf("TruncRunes(%q, 3) = %q, want a世界 + marker", s, got)
	}
}

func TestTruncRunesEmojiBoundaries(t *testing.T) {
	s := "ok👍👍"
	got := TruncRunes(s, 2)
	if got != "ok"+" …(truncated)" {
		t.Fatalf("TruncRunes(%q, 2) = %q, want \"ok\" + marker (emoji kept whole)", s, got)
	}
}
