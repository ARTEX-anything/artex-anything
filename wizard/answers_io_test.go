package wizard

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// validAnswers is a minimal answers document that passes ValidateAnswers.
func validAnswers() *Answers {
	return &Answers{
		APIVersion: SurveyAPIVersion,
		Domain: DomainAnswers{
			Name:        "demo-pack",
			Description: "A demo domain.",
			Keywords:    []string{"demo"},
			Language:    "en",
		},
		Entities: []EntityAnswers{
			{Name: "repo", DedupKey: []string{"remote_url"}},
			{Name: "file", DedupKey: []string{"repo", "path"}, Parents: []string{"repo"}},
		},
		Goal: GoalAnswers{AutoProve: true, ProverKind: "command", Command: []string{"go", "test"}},
	}
}

func TestValidateAnswersAcceptsValid(t *testing.T) {
	a := validAnswers()
	if problems := ValidateAnswers(a); len(problems) != 0 {
		t.Fatalf("valid answers reported problems:\n%s", strings.Join(problems, "\n"))
	}
	if a.Goal.ProverName != "command" {
		t.Errorf("ProverName = %q, want derived from kind", a.Goal.ProverName)
	}
}

func TestValidateAnswersDerivesDefaults(t *testing.T) {
	a := validAnswers()
	a.Goal.ProverName = ""
	a.Domain.Language = ""
	if problems := ValidateAnswers(a); len(problems) != 0 {
		t.Fatalf("unexpected problems:\n%s", strings.Join(problems, "\n"))
	}
	if a.Goal.ProverName != "command" {
		t.Errorf("ProverName derivation: got %q, want %q", a.Goal.ProverName, "command")
	}
	if a.Domain.Language != "en" {
		t.Errorf("Language derivation: got %q, want en", a.Domain.Language)
	}
}

// TestValidateAnswersRules drives every validation rule with its own
// negative case, asserting the problem is reported in field-path form.
func TestValidateAnswersRules(t *testing.T) {
	cases := []struct {
		name string
		mut  func(a *Answers)
		want []string // substrings expected among the problems
	}{
		{
			name: "name required",
			mut:  func(a *Answers) { a.Domain.Name = "" },
			want: []string{"domain.name", "required"},
		},
		{
			name: "name not kebab",
			mut:  func(a *Answers) { a.Domain.Name = "Bad_Name" },
			want: []string{"domain.name", "kebab-case"},
		},
		{
			name: "description required",
			mut:  func(a *Answers) { a.Domain.Description = "" },
			want: []string{"domain.description", "required"},
		},
		{
			name: "unknown language",
			mut:  func(a *Answers) { a.Domain.Language = "fr" },
			want: []string{"domain.language", `unknown language "fr"`},
		},
		{
			name: "no entities",
			mut:  func(a *Answers) { a.Entities = nil },
			want: []string{"entities", "at least one entity type"},
		},
		{
			name: "dedupKey empty without softIdentity",
			mut:  func(a *Answers) { a.Entities[0].DedupKey = nil },
			want: []string{"entities[0]", "softIdentity"},
		},
		{
			name: "dedupKey field is a path",
			mut:  func(a *Answers) { a.Entities[0].DedupKey = []string{"repo.path"} },
			want: []string{"dedupKey[0]", "simple payload key"},
		},
		{
			name: "parent not declared",
			mut:  func(a *Answers) { a.Entities[0].Parents = []string{"ghost"} },
			want: []string{"entities[0].parents[0]", "ghost"},
		},
		{
			name: "duplicate entity names",
			mut: func(a *Answers) {
				a.Entities = append(a.Entities, a.Entities[0])
			},
			want: []string{"duplicate entity type name"},
		},
		{
			name: "entity name missing",
			mut:  func(a *Answers) { a.Entities[0].Name = "" },
			want: []string{"entities[0].name", "required"},
		},
		{
			name: "extra field bad type",
			mut: func(a *Answers) {
				a.Finding.ExtraFields = []FieldAnswer{{Name: "severity", Type: "int32"}}
			},
			want: []string{"finding.extraFields[0]", `unknown type "int32"`},
		},
		{
			name: "extra field name missing",
			mut: func(a *Answers) {
				a.Finding.ExtraFields = []FieldAnswer{{Type: "string"}}
			},
			want: []string{"finding.extraFields[0].name", "required"},
		},
		{
			name: "unknown prover kind",
			mut:  func(a *Answers) { a.Goal.ProverKind = "vibes" },
			want: []string{"goal.proverKind", `unknown kind "vibes"`},
		},
		{
			name: "command kind without command",
			mut:  func(a *Answers) { a.Goal.Command = nil },
			want: []string{"goal.command", "non-empty command"},
		},
		{
			name: "test-parser without format",
			mut: func(a *Answers) {
				a.Goal.ProverKind = "test-parser"
				a.Goal.Command = []string{"go", "test"}
				a.Goal.Format = ""
			},
			want: []string{"goal.format", "unsupported"},
		},
		{
			name: "test-parser bad format",
			mut: func(a *Answers) {
				a.Goal.ProverKind = "test-parser"
				a.Goal.Format = "tap13"
			},
			want: []string{"goal.format", `unsupported`},
		},
		{
			name: "bad passWhen for command",
			mut:  func(a *Answers) { a.Goal.PassWhen = "exitNonzero" },
			want: []string{"goal.passWhen", "exitNonzero"},
		},
		{
			name: "autoProve without prover kind",
			mut: func(a *Answers) {
				a.Goal.AutoProve = true
				a.Goal.ProverKind = ""
			},
			want: []string{"goal.proverKind", "autoProve"},
		},
		{
			name: "tool name not an identifier",
			mut: func(a *Answers) {
				a.Tools = []ToolAnswers{{Name: "run tests!", Command: []string{"go"}, Roles: []string{"worker"}}}
			},
			want: []string{"tools[0].name", "identifier"},
		},
		{
			name: "tool name duplicated",
			mut: func(a *Answers) {
				a.Tools = []ToolAnswers{
					{Name: "run_tests", Command: []string{"go"}, Roles: []string{"worker"}},
					{Name: "run_tests", Command: []string{"go"}, Roles: []string{"worker"}},
				}
			},
			want: []string{"duplicate tool name"},
		},
		{
			name: "tool without command",
			mut: func(a *Answers) {
				a.Tools = []ToolAnswers{{Name: "run_tests", Roles: []string{"worker"}}}
			},
			want: []string{"tools[0]", "non-empty command"},
		},
		{
			name: "tool without roles",
			mut: func(a *Answers) {
				a.Tools = []ToolAnswers{{Name: "run_tests", Command: []string{"go"}}}
			},
			want: []string{"tools[0].roles", "at least one"},
		},
		{
			name: "tool role outside the reserved keys",
			mut: func(a *Answers) {
				a.Tools = []ToolAnswers{{Name: "run_tests", Command: []string{"go"}, Roles: []string{"intern"}}}
			},
			want: []string{"tools[0].roles[0]", `unknown role "intern"`},
		},
		{
			name: "tool bad outputFormat",
			mut: func(a *Answers) {
				a.Tools = []ToolAnswers{{Name: "run_tests", Command: []string{"go"}, Roles: []string{"worker"}, OutputFormat: "csv"}}
			},
			want: []string{"tools[0].outputFormat", `unknown format "csv"`},
		},
		{
			name: "tool negative timeout",
			mut: func(a *Answers) {
				a.Tools = []ToolAnswers{{Name: "run_tests", Command: []string{"go"}, Roles: []string{"worker"}, TimeoutSec: -5}}
			},
			want: []string{"tools[0].timeoutSec", "non-negative"},
		},
		{
			name: "deny pattern does not compile",
			mut:  func(a *Answers) { a.Guard.DenyPatterns = []string{"rm -rf ("} },
			want: []string{"guard.denyPatterns[0]", "regular expression"},
		},
		{
			name: "ask pattern does not compile",
			mut:  func(a *Answers) { a.Guard.AskPatterns = []string{"[git"} },
			want: []string{"guard.askPatterns[0]", "regular expression"},
		},
		{
			name: "negative tuning",
			mut:  func(a *Answers) { a.Tuning.Workers = -1 },
			want: []string{"tuning", "non-negative"},
		},
		{
			name: "variable not SCREAMING_CASE",
			mut: func(a *Answers) {
				a.Variables = []VariableAnswer{{Name: "github_token", Secret: true}}
			},
			want: []string{"variables[0].name", "SCREAMING_CASE"},
		},
		{
			name: "variable duplicated",
			mut: func(a *Answers) {
				a.Variables = []VariableAnswer{{Name: "A_TOKEN", Secret: true}, {Name: "A_TOKEN", Secret: true}}
			},
			want: []string{"duplicate variable name"},
		},
		{
			name: "variable can never resolve",
			mut: func(a *Answers) {
				a.Variables = []VariableAnswer{{Name: "NICE_TO_HAVE"}}
			},
			want: []string{"variables[0]", "never resolve"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := validAnswers()
			tc.mut(a)
			problems := ValidateAnswers(a)
			if len(problems) == 0 {
				t.Fatalf("expected problems, got none")
			}
			for _, want := range tc.want {
				found := false
				for _, p := range problems {
					if strings.Contains(p, want) {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("problems do not mention %q; got:\n%s", want, strings.Join(problems, "\n"))
				}
				if !strings.Contains(strings.Join(problems, "\n"), "answers: ") {
					t.Errorf("problems are not in field-path form:\n%s", strings.Join(problems, "\n"))
				}
			}
		})
	}
}

// TestValidateAnswersReturnsAllProblems pins the contract that ALL problems
// are returned, never just the first.
func TestValidateAnswersReturnsAllProblems(t *testing.T) {
	a := validAnswers()
	a.Domain.Name = "Bad_Name"
	a.Entities = nil
	a.Goal.ProverKind = "vibes"
	a.Guard.DenyPatterns = []string{"("}

	problems := ValidateAnswers(a)
	if len(problems) < 4 {
		t.Fatalf("expected at least 4 problems, got %d:\n%s", len(problems), strings.Join(problems, "\n"))
	}
	for _, want := range []string{"domain.name", "entities", "goal.proverKind", "guard.denyPatterns[0]"} {
		found := false
		for _, p := range problems {
			if strings.Contains(p, want) {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("problems missing %q:\n%s", want, strings.Join(problems, "\n"))
		}
	}
}

func TestSaveLoadAnswersRoundtrip(t *testing.T) {
	a := validAnswers()
	a.Goal.ProverName = "" // derived on load, so roundtrip must still match
	a.Tools = []ToolAnswers{{
		Name:         "run_tests",
		Description:  "Run the test suite",
		Command:      []string{"go", "test", "-json", "./..."},
		Roles:        []string{"worker", "planner"},
		OutputFormat: "go-test-json",
		TimeoutSec:   600,
	}}
	a.Guard = GuardAnswers{DenyPatterns: []string{`rm\s+-rf\s+/`}, AskPatterns: []string{"git push"}}
	a.Tuning = TuningAnswers{Workers: 2, DebounceMs: 500, HeartbeatSeconds: 300}
	a.Variables = []VariableAnswer{{Name: "GITHUB_TOKEN", Description: "ci", Secret: true, Required: true}}

	path := filepath.Join(t.TempDir(), "answers.yaml")
	if err := SaveAnswers(a, path); err != nil {
		t.Fatalf("SaveAnswers: %v", err)
	}

	loaded, err := LoadAnswers(path)
	if err != nil {
		t.Fatalf("LoadAnswers: %v", err)
	}
	want := a
	want.Goal.ProverName = "command" // ValidateAnswers derivation on load
	if !reflect.DeepEqual(loaded, want) {
		t.Fatalf("roundtrip mismatch:\nloaded: %+v\nwant:   %+v", loaded, want)
	}
}

func TestSaveAnswersStampsAPIVersion(t *testing.T) {
	a := validAnswers()
	a.APIVersion = ""
	path := filepath.Join(t.TempDir(), "answers.yaml")
	if err := SaveAnswers(a, path); err != nil {
		t.Fatalf("SaveAnswers: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading saved file: %v", err)
	}
	var got struct {
		APIVersion string `yaml:"apiVersion"`
	}
	if err := yaml.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if got.APIVersion != SurveyAPIVersion {
		t.Errorf("apiVersion = %q, want %q stamped", got.APIVersion, SurveyAPIVersion)
	}
}

func TestLoadAnswersRejectsForeignAPIVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "answers.yaml")
	raw := "apiVersion: artex-anything.dev/survey/v1alpha0\ndomain:\n  name: demo-pack\n"
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatalf("writing fixture: %v", err)
	}
	_, err := LoadAnswers(path)
	if err == nil || !strings.Contains(err.Error(), "apiVersion") {
		t.Fatalf("err = %v, want an apiVersion mismatch error", err)
	}
}

func TestLoadAnswersRejectsInvalidAnswers(t *testing.T) {
	path := filepath.Join(t.TempDir(), "answers.yaml")
	raw := "apiVersion: " + SurveyAPIVersion + "\ndomain:\n  name: demo-pack\n  description: x\n"
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatalf("writing fixture: %v", err)
	}
	_, err := LoadAnswers(path)
	if err == nil || !strings.Contains(err.Error(), "entities") {
		t.Fatalf("err = %v, want a validation error mentioning entities", err)
	}
}

func TestLoadAnswersMissingFile(t *testing.T) {
	_, err := LoadAnswers(filepath.Join(t.TempDir(), "nope.yaml"))
	if err == nil || !errors.Is(err, os.ErrNotExist) && !strings.Contains(err.Error(), "no such file") {
		t.Fatalf("err = %v, want a not-exist error", err)
	}
}
