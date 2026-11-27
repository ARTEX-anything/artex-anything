package pack

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

// This file is the drift "lint" between schema/pack.schema.json (the
// structural contract) and validate.go (the semantic enforcer). Every row
// pins one declared schema constraint to the Go validation that enforces it:
//
//   - schemaPath proves the schema still declares the constraint (JSON
//     pointer into pack.schema.json; if the schema drops it, the row fails
//     and both sides must be revisited);
//   - minimum / wantEnum / wantPattern additionally assert the schema's
//     declared VALUE matches what the Go side enforces;
//   - mutate/want (or yamlMutate for Load-level constraints) proves the Go
//     validator actually rejects a manifest violating the constraint.
//
// When you add a constraint to pack.schema.json, add a row here. When you add
// enforcement to validate.go, add a row here.

const conformanceAPIVersion = APIVersion

// conformancePack returns a minimal valid in-memory pack: the baseline every
// row mutates in exactly one place, so a row failure names its constraint.
func conformancePack() *Pack {
	return &Pack{
		APIVersion: conformanceAPIVersion,
		Name:       "confpack",
		Version:    "0.1.0",
		Domain: DomainSpec{
			Entities: []EntityType{{Name: "thing", DedupKey: []string{"id"}}},
		},
		Roles: []RoleSpec{
			{Key: "planner", Kind: "planner", Prompt: "prompts/planner.md"},
			{Key: "worker", Kind: "worker", Prompt: "prompts/worker.md"},
			{Key: "main", Kind: "main", Prompt: "prompts/main.md"},
		},
	}
}

// conformanceDir writes the prompt files the baseline pack references (shared
// by all rows of one test run).
func conformanceDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	pd := filepath.Join(dir, "prompts")
	if err := os.MkdirAll(pd, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"planner.md", "worker.md", "main.md"} {
		if err := os.WriteFile(filepath.Join(pd, p), []byte("prompt"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type confRow struct {
	name string
	// schemaPath is a JSON pointer (no leading #/) into pack.schema.json that
	// must resolve — the proof the schema declares this constraint.
	schemaPath string
	// minimum, when set, must equal the schema's numeric minimum at
	// schemaPath (the "both sides agree on the value" assertion).
	minimum *int
	// wantEnum, when set, must equal the schema's enum at schemaPath (as a
	// set).
	wantEnum []string
	// wantPattern, when set, must equal the schema's string pattern at
	// schemaPath — and the row's enforcement must use a regex with exactly
	// this source.
	wantPattern string
	// mutate builds the invalid in-memory pack for the rejection assertion.
	mutate func(p *Pack)
	// want is the problem substring the validator must report.
	want string
	// yamlMutate, when set, switches the row to the Load-level path: the
	// (correct) baseline YAML is mutated and Load must reject it.
	yamlMutate func(y string) string
}

func intPtr(i int) *int { return &i }

const conformanceBaselineYAML = `apiVersion: artex-anything.dev/v1alpha1
name: confpack
version: 0.1.0
domain:
  entities:
    - {name: thing, dedupKey: [id]}
roles:
  - {key: planner, kind: planner, prompt: prompts/planner.md}
  - {key: worker, kind: worker, prompt: prompts/worker.md}
  - {key: main, kind: main, prompt: prompts/main.md}
`

func conformanceRows() []confRow {
	minimumRow := func(name, schemaPath string, minimum int, mutate func(p *Pack), want string) confRow {
		return confRow{name: name, schemaPath: schemaPath, minimum: intPtr(minimum), mutate: mutate, want: want}
	}
	return []confRow{
		// --- identity (Load-level consts/required fields) -------------------
		{
			name:       "apiVersion const",
			schemaPath: "properties/apiVersion/const",
			yamlMutate: func(y string) string {
				return strings.Replace(y, "apiVersion: "+conformanceAPIVersion, "apiVersion: artex-anything.dev/v9", 1)
			},
			want: "apiVersion",
		},
		{
			name:       "name required",
			schemaPath: "required",
			yamlMutate: func(y string) string { return strings.Replace(y, "name: confpack\n", "", 1) },
			want:       "name",
		},
		{
			name:       "version required",
			schemaPath: "required",
			yamlMutate: func(y string) string { return strings.Replace(y, "version: 0.1.0\n", "", 1) },
			want:       "name and version are required",
		},
		{
			name:        "pack name pattern",
			schemaPath:  "properties/name/pattern",
			wantPattern: `^[a-z][a-z0-9]*(-[a-z0-9]+)*$`,
			mutate:      func(p *Pack) { p.Name = "ConfPack" },
			want:        "name: name \"ConfPack\" must match ^[a-z][a-z0-9]*(-[a-z0-9]+)*$",
		},
		{
			name:       "pack name maxLength 64",
			schemaPath: "properties/name/maxLength",
			minimum:    intPtr(64),
			mutate:     func(p *Pack) { p.Name = strings.Repeat("a", 65) },
			want:       "schema maximum is 64",
		},

		// --- domain ----------------------------------------------------------
		{
			name:       "domain.entities required/non-empty",
			schemaPath: "definitions/domain/required",
			mutate:     func(p *Pack) { p.Domain.Entities = nil },
			want:       "domain.entities",
		},
		{
			name:        "entityType name pattern",
			schemaPath:  "definitions/entityType/properties/name/pattern",
			wantPattern: `^[a-z][a-z0-9_]*$`,
			mutate:      func(p *Pack) { p.Domain.Entities[0].Name = "BadThing" },
			want:        "domain.entities[0] (BadThing): name \"BadThing\" must match ^[a-z][a-z0-9_]*$",
		},

		// --- roles -----------------------------------------------------------
		{
			name:       "role kind enum",
			schemaPath: "definitions/role/properties/kind/enum",
			wantEnum:   knownRoleKinds,
			mutate:     func(p *Pack) { p.Roles[0].Kind = "boss" },
			want:       `roles[0].kind: unknown kind "boss" (want planner|worker|main|custom)`,
		},
		minimumRow("role runSeconds minimum 30", "definitions/role/properties/runSeconds/minimum", 30,
			func(p *Pack) { p.Roles[1].RunSeconds = 10 }, "roles[1].runSeconds: 10 below the schema minimum 30"),
		minimumRow("role maxTurns minimum 1", "definitions/role/properties/maxTurns/minimum", 1,
			func(p *Pack) { p.Roles[1].MaxTurns = -3 }, "roles[1].maxTurns: -3 below the schema minimum 1"),

		// --- tools / provers / guard enums ------------------------------------
		{
			name:       "tool kind enum",
			schemaPath: "definitions/tool/properties/kind/enum",
			wantEnum:   knownToolKinds,
			mutate:     func(p *Pack) { p.Tools = append(p.Tools, ToolSpec{Name: "tp", Kind: "teleport"}) },
			want:       `unknown kind "teleport"`,
		},
		{
			name:       "prover kind enum",
			schemaPath: "definitions/prover/properties/kind/enum",
			wantEnum:   knownProverKinds,
			mutate:     func(p *Pack) { p.Provers = append(p.Provers, ProverSpec{Name: "speedy", Kind: "warp"}) },
			want:       `unknown kind "warp"`,
		},
		{
			name:       "guard action enum",
			schemaPath: "definitions/guard/properties/rules/items/properties/action/enum",
			wantEnum:   knownActions,
			mutate: func(p *Pack) {
				p.Guard.Rules = append(p.Guard.Rules, GuardRule{Action: "maybe", Match: GuardRuleMatch{Tool: "Bash"}})
			},
			want: `unknown action "maybe" (want allow|ask|deny)`,
		},

		// --- tuning ------------------------------------------------------------
		minimumRow("tuning debounceMs minimum 100", "definitions/tuning/properties/debounceMs/minimum", 100,
			func(p *Pack) { p.Tuning.DebounceMs = 50 }, "tuning.debounceMs: 50 below the schema minimum 100"),
		minimumRow("tuning heartbeatSeconds minimum 60", "definitions/tuning/properties/heartbeatSeconds/minimum", 60,
			func(p *Pack) { p.Tuning.HeartbeatSeconds = 30 }, "tuning.heartbeatSeconds: 30 below the schema minimum 60"),
		minimumRow("tuning frontierTopN minimum 1", "definitions/tuning/properties/frontierTopN/minimum", 1,
			func(p *Pack) { p.Tuning.FrontierTopN = 0 - 1 }, "tuning.frontierTopN: -1 below the schema minimum 1"),
		minimumRow("tuning workers minimum 1", "definitions/tuning/properties/workers/minimum", 1,
			func(p *Pack) { p.Tuning.Workers = -2 }, "tuning.workers: -2 below the schema minimum 1"),
		minimumRow("tuning coldRounds minimum 1", "definitions/tuning/properties/coldRounds/minimum", 1,
			func(p *Pack) { p.Tuning.ColdRounds = -1 }, "tuning.coldRounds: -1 below the schema minimum 1"),
		minimumRow("tuning coldMinGroup minimum 2", "definitions/tuning/properties/coldMinGroup/minimum", 2,
			func(p *Pack) { p.Tuning.ColdMinGroup = 1 }, "tuning.coldMinGroup: 1 below the schema minimum 2"),
		{
			name:       "tuning plannerWakePolicy enum",
			schemaPath: "definitions/tuning/properties/plannerWakePolicy/enum",
			wantEnum:   knownPlannerWakePolicies,
			mutate:     func(p *Pack) { p.Tuning.PlannerWakePolicy = "eager" },
			want:       `tuning.plannerWakePolicy: unknown policy "eager" (want fixed|adaptive; empty = engine default)`,
		},
		{
			name:       "overviewCaps positive",
			schemaPath: "definitions/tuning/properties/overviewCaps/properties/openIntents",
			mutate: func(p *Pack) {
				p.Tuning.OverviewCaps = OverviewCap{OpenIntents: -1, Facts: -5}
			},
			want: "tuning.overviewCaps.openIntents: -1 must be positive",
		},
		{
			name:       "tuning budgetTokens minimum 0",
			schemaPath: "definitions/tuning/properties/budgetTokens/minimum",
			minimum:    intPtr(0),
			mutate:     func(p *Pack) { p.Tuning.BudgetTokens = -1 },
			want:       "tuning.budgetTokens: -1 must be >= 0 (0 = unlimited)",
		},
		{
			// roles[].model: the schema declares the field (string); the
			// semantic pass rejects a whitespace-only declaration (a silent
			// no-op routing override).
			name:       "role model declared + non-empty",
			schemaPath: "definitions/role/properties/model",
			mutate:     func(p *Pack) { p.Roles[1].Model = "  " },
			want:       `roles[1].model: model must be a non-empty string`,
		},

		// --- enrichment ----------------------------------------------------------
		{
			name:       "enrichJob name required",
			schemaPath: "definitions/enrichJob/required",
			mutate: func(p *Pack) {
				p.Enrichment = append(p.Enrichment, EnrichJob{EntityTypes: []string{"thing"}, Builtin: "b"})
			},
			want: "enrichment[0]: name is required",
		},
		{
			name:       "enrichJob name unique",
			schemaPath: "definitions/enrichJob/properties/name",
			mutate: func(p *Pack) {
				p.Enrichment = append(p.Enrichment,
					EnrichJob{Name: "dup", EntityTypes: []string{"thing"}, Builtin: "b"},
					EnrichJob{Name: "dup", EntityTypes: []string{"thing"}, Builtin: "b"})
			},
			want: "duplicate enrichment job name",
		},
		{
			name:       "enrichJob entityTypes minItems 1",
			schemaPath: "definitions/enrichJob/properties/entityTypes/minItems",
			minimum:    intPtr(1),
			mutate: func(p *Pack) {
				p.Enrichment = append(p.Enrichment, EnrichJob{Name: "j", Builtin: "b"})
			},
			want: "enrichment[0] (j).entityTypes: entityTypes is required and must be non-empty",
		},
		{
			name:       "enrichJob entityTypes declared",
			schemaPath: "definitions/enrichJob/properties/entityTypes",
			mutate: func(p *Pack) {
				p.Enrichment = append(p.Enrichment, EnrichJob{Name: "j", EntityTypes: []string{"ghost"}, Builtin: "b"})
			},
			want: `entityTypes[0]: entity type "ghost" not declared in domain.entities`,
		},
		{
			name:       "enrichJob command XOR builtin — neither",
			schemaPath: "definitions/enrichJob/properties/command",
			mutate: func(p *Pack) {
				p.Enrichment = append(p.Enrichment, EnrichJob{Name: "j", EntityTypes: []string{"thing"}})
			},
			want: "enrichment[0] (j): requires command or builtin (exactly one)",
		},
		{
			name:       "enrichJob command XOR builtin — both",
			schemaPath: "definitions/enrichJob/properties/builtin",
			mutate: func(p *Pack) {
				p.Enrichment = append(p.Enrichment, EnrichJob{
					Name: "j", EntityTypes: []string{"thing"}, Command: []string{"tool"}, Builtin: "b"})
			},
			want: "command and builtin are mutually exclusive",
		},
		minimumRow("enrichJob cooldownSeconds minimum 30", "definitions/enrichJob/properties/cooldownSeconds/minimum", 30,
			func(p *Pack) {
				p.Enrichment = append(p.Enrichment, EnrichJob{Name: "j", EntityTypes: []string{"thing"}, Builtin: "b", CooldownSeconds: 10})
			},
			"enrichment[0] (j).cooldownSeconds: 10 below the schema minimum 30"),
	}
}

// TestSchemaConformance is the constraint inventory: one subtest per schema
// constraint class the Go validator mirrors.
func TestSchemaConformance(t *testing.T) {
	raw, err := os.ReadFile(filepath.FromSlash("../schema/pack.schema.json"))
	if err != nil {
		t.Fatalf("reading schema: %v", err)
	}
	var schema any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("parsing schema: %v", err)
	}
	resolve := func(pointer string) any {
		cur := schema
		for _, seg := range strings.Split(pointer, "/") {
			seg = strings.ReplaceAll(seg, "~1", "/")
			seg = strings.ReplaceAll(seg, "~0", "~")
			m, ok := cur.(map[string]any)
			if !ok {
				return nil
			}
			cur, ok = m[seg]
			if !ok {
				return nil
			}
		}
		return cur
	}

	// Baseline must be valid — otherwise every row "passes" for the wrong
	// reason.
	if err := conformancePack().validateIn(conformanceDir(t)); err != nil {
		t.Fatalf("conformance baseline pack must validate, got:\n%s", err)
	}

	dir := conformanceDir(t)
	for _, row := range conformanceRows() {
		t.Run(row.name, func(t *testing.T) {
			// (a) the schema still declares the constraint, with the value we
			// enforce.
			if row.schemaPath != "" {
				got := resolve(row.schemaPath)
				if got == nil {
					t.Fatalf("schema no longer declares %s — reconcile schema and validate.go", row.schemaPath)
				}
				if row.minimum != nil {
					f, ok := got.(float64)
					if !ok || int(f) != *row.minimum {
						t.Fatalf("schema %s = %v, want minimum %d", row.schemaPath, got, *row.minimum)
					}
				}
				if row.wantEnum != nil {
					items, ok := got.([]any)
					if !ok {
						t.Fatalf("schema %s is not an enum: %v", row.schemaPath, got)
					}
					var enum []string
					for _, it := range items {
						s, _ := it.(string)
						enum = append(enum, s)
					}
					if !reflect.DeepEqual(sortedCopy(enum), sortedCopy(row.wantEnum)) {
						t.Fatalf("schema enum %s = %v, Go enforces %v — reconcile", row.schemaPath, enum, row.wantEnum)
					}
				}
				if row.wantPattern != "" {
					s, ok := got.(string)
					if !ok || s != row.wantPattern {
						t.Fatalf("schema %s = %v, Go enforces pattern %q — reconcile", row.schemaPath, got, row.wantPattern)
					}
					if _, err := regexp.Compile(s); err != nil {
						t.Fatalf("schema %s pattern does not compile in Go: %v", row.schemaPath, err)
					}
				}
			}
			// (b)+(c) the Go validator actually rejects a violating pack.
			if row.yamlMutate != nil {
				d := t.TempDir()
				yamlPath := filepath.Join(d, "pack.yaml")
				if err := os.WriteFile(yamlPath, []byte(row.yamlMutate(conformanceBaselineYAML)), 0o644); err != nil {
					t.Fatal(err)
				}
				if _, err := Load(d); err == nil {
					t.Fatalf("Load accepted a pack violating %q", row.name)
				} else if !strings.Contains(err.Error(), row.want) {
					t.Fatalf("Load error %q does not mention %q", err.Error(), row.want)
				}
				return
			}
			p := conformancePack()
			row.mutate(p)
			err := p.validateIn(dir)
			if err == nil {
				t.Fatalf("Validate accepted a pack violating %q (constraint not enforced)", row.name)
			}
			if !strings.Contains(err.Error(), row.want) {
				t.Fatalf("validator error does not mention %q, got:\n%s", row.want, err.Error())
			}
		})
	}
}

func sortedCopy(s []string) []string {
	out := append([]string(nil), s...)
	for i := range out {
		for j := i + 1; j < len(out); j++ {
			if out[j] < out[i] {
				out[i], out[j] = out[j], out[i]
			}
		}
	}
	return out
}
