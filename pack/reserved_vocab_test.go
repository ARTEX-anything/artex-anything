package pack

// Tests for the reserved-vocabulary wiring in Validate (checkReservedVocabulary):
// pack-declared names must not collide with the engine-owned namespaces
// (node kinds, edge relations, the intent state machine).

import (
	"strings"
	"testing"
)

// patch replaces the first occurrence of old in the valid-pack fixture,
// failing the test when old is absent.
func patch(t *testing.T, old, new string) string {
	t.Helper()
	if !strings.Contains(validPackYAML, old) {
		t.Fatalf("fixture patch: %q not found in the fixture yaml", old)
	}
	return strings.Replace(validPackYAML, old, new, 1)
}

func TestValidateRejectsToolNamedLikeNodeKind(t *testing.T) {
	y := validPackYAML + `tools:
  - {name: goal, kind: cli, command: [echo, hi], roles: [worker]}
`
	dir := writePack(t, y, true)
	expectProblems(t, dir,
		`tools[0] (goal): name "goal" collides with the engine-reserved node-kind vocabulary`)
}

func TestValidateRejectsProverNamedLikeNodeKind(t *testing.T) {
	y := patch(t, "name: build\n    kind: command", "name: fact\n    kind: command")
	dir := writePack(t, y, true)
	expectProblems(t, dir,
		`provers[0] (fact): name "fact" collides with the engine-reserved node-kind vocabulary`)
}

func TestValidateRejectsExtraRelationDuplicatingReserved(t *testing.T) {
	// An extra relation duplicating the reserved 'yields' is rejected; a
	// genuinely new one ('tracks') rides along to prove the block itself is
	// legal.
	y := patch(t, "roles:",
		"  edges:\n    extraRelations: [yields, tracks]\nroles:")
	dir := writePack(t, y, true)
	expectProblems(t, dir,
		`domain.edges.extraRelations[0]: relation "yields" is engine-reserved`)
}

func TestValidateAcceptsNonReservedExtraRelation(t *testing.T) {
	y := patch(t, "roles:",
		"  edges:\n    extraRelations: [tracks]\nroles:")
	dir := writePack(t, y, true)
	if err := ValidatePack(dir); err != nil {
		t.Fatalf("a genuinely new relation must validate, got:\n%s", err)
	}
}

func TestValidateRejectsIntentStateExtension(t *testing.T) {
	// The fixture already carries a domain.nodes block; extend it in place.
	y := patch(t, "  nodes:\n    goalTemplate:",
		"  nodes:\n    stateExtensions:\n      intent: [frozen]\n    goalTemplate:")
	dir := writePack(t, y, true)
	expectProblems(t, dir,
		`domain.nodes.stateExtensions: "intent" is engine-reserved`)
}
