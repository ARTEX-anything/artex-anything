// Package wizard implements the Phase-3 static setup wizard: a
// questionnaire (interactive or answers-file driven) that generates a
// draft domain pack directory, validated by pack.ValidatePack before the
// human reviews it.
//
// ARCHITECTURE NOTE: the Answers type below is deliberately the *same
// schema* Phase 4's agentic onboarding will target. Phase 3 proves the
// question policy with deterministic templating; Phase 4 replaces
// "user fills answers" with "agent interviews user into answers" and adds
// the prover smoke-test gate. Keep Answers stable and serializable.
//
// CONTRACT (frozen Phase 3): the types in this file. Implementations live in
// sibling files owned per-builder:
//
//	questions.go / interactive.go / answers_io.go  — question flow + IO
//	generate.go + templates/ (go:embed)            — pack generation
package wizard

// SurveyAPIVersion identifies the answers-file format (independent of the
// pack apiVersion: surveys evolve separately from packs).
const SurveyAPIVersion = "artex-anything.dev/survey/v1alpha1"

// Answers is the complete questionnaire result — the declarative input to
// pack generation. YAML-serializable so a wizard session can be saved,
// reviewed as a diff, edited by hand, and replayed non-interactively.
type Answers struct {
	APIVersion string           `yaml:"apiVersion" json:"apiVersion"`
	Domain     DomainAnswers    `yaml:"domain" json:"domain"`
	Entities   []EntityAnswers  `yaml:"entities" json:"entities"`
	Finding    FindingAnswers   `yaml:"finding" json:"finding"`
	Goal       GoalAnswers      `yaml:"goal" json:"goal"`
	Tools      []ToolAnswers    `yaml:"tools,omitempty" json:"tools,omitempty"`
	Guard      GuardAnswers     `yaml:"guard,omitempty" json:"guard,omitempty"`
	Tuning     TuningAnswers    `yaml:"tuning,omitempty" json:"tuning,omitempty"`
	Variables  []VariableAnswer `yaml:"variables,omitempty" json:"variables,omitempty"`
}

// DomainAnswers names and frames the domain. Language controls the
// generated prompt doctrine language ("en" or "zh"); doctrine content is
// generated from the role templates, not free-form user text (Phase 3 is
// deterministic — Phase 4 may relax this).
type DomainAnswers struct {
	Name        string   `yaml:"name" json:"name"`               // kebab-case pack name
	Description string   `yaml:"description" json:"description"` // 1-3 sentences: what autonomous work looks like here
	Keywords    []string `yaml:"keywords,omitempty" json:"keywords,omitempty"`
	Language    string   `yaml:"language,omitempty" json:"language,omitempty"` // "en" (default) | "zh"
}

// EntityAnswers declares one ground-truth entity type (pack domain.entities).
type EntityAnswers struct {
	Name         string   `yaml:"name" json:"name"` // lowercase identifier
	Label        string   `yaml:"label,omitempty" json:"label,omitempty"`
	Description  string   `yaml:"description,omitempty" json:"description,omitempty"`
	DedupKey     []string `yaml:"dedupKey" json:"dedupKey"`         // payload field paths; empty ⇒ SoftIdentity must be true
	SoftIdentity bool     `yaml:"softIdentity" json:"softIdentity"` // advisory dedup
	Parents      []string `yaml:"parents,omitempty" json:"parents,omitempty"`
}

// FindingAnswers declares the finding node payload (title is always
// present; the wizard adds domain fields).
type FindingAnswers struct {
	ExtraFields []FieldAnswer `yaml:"extraFields,omitempty" json:"extraFields,omitempty"`
}

// FieldAnswer is one payload field (used for finding extras and goal fields).
type FieldAnswer struct {
	Name        string `yaml:"name" json:"name"`
	Type        string `yaml:"type" json:"type"` // string | number | boolean
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// GoalAnswers declares the goal template + default prover.
// ProverKind ∈ command | test-parser | judge | manual.
// For command: Command + PassWhen ("exitZero"). For test-parser: Command +
// Format ("go-test-json" | "junit"). For judge: Rubric is generated from
// a stub the user edits. Manual needs nothing.
type GoalAnswers struct {
	AutoProve  bool     `yaml:"autoProve" json:"autoProve"` // engine verifies on evidence link
	ProverKind string   `yaml:"proverKind" json:"proverKind"`
	ProverName string   `yaml:"proverName,omitempty" json:"proverName,omitempty"` // default = kind name
	Command    []string `yaml:"command,omitempty" json:"command,omitempty"`
	Format     string   `yaml:"format,omitempty" json:"format,omitempty"`
	PassWhen   string   `yaml:"passWhen,omitempty" json:"passWhen,omitempty"` // exitZero (default)
	Baseline   bool     `yaml:"baseline,omitempty" json:"baseline,omitempty"` // test-parser: diff vs baseline run
}

// ToolAnswers declares one pack CLI tool exposed to agent roles.
type ToolAnswers struct {
	Name         string   `yaml:"name" json:"name"` // identifier exposed as tool name
	Description  string   `yaml:"description,omitempty" json:"description,omitempty"`
	Command      []string `yaml:"command" json:"command"`
	Roles        []string `yaml:"roles" json:"roles"`                                   // subset of planner|worker|main
	OutputFormat string   `yaml:"outputFormat,omitempty" json:"outputFormat,omitempty"` // text|go-test-json|junit|json
	TimeoutSec   int      `yaml:"timeoutSec,omitempty" json:"timeoutSec,omitempty"`
}

// GuardAnswers seeds deny/ask rules over Bash input (regex or substring).
type GuardAnswers struct {
	DenyPatterns []string `yaml:"denyPatterns,omitempty" json:"denyPatterns,omitempty"`
	AskPatterns  []string `yaml:"askPatterns,omitempty" json:"askPatterns,omitempty"`
}

// TuningAnswers overrides engine defaults; zero values keep defaults.
type TuningAnswers struct {
	Workers          int `yaml:"workers,omitempty" json:"workers,omitempty"`
	DebounceMs       int `yaml:"debounceMs,omitempty" json:"debounceMs,omitempty"`
	HeartbeatSeconds int `yaml:"heartbeatSeconds,omitempty" json:"heartbeatSeconds,omitempty"`
}

// VariableAnswer declares a pack configuration variable (pack variables[]).
type VariableAnswer struct {
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Secret      bool   `yaml:"secret,omitempty" json:"secret,omitempty"`
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
}
