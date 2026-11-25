package wizard

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// ErrAborted is returned by RunInteractive when the user declines to
// generate a pack at the final confirmation prompt.
var ErrAborted = errors.New("wizard: aborted before generating a pack")

// SaveAnswers serializes the answers (stamping SurveyAPIVersion when the
// caller left it empty) to path as YAML.
func SaveAnswers(a *Answers, path string) error {
	if a.APIVersion == "" {
		a.APIVersion = SurveyAPIVersion
	}
	raw, err := yaml.Marshal(a)
	if err != nil {
		return fmt.Errorf("wizard: serializing answers: %w", err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return fmt.Errorf("wizard: writing answers to %s: %w", path, err)
	}
	return nil
}

// LoadAnswers reads an answers file, checks its survey apiVersion, applies
// defaults (proverName derivation, language), and validates it. A file from
// a different survey format version is rejected, not silently converted.
func LoadAnswers(path string) (*Answers, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading answers: %w", err)
	}
	var a Answers
	if err := yaml.Unmarshal(raw, &a); err != nil {
		return nil, fmt.Errorf("parsing answers from %s: %w", path, err)
	}
	if a.APIVersion != SurveyAPIVersion {
		return nil, fmt.Errorf("answers apiVersion %q not supported (want %q)", a.APIVersion, SurveyAPIVersion)
	}
	if problems := ValidateAnswers(&a); len(problems) > 0 {
		return nil, fmt.Errorf("answers in %s are invalid:\n%s", path, strings.Join(problems, "\n"))
	}
	return &a, nil
}

// ValidateAnswers runs the semantic pre-checks that mirror pack-level
// validity, BEFORE generation is attempted. It returns ALL problems, in
// field-path form ("answers: entities[0].dedupKey: ..."); an empty slice
// means the answers are fit to generate from.
//
// It also applies the wizard's derivations in place (documented invariants,
// not hidden edits): ProverName defaults to the prover kind and Language
// defaults to "en". This keeps hand-edited answer files equivalent to
// wizard-collected ones.
func ValidateAnswers(a *Answers) []string {
	var problems []string
	add := func(field, format string, args ...any) {
		problems = append(problems, fmt.Sprintf("answers: %s: %s", field, fmt.Sprintf(format, args...)))
	}

	// --- derivations (wizard defaulting, mirrored by the interactive flow) ---
	if a.Goal.ProverKind != "" && a.Goal.ProverName == "" {
		a.Goal.ProverName = a.Goal.ProverKind
	}
	if a.Domain.Language == "" {
		a.Domain.Language = "en"
	}

	// --- identity ----------------------------------------------------------
	if a.Domain.Name == "" {
		add("domain.name", "is required")
	} else if err := ValidateKebabName(a.Domain.Name); err != nil {
		add("domain.name", "%v", err)
	}
	if strings.TrimSpace(a.Domain.Description) == "" {
		add("domain.description", "is required (1-3 sentences)")
	}
	if a.Domain.Language != "en" && a.Domain.Language != "zh" {
		add("domain.language", "unknown language %q (want en|zh)", a.Domain.Language)
	}

	// --- domain model ------------------------------------------------------
	if len(a.Entities) == 0 {
		add("entities", "at least one entity type is required")
	}
	declared := make(map[string]bool, len(a.Entities))
	seenEntity := make(map[string]bool, len(a.Entities))
	for i, e := range a.Entities {
		field := fmt.Sprintf("entities[%d] (%s)", i, e.Name)
		if e.Name == "" {
			add(fmt.Sprintf("entities[%d].name", i), "is required")
		} else if seenEntity[e.Name] {
			add(field, "duplicate entity type name")
		}
		seenEntity[e.Name] = true
		declared[e.Name] = true

		if !e.SoftIdentity && len(e.DedupKey) == 0 {
			add(field, "dedupKey is required and must be non-empty unless softIdentity: true")
		}
		for j, f := range e.DedupKey {
			if !simpleFieldRe.MatchString(f) {
				add(fmt.Sprintf("%s.dedupKey[%d]", field, j),
					"field %q must be a simple payload key, not a path", f)
			}
		}
		// parents are checked in a second pass below, so a child may be
		// declared before its parent.
	}
	for i, e := range a.Entities {
		for j, parent := range e.Parents {
			if !declared[parent] {
				add(fmt.Sprintf("entities[%d].parents[%d]", i, j),
					"parent entity type %q not declared in entities", parent)
			}
		}
	}

	for i, f := range a.Finding.ExtraFields {
		field := fmt.Sprintf("finding.extraFields[%d] (%s)", i, f.Name)
		if f.Name == "" {
			add(fmt.Sprintf("finding.extraFields[%d].name", i), "is required")
		}
		if !contains(findingFieldTypes, f.Type) {
			add(fmt.Sprintf("%s.type", field), "unknown type %q (want %s)", f.Type, strings.Join(findingFieldTypes, "|"))
		}
	}

	// --- goal / prover -------------------------------------------------------
	if !contains(proverKinds, a.Goal.ProverKind) {
		add("goal.proverKind", "unknown kind %q (want %s)", a.Goal.ProverKind, strings.Join(proverKinds, "|"))
	}
	switch a.Goal.ProverKind {
	case "command", "test-parser":
		if len(a.Goal.Command) == 0 {
			add("goal.command", "kind %s requires a non-empty command", a.Goal.ProverKind)
		}
	}
	if a.Goal.ProverKind == "command" && a.Goal.PassWhen != "" && a.Goal.PassWhen != "exitZero" {
		add("goal.passWhen", "%q unsupported for kind command (only \"exitZero\")", a.Goal.PassWhen)
	}
	if a.Goal.ProverKind == "test-parser" && !contains(proverFormats, a.Goal.Format) {
		add("goal.format", "format %q unsupported (want %s)", a.Goal.Format, strings.Join(proverFormats, "|"))
	}
	if a.Goal.AutoProve && a.Goal.ProverKind == "" {
		add("goal.proverKind", "autoProve: true requires a prover kind")
	}

	// --- tools ---------------------------------------------------------------
	seenTool := make(map[string]bool, len(a.Tools))
	for i, t := range a.Tools {
		if t.Name == "" {
			add(fmt.Sprintf("tools[%d].name", i), "is required")
		} else if seenTool[t.Name] {
			add(fmt.Sprintf("tools[%d].name", i), "duplicate tool name %q (tool names must be unique)", t.Name)
		} else if err := ValidateIdentifier(t.Name); err != nil {
			add(fmt.Sprintf("tools[%d].name", i), "%v", err)
		}
		seenTool[t.Name] = true

		if len(t.Command) == 0 {
			add(fmt.Sprintf("tools[%d].command", i), "requires a non-empty command")
		}
		if len(t.Roles) == 0 {
			add(fmt.Sprintf("tools[%d].roles", i), "must name at least one of %s", strings.Join(roleKeys, "|"))
		}
		for j, r := range t.Roles {
			if !contains(roleKeys, r) {
				add(fmt.Sprintf("tools[%d].roles[%d]", i, j), "unknown role %q (want %s)", r, strings.Join(roleKeys, "|"))
			}
		}
		if t.OutputFormat != "" && !contains(toolOutputFormats, t.OutputFormat) {
			add(fmt.Sprintf("tools[%d].outputFormat", i), "unknown format %q (want %s)", t.OutputFormat, strings.Join(toolOutputFormats, "|"))
		}
		if t.TimeoutSec < 0 {
			add(fmt.Sprintf("tools[%d].timeoutSec", i), "must be non-negative (got %d)", t.TimeoutSec)
		}
	}

	// --- guard ---------------------------------------------------------------
	for i, p := range a.Guard.DenyPatterns {
		if err := compilePattern(p); err != nil {
			add(fmt.Sprintf("guard.denyPatterns[%d]", i), "%v", err)
		}
	}
	for i, p := range a.Guard.AskPatterns {
		if err := compilePattern(p); err != nil {
			add(fmt.Sprintf("guard.askPatterns[%d]", i), "%v", err)
		}
	}

	// --- tuning --------------------------------------------------------------
	// 0 = engine default (schema minimums apply only to explicitly set values;
	// mirror pack.schema.json: debounceMs 100, heartbeatSeconds 60, workers 1).
	if a.Tuning.Workers < 0 || a.Tuning.DebounceMs < 0 || a.Tuning.HeartbeatSeconds < 0 {
		add("tuning", "workers/debounceMs/heartbeatSeconds must be non-negative")
	}
	if a.Tuning.Workers != 0 && a.Tuning.Workers < 1 {
		add("tuning.workers", "must be >= 1 when set (0 = engine default)")
	}
	if a.Tuning.DebounceMs != 0 && a.Tuning.DebounceMs < 100 {
		add("tuning.debounceMs", "must be >= 100 when set (0 = engine default)")
	}
	if a.Tuning.HeartbeatSeconds != 0 && a.Tuning.HeartbeatSeconds < 60 {
		add("tuning.heartbeatSeconds", "must be >= 60 when set (0 = engine default)")
	}

	// --- variables -----------------------------------------------------------
	seenVar := make(map[string]bool, len(a.Variables))
	for i, v := range a.Variables {
		field := fmt.Sprintf("variables[%d] (%s)", i, v.Name)
		if v.Name == "" {
			add(fmt.Sprintf("variables[%d].name", i), "is required")
		} else if seenVar[v.Name] {
			add(field, "duplicate variable name")
		} else if err := ValidateScreamingCase(v.Name); err != nil {
			add(fmt.Sprintf("variables[%d].name", i), "%v", err)
		}
		seenVar[v.Name] = true
		// Mirrors the pack validator: a variable that is neither secret,
		// nor required, nor defaulted can never resolve at runtime. The
		// answers schema carries no default, so non-secret+optional is
		// already dead weight here.
		if !v.Secret && !v.Required {
			add(field, "variable has neither secret nor required — it can never resolve")
		}
	}

	return problems
}

// compilePattern validates one guard pattern up front, so a typo surfaces
// at wizard time instead of as a mid-session guard panic later.
func compilePattern(p string) error {
	if strings.TrimSpace(p) == "" {
		return fmt.Errorf("pattern is empty")
	}
	if _, err := regexp.Compile(p); err != nil {
		return fmt.Errorf("does not compile as a regular expression: %v", err)
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
