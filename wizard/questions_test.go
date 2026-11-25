package wizard

import (
	"strings"
	"testing"
)

// TestQuestionsIDsUniqueAndTyped checks the static invariants the flow
// depends on: unique IDs, known types, choices present where needed, loop
// elements start with a required validated "name" prompt, and defaults have
// the type their question claims.
func TestQuestionsIDsUniqueAndTyped(t *testing.T) {
	seen := make(map[string]int)
	for i, q := range Questions() {
		if q.ID == "" {
			t.Fatalf("question %d has empty ID", i)
		}
		if prev, dup := seen[q.ID]; dup {
			t.Fatalf("question ID %q appears at %d and %d", q.ID, prev, i)
		}
		seen[q.ID] = i

		switch q.Type {
		case TypeString, TypeBool, TypeInt, TypeStringList, TypeChoice,
			TypeMultiChoice, TypeEntityList, TypeFieldList, TypeToolList, TypeVarList:
		default:
			t.Fatalf("question %q has unknown type %q", q.ID, q.Type)
		}

		switch q.Type {
		case TypeChoice, TypeMultiChoice:
			if len(q.Choices) == 0 {
				t.Fatalf("question %q is %s but has no Choices", q.ID, q.Type)
			}
		case TypeEntityList, TypeFieldList, TypeToolList, TypeVarList:
			if len(q.Fields) == 0 {
				t.Fatalf("loop question %q has no Fields", q.ID)
			}
			nameQ, err := fieldByID(q, "name")
			if err != nil {
				t.Fatalf("loop question %q: %v", q.ID, err)
			}
			if !nameQ.Required || nameQ.Validate == nil {
				t.Fatalf("loop question %q: element 'name' must be Required with a Validate func", q.ID)
			}
			if q.Fields[0].ID != "name" {
				t.Fatalf("loop question %q: first element must be 'name' (entry prompt), got %q", q.ID, q.Fields[0].ID)
			}
		}

		if q.Default != nil {
			switch q.Type {
			case TypeString, TypeChoice:
				if _, ok := q.Default.(string); !ok {
					t.Fatalf("question %q (%s): default is %T, want string", q.ID, q.Type, q.Default)
				}
			case TypeBool:
				if _, ok := q.Default.(bool); !ok {
					t.Fatalf("question %q (%s): default is %T, want bool", q.ID, q.Type, q.Default)
				}
			case TypeInt:
				if _, ok := q.Default.(int); !ok {
					t.Fatalf("question %q (%s): default is %T, want int", q.ID, q.Type, q.Default)
				}
			}
		}
	}
}

// TestQuestionsDefaultsAreValidChoices verifies every choice question's
// default is one of its own choices — an out-of-set default would re-ask
// forever for a user who just presses Enter.
func TestQuestionsDefaultsAreValidChoices(t *testing.T) {
	for _, q := range Questions() {
		if q.Type != TypeChoice && q.Type != TypeMultiChoice {
			continue
		}
		if d, ok := q.Default.(string); ok && d != "" && !contains(q.Choices, d) {
			t.Fatalf("question %q: default %q is not in Choices %v", q.ID, d, q.Choices)
		}
		for _, c := range q.Choices {
			if strings.TrimSpace(c) == "" {
				t.Fatalf("question %q has an empty choice", q.ID)
			}
		}
	}
}

// TestQuestionsCanonicalOrder pins the question policy ordering (identity →
// domain model → goal/prover → tools → guard → tuning → variables) that
// Phase 4's onboarding agent reuses.
func TestQuestionsCanonicalOrder(t *testing.T) {
	sections := []struct {
		name string
		ids  []string
	}{
		{"identity", []string{"domain.name", "domain.description", "domain.keywords", "domain.language"}},
		{"domain model", []string{"entities", "finding.extraFields"}},
		{"goal", []string{"goal.proverKind", "goal.command", "goal.passWhen", "goal.format",
			"goal.baseline", "goal.proverName", "goal.autoProve"}},
		{"tools", []string{"tools"}},
		{"guard", []string{"guard.denyPatterns", "guard.askPatterns"}},
		{"tuning", []string{"tuning.workers", "tuning.debounceMs", "tuning.heartbeatSeconds"}},
		{"variables", []string{"variables"}},
	}

	all := Questions()
	pos := make(map[string]int, len(all))
	for i, q := range all {
		pos[q.ID] = i
	}
	prevMax := -1
	for _, sec := range sections {
		min, max := -1, -1
		for _, id := range sec.ids {
			p, ok := pos[id]
			if !ok {
				t.Fatalf("question %q (%s section) missing from Questions()", id, sec.name)
			}
			if min == -1 || p < min {
				min = p
			}
			if p > max {
				max = p
			}
		}
		if min <= prevMax {
			t.Fatalf("section %q overlaps the previous section (first index %d, previous max %d)", sec.name, min, prevMax)
		}
		prevMax = max
	}
}

// TestQuestionsProverFollowUpsGateOnKind checks the conditional wiring: the
// kind-specific follow-ups fire exactly for the kinds that need them.
func TestQuestionsProverFollowUpsGateOnKind(t *testing.T) {
	gates := make(map[string]func(*Answers) bool, 4)
	byID := make(map[string]Question)
	for _, q := range Questions() {
		byID[q.ID] = q
	}
	for _, id := range []string{"goal.command", "goal.passWhen", "goal.format", "goal.baseline"} {
		q, ok := byID[id]
		if !ok {
			t.Fatalf("question %q missing", id)
		}
		if q.When == nil {
			t.Fatalf("question %q must be conditional on the prover kind", id)
		}
		gates[id] = q.When
	}

	cases := []struct {
		kind              string
		command, passWhen bool
		format, baseline  bool
	}{
		{"command", true, true, false, false},
		{"test-parser", true, false, true, true},
		{"judge", false, false, false, false},
		{"manual", false, false, false, false},
	}
	for _, c := range cases {
		a := &Answers{Goal: GoalAnswers{ProverKind: c.kind}}
		if got := gates["goal.command"](a); got != c.command {
			t.Errorf("kind %s: goal.command when = %v, want %v", c.kind, got, c.command)
		}
		if got := gates["goal.passWhen"](a); got != c.passWhen {
			t.Errorf("kind %s: goal.passWhen when = %v, want %v", c.kind, got, c.passWhen)
		}
		if got := gates["goal.format"](a); got != c.format {
			t.Errorf("kind %s: goal.format when = %v, want %v", c.kind, got, c.format)
		}
		if got := gates["goal.baseline"](a); got != c.baseline {
			t.Errorf("kind %s: goal.baseline when = %v, want %v", c.kind, got, c.baseline)
		}
	}
}

// TestDefaultsPlusRequiredAreValid is the load-bearing invariant of the
// question policy: accept every default, type the required free-text
// fields, and the resulting Answers pass ValidateAnswers — which is what
// keeps a generated default pack valid.
func TestDefaultsPlusRequiredAreValid(t *testing.T) {
	required := map[string]any{
		"domain.name":        "demo-pack",
		"domain.description": "A demo domain for the default-acceptance invariant.",
		"goal.command":       []string{"go", "test", "./..."},
	}

	s := &session{a: &Answers{APIVersion: SurveyAPIVersion, Domain: DomainAnswers{Language: "en"}}}
	for _, q := range Questions() {
		if q.When != nil && !q.When(s.a) {
			continue
		}
		v, ok := required[q.ID]
		if !ok {
			v = defaultAnswerValue(t, q)
		}
		if err := s.apply(q, v); err != nil {
			t.Fatalf("applying %q: %v", q.ID, err)
		}
	}

	if problems := ValidateAnswers(s.a); len(problems) > 0 {
		t.Fatalf("defaults-plus-required answers are invalid:\n%s", strings.Join(problems, "\n"))
	}
}

// defaultAnswerValue mirrors what RunInteractive stores when the user
// presses Enter at each question (loop defaults included).
func defaultAnswerValue(t *testing.T, q Question) any {
	t.Helper()
	switch q.Type {
	case TypeString, TypeChoice:
		d, _ := q.Default.(string)
		return d
	case TypeBool:
		d, _ := q.Default.(bool)
		return d
	case TypeInt:
		d, _ := q.Default.(int)
		return d
	case TypeStringList, TypeMultiChoice:
		return []string(nil)
	case TypeEntityList:
		return starterEntities()
	case TypeFieldList:
		return []FieldAnswer(nil)
	case TypeToolList:
		return []ToolAnswers(nil)
	case TypeVarList:
		return []VariableAnswer(nil)
	default:
		t.Fatalf("unhandled question type %q for %q", q.Type, q.ID)
		return nil
	}
}
