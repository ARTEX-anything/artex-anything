package wizard

// checklist.go — the one canonical human review checklist for a generated
// draft pack. cmd/wizard (static wizard) and cmd/interview (agentic
// surveyor) used to carry near-identical private printers that drifted
// (different item 5, different footer); both now print this shared copy.
// wizard.Generate persists the same checklist in <packDir>/REVIEW.md (its
// template is pack-shaped and mentions the prover kind, so it stays a
// template — but the numbered items below are the checklist of record).

import (
	"fmt"
	"io"
)

// PrintReviewChecklist writes the review checklist for the draft pack in
// packDir: what a human must verify before trusting the pack, and the
// machine-checkable follow-up (the verify-pack gate).
func PrintReviewChecklist(w io.Writer, packDir string) {
	fmt.Fprintf(w, `
Draft pack generated in %s and it passed pack.ValidatePack.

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
  go run ./cmd/artex verify -pack %s -workdir <workdir> -goal "<one golden task>"
`, packDir, packDir)
}
