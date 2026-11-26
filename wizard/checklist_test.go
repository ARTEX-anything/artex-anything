package wizard

// Golden-file style test for the one canonical review checklist
// (wizard/checklist.go): cmd/wizard and cmd/interview both print this, and
// Generate's REVIEW.md template covers the same items, so a silent edit
// here must be an explicit golden update, not drift.

import (
	"bytes"
	"strings"
	"testing"
)

func TestPrintReviewChecklistGolden(t *testing.T) {
	var buf bytes.Buffer
	PrintReviewChecklist(&buf, "my-pack")
	got := buf.String()

	want := `
Draft pack generated in my-pack and it passed pack.ValidatePack.

REVIEW CHECKLIST — verify each item before using this pack:
  1. Identity: every dedupKey field will actually be provided by agents
     (is the entity identity real, or will inserts silently collide?)
  2. Prover: the prover command exits nonzero on failure and zero on
     success (run it once by hand against a known-failing state).
  3. Tools: every declared tool command is safe to run autonomously,
     without human confirmation.
  4. Guard: the deny patterns cover the destructive operations of this
     domain (deletes, force-pushes, network egress, ...).
  5. Language: the generated prompt doctrine language matches the pack's
     Language setting.
  6. Assumptions: anything answered without you (interactive wizard: the
     defaults you accepted; interview: the surveyor's assumptions — read
     the interview transcript; non-interactive sessions note assumptions
     in the surveyor's final summary).

Next step — machine-check the pack against its own provers:
  go run ./cmd/artex verify -pack my-pack -workdir <workdir> -goal "<one golden task>"
`
	if got != want {
		t.Fatalf("checklist drifted from the golden text.\ngot:\n%s\nwant:\n%s", got, want)
	}
}

// Every numbered item is present and the pack dir is interpolated into both
// the header and the verify-pack hint (a checklist that names no pack is
// review-theater).
func TestPrintReviewChecklistCoversItemsAndPackDir(t *testing.T) {
	var buf bytes.Buffer
	PrintReviewChecklist(&buf, "generated-pack")
	got := buf.String()

	for i, fragment := range []string{
		"generated-pack and it passed pack.ValidatePack",
		"1. Identity", "2. Prover", "3. Tools", "4. Guard", "5. Language", "6. Assumptions",
		"go run ./cmd/artex verify -pack generated-pack",
	} {
		if !strings.Contains(got, fragment) {
			t.Errorf("checklist missing item %d: %q", i+1, fragment)
		}
	}
	if strings.Count(got, "generated-pack") < 2 {
		t.Errorf("pack dir must appear in the header and the verify-pack hint, got:\n%s", got)
	}
}
