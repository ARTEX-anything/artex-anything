package pack

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validPackYAML = `apiVersion: artex-anything.dev/v1alpha1
name: testpack
version: 0.1.0
domain:
  entities:
    - {name: thing, dedupKey: [id]}
  nodes:
    goalTemplate:
      prover: build
      autoProve: true
roles:
  - {key: planner, kind: planner, prompt: prompts/planner.md}
  - {key: worker, kind: worker, prompt: prompts/worker.md}
  - {key: main, kind: main, prompt: prompts/main.md}
provers:
  - name: build
    kind: command
    command: [go, build, ./...]
    passWhen: exitZero
`

// writePack writes a pack dir with the given pack.yaml plus the three prompt
// files (unless names is empty). Returns the dir.
func writePack(t *testing.T, yaml string, withPrompts bool) string {
	t.Helper()
	dir := t.TempDir()
	if withPrompts {
		pd := filepath.Join(dir, "prompts")
		if err := os.MkdirAll(pd, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{"planner.md", "worker.md", "main.md"} {
			if err := os.WriteFile(filepath.Join(pd, p), []byte("prompt"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "pack.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func expectProblems(t *testing.T, dir string, wantSubstrings ...string) {
	t.Helper()
	err := ValidatePack(dir)
	if err == nil {
		t.Fatalf("expected validation problems, got nil")
	}
	msg := err.Error()
	for _, want := range wantSubstrings {
		if !strings.Contains(msg, want) {
			t.Fatalf("expected problem containing %q, got:\n%s", want, msg)
		}
	}
}

func TestValidateValidPack(t *testing.T) {
	dir := writePack(t, validPackYAML, true)
	if err := ValidatePack(dir); err != nil {
		t.Fatalf("valid pack should pass, got:\n%s", err)
	}
}

func TestValidateReportsAllProblems(t *testing.T) {
	y := strings.ReplaceAll(validPackYAML, "name: build\n    kind: command\n    command: [go, build, ./...]\n    passWhen: exitZero",
		"name: build\n    kind: judge\n    rubric: policies/missing-rubric.md")
	dir := writePack(t, y, false) // prompts intentionally missing too
	expectProblems(t, dir,
		"roles[0].prompt: file not found: prompts/planner.md",
		"roles[1].prompt: file not found: prompts/worker.md",
		"roles[2].prompt: file not found: prompts/main.md",
		"provers[0].rubric: file not found: policies/missing-rubric.md",
	)
}

func TestValidateMissingPromptFile(t *testing.T) {
	y := strings.ReplaceAll(validPackYAML, "prompt: prompts/planner.md", "prompt: prompts/nope.md")
	dir := writePack(t, y, true)
	expectProblems(t, dir, "roles[0].prompt: file not found: prompts/nope.md")
}

func TestValidateUnknownGoalTemplateProver(t *testing.T) {
	y := strings.ReplaceAll(validPackYAML, "prover: build", "prover: nosuch")
	dir := writePack(t, y, true)
	expectProblems(t, dir, `domain.nodes.goalTemplate.prover: prover "nosuch" not declared in provers[]`)
}

func TestValidateAutoProveWithoutProver(t *testing.T) {
	y := strings.ReplaceAll(validPackYAML, "      prover: build\n      autoProve: true", "      autoProve: true")
	dir := writePack(t, y, true)
	expectProblems(t, dir, "autoProve: true requires goalTemplate.prover to be set")
}

func TestValidateSecretWithDefault(t *testing.T) {
	y := validPackYAML + `variables:
  - {name: API_KEY, secret: true, required: true, default: "hunter2"}
`
	dir := writePack(t, y, true)
	expectProblems(t, dir, "required secret variables must not carry a default")
}

func TestValidateCLIToolWithoutCommand(t *testing.T) {
	y := validPackYAML + `tools:
  - {name: lint, kind: cli, roles: [worker]}
`
	dir := writePack(t, y, true)
	expectProblems(t, dir, "kind cli requires a non-empty command")
}

func TestValidateToolKindRequirements(t *testing.T) {
	y := validPackYAML + `tools:
  - {name: mcp_bad, kind: mcp, mcpServer: s}
  - {name: proc_bad, kind: inprocess}
  - {name: ovr_bad, kind: override, target: not_an_engine_tool}
  - {name: weird, kind: teleport}
`
	dir := writePack(t, y, true)
	expectProblems(t, dir,
		"kind mcp requires mcpTool",
		"kind inprocess requires builtin handler id",
		`override target "not_an_engine_tool" not found in engine tool set`,
		"unknown kind \"teleport\"",
	)
}

func TestValidateBadParentRef(t *testing.T) {
	y := strings.ReplaceAll(validPackYAML,
		"- {name: thing, dedupKey: [id]}",
		"- {name: thing, dedupKey: [id]}\n    - {name: subthing, dedupKey: [id], parents: [nonexistent]}")
	dir := writePack(t, y, true)
	expectProblems(t, dir, `parents[0]: parent entity type "nonexistent" not declared`)
}

func TestValidateDedupKeyRules(t *testing.T) {
	y := strings.ReplaceAll(validPackYAML,
		"- {name: thing, dedupKey: [id]}",
		"- {name: softthing, softIdentity: true}\n    - {name: hardthing}\n    - {name: paththing, dedupKey: [a.b]}")
	dir := writePack(t, y, true)
	expectProblems(t, dir,
		"hardthing): dedupKey is required",
		`dedupKey[0]: field "a.b" must be a simple name`,
	)
}

func TestValidateRoleKeysAndDuplicates(t *testing.T) {
	y := strings.ReplaceAll(validPackYAML,
		"  - {key: main, kind: main, prompt: prompts/main.md}",
		"  - {key: main, kind: main, prompt: prompts/main.md}\n  - {key: main, kind: main, prompt: prompts/main.md}")
	dir := writePack(t, y, true)
	expectProblems(t, dir, `role key "main" declared 2 times`)
}

func TestValidateProverAndToolNamesUnique(t *testing.T) {
	y := validPackYAML + `  - name: build
    kind: command
    command: [true]
tools:
  - {name: lint, kind: cli, command: [lint]}
  - {name: lint, kind: cli, command: [lint2]}
`
	dir := writePack(t, y, true)
	expectProblems(t, dir, "duplicate prover name", "duplicate tool name")
}

func TestValidateRoleToolNames(t *testing.T) {
	y := strings.ReplaceAll(validPackYAML,
		"  - {key: planner, kind: planner, prompt: prompts/planner.md}",
		"  - {key: planner, kind: planner, prompt: prompts/planner.md, tools: [graph_overview, run_tests, mystery_tool]}")
	dir := writePack(t, y, true)
	expectProblems(t, dir, `tool "mystery_tool" is neither a reserved engine tool nor declared in tools[]`)
}

// Regression: a role binding that names a DECLARED cli tool used to validate
// cleanly but was a silent runtime no-op (cli tools attach via tools[].roles
// scoping — the engine warned "binding is a no-op" per session). Validation
// now rejects it with the corrective guidance.
func TestValidateRoleBindingOfCliToolRejected(t *testing.T) {
	y := validPackYAML + `tools:
  - {name: lint, kind: cli, command: [lint], roles: [worker]}
`
	y = strings.ReplaceAll(y,
		"  - {key: planner, kind: planner, prompt: prompts/planner.md}",
		"  - {key: planner, kind: planner, prompt: prompts/planner.md, tools: [graph_overview, lint]}")
	dir := writePack(t, y, true)
	expectProblems(t, dir, `tool "lint" is kind cli: cli/inprocess tools attach via their tools[].roles scoping, not role tool lists`)
}

func TestValidateJudgePolicyAndMetrics(t *testing.T) {
	y := validPackYAML + `metrics:
  - {name: coverage, builtin: true}
  - {name: bogus_metric, fromProver: nosuch}
guard:
  judgePolicy: policies/nope.md
`
	dir := writePack(t, y, true)
	expectProblems(t, dir,
		"guard.judgePolicy: file not found: policies/nope.md",
		`fromProver: prover "nosuch" not declared in provers[]`,
	)
}

// TestValidateDevPack validates the shipped reference pack; it must pass once
// the prompts/ and policies/ content files exist. Skipped when run from a
// checkout without examples/dev.
func TestValidateDevPack(t *testing.T) {
	dir := filepath.Join("..", "examples", "dev")
	if _, err := os.Stat(filepath.Join(dir, "pack.yaml")); err != nil {
		t.Skipf("examples/dev not present: %v", err)
	}
	if err := ValidatePack(dir); err != nil {
		t.Fatalf("examples/dev pack should validate, got:\n%s", err)
	}
}

// TestReservedEngineToolsIsSingleSource pins pack.ReservedEngineTools — the
// single source the engine, cmd/verify-pack, and the wizard must all consume —
// against the graph tools the engine actually registers. The registered names
// are hardcoded here (copied from engine/graphtools/tools.go allTools) because
// pack cannot import engine without an import cycle. Drift is flagged in both
// directions: a registered tool missing from the list would make packs
// referencing it fail validation; an unknown extra name would silently
// whitelist a tool the engine never provides.
func TestReservedEngineToolsIsSingleSource(t *testing.T) {
	// engine/graphtools/tools.go (*GraphTools).allTools — the complete
	// registered graph-tool set.
	registered := []string{
		"set_goals",
		"add_intent",
		"record_fact",
		"report_finding",
		"insert_entities",
		"prove_goal",
		"graph_overview",
		"node_detail",
		"list_facts",
		"get_worker_output",
		"expand_digest",
	}
	// Reserved vocabulary the engine does not (yet) register, documented in
	// the ReservedEngineTools comment (docs/design/00-domainpack.md §6) and
	// referenced by examples/dev and wizard output.
	reservedUnregistered := []string{
		"get_worker_trace",
		"search_all_worker_traces",
		"list_worker_traces",
	}

	set := make(map[string]bool, len(ReservedEngineTools))
	for _, n := range ReservedEngineTools {
		if set[n] {
			t.Errorf("duplicate entry %q in ReservedEngineTools", n)
		}
		set[n] = true
	}
	for _, n := range registered {
		if !set[n] {
			t.Errorf("engine-registered graph tool %q missing from ReservedEngineTools — packs referencing it would fail validation", n)
		}
	}
	for _, n := range reservedUnregistered {
		if !set[n] {
			t.Errorf("documented reserved tool %q missing from ReservedEngineTools — examples/dev and wizard output would stop validating", n)
		}
	}
	if len(ReservedEngineTools) != len(registered)+len(reservedUnregistered) {
		t.Errorf("ReservedEngineTools has %d entries, want exactly %d registered + %d documented-reserved names; "+
			"update this test and the ReservedEngineTools comment together", len(ReservedEngineTools),
			len(registered), len(reservedUnregistered))
	}
}

// TestValidateEnrichmentJobs covers the enrichment[] negative paths
// end-to-end through the YAML loader (complementing the conformance rows).
func TestValidateEnrichmentJobs(t *testing.T) {
	y := validPackYAML + `enrichment:
  - {entityTypes: [thing], builtin: idx}
  - {name: dup, entityTypes: [thing], builtin: idx}
  - {name: dup, entityTypes: [thing], builtin: idx}
  - {name: ghosty, entityTypes: [nonexistent], builtin: idx}
  - {name: both, entityTypes: [thing], builtin: idx, command: [tool]}
  - {name: neither, entityTypes: [thing]}
  - {name: hasty, entityTypes: [thing], builtin: idx, cooldownSeconds: 5}
`
	dir := writePack(t, y, true)
	expectProblems(t, dir,
		"enrichment[0]: name is required",
		"duplicate enrichment job name",
		`entityTypes[0]: entity type "nonexistent" not declared in domain.entities`,
		"command and builtin are mutually exclusive",
		"enrichment[5] (neither): requires command or builtin",
		"cooldownSeconds: 5 below the schema minimum 30",
	)
}

// TestValidateTuningMinimums covers the tuning/overviewCaps negative paths
// through the YAML loader.
func TestValidateTuningMinimums(t *testing.T) {
	y := validPackYAML + `tuning:
  debounceMs: 10
  heartbeatSeconds: 1
  frontierTopN: -1
  workers: -1
  coldRounds: -2
  coldMinGroup: 1
  overviewCaps: {openIntents: -3, digests: -4}
`
	dir := writePack(t, y, true)
	expectProblems(t, dir,
		"tuning.debounceMs: 10 below the schema minimum 100",
		"tuning.heartbeatSeconds: 1 below the schema minimum 60",
		"tuning.frontierTopN: -1 below the schema minimum 1",
		"tuning.workers: -1 below the schema minimum 1",
		"tuning.coldRounds: -2 below the schema minimum 1",
		"tuning.coldMinGroup: 1 below the schema minimum 2",
		"tuning.overviewCaps.openIntents: -3 must be positive",
		"tuning.overviewCaps.digests: -4 must be positive",
	)
}

// TestValidateWorkerModelAndBudget covers the cost-governance fields:
// roles[].model (worker model routing) and tuning.budgetTokens (run token
// budget).
func TestValidateWorkerModelAndBudget(t *testing.T) {
	// A declared worker model and a positive budget pass.
	y := strings.ReplaceAll(validPackYAML,
		"{key: worker, kind: worker, prompt: prompts/worker.md}",
		"{key: worker, kind: worker, prompt: prompts/worker.md, model: cheap-model}") +
		"tuning:\n  budgetTokens: 500000\n"
	dir := writePack(t, y, true)
	if err := ValidatePack(dir); err != nil {
		t.Fatalf("worker model + positive budget should pass, got:\n%s", err)
	}
	p, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := p.RoleByKey("worker"); r.Model != "cheap-model" {
		t.Errorf("worker role model = %q, want cheap-model", r.Model)
	}
	if p.Tuning.BudgetTokens != 500000 {
		t.Errorf("budgetTokens = %d, want 500000", p.Tuning.BudgetTokens)
	}

	// A whitespace-only model is a silent no-op routing override — rejected.
	bad := strings.ReplaceAll(validPackYAML,
		"{key: worker, kind: worker, prompt: prompts/worker.md}",
		"{key: worker, kind: worker, prompt: prompts/worker.md, model: \"  \"}")
	expectProblems(t, writePack(t, bad, true), "roles[1].model: model must be a non-empty string")

	// Negative budgets are rejected (0 = unlimited is legal).
	neg := validPackYAML + "tuning:\n  budgetTokens: -5\n"
	expectProblems(t, writePack(t, neg, true), "tuning.budgetTokens: -5 must be >= 0 (0 = unlimited)")
}

// TestValidateRepoAuditPack: the shipped repo-audit example validates —
// the flagship campaign-pack example must stay acceptance-gated like dev.
func TestValidateRepoAuditPack(t *testing.T) {
	dir := filepath.Join("..", "examples", "repo-audit")
	if _, err := os.Stat(filepath.Join(dir, "pack.yaml")); err != nil {
		t.Skipf("examples/repo-audit not present: %v", err)
	}
	if err := ValidatePack(dir); err != nil {
		t.Fatalf("examples/repo-audit pack should validate, got:\n%s", err)
	}
}
