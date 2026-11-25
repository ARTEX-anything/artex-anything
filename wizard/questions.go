package wizard

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Question types. The scalar/list types map to one prompt each; the
// *List struct types are "add an item" loops conducted through the
// Question's Fields (element-level prompts).
const (
	TypeString      = "string"
	TypeBool        = "bool"
	TypeInt         = "int"
	TypeStringList  = "stringList"  // comma-separated free-form list
	TypeChoice      = "choice"      // exactly one of Choices
	TypeMultiChoice = "multiChoice" // comma-separated subset of Choices
	TypeEntityList  = "entityList"  // []EntityAnswers
	TypeFieldList   = "fieldList"   // []FieldAnswer
	TypeToolList    = "toolList"    // []ToolAnswers
	TypeVarList     = "varList"     // []VariableAnswer
)

// Question is one step of the wizard flow. ID is the Answers YAML path it
// fills (e.g. "domain.name"); loop types fill their whole collection from
// the ID (e.g. "entities") using Fields for the per-item prompts.
type Question struct {
	ID       string
	Prompt   string
	Help     string
	Type     string
	Choices  []string
	Default  any // applied when the user answers with an empty line
	Required bool
	// Validate, when set, receives the typed string (a single list element
	// for list types) and returns why it is unacceptable.
	Validate func(string) error
	// When, when set, gates the question on the answers collected so far
	// (kind-specific prover follow-ups). Evaluated once, in flow order.
	When func(*Answers) bool
	// Fields holds the element-level questions for the *List loop types.
	Fields []Question
}

// Shared name grammars. These are the single source of truth for name
// validity: the interactive prompts validate with them and ValidateAnswers
// re-checks them, so hand-edited answer files get the same rules.
var (
	kebabNameRe     = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	identifierRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	entityNameRe    = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	simpleFieldRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	screamingCaseRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
)

// ValidateKebabName enforces the pack-name grammar (pack.yaml name field).
func ValidateKebabName(s string) error {
	if !kebabNameRe.MatchString(s) {
		return fmt.Errorf("want kebab-case: lowercase letters/digits/dashes, starting with a letter (got %q)", s)
	}
	return nil
}

// ValidateIdentifier enforces the tool/field identifier grammar (same
// grammar the pack validator applies to dedupKey field paths).
func ValidateIdentifier(s string) error {
	if !identifierRe.MatchString(s) {
		return fmt.Errorf("want an identifier: letters/digits/underscores, starting with a letter or underscore (got %q)", s)
	}
	return nil
}

// ValidateEntityName enforces the entity-type-name grammar (lowercase, so
// entity names read as graph vocabulary).
func ValidateEntityName(s string) error {
	if !entityNameRe.MatchString(s) {
		return fmt.Errorf("want a lowercase identifier: letters/digits/underscores, starting with a letter (got %q)", s)
	}
	return nil
}

// ValidateScreamingCase enforces the variable-name grammar (env-var style).
func ValidateScreamingCase(s string) error {
	if !screamingCaseRe.MatchString(s) {
		return fmt.Errorf("want SCREAMING_CASE: uppercase letters/digits/underscores, starting with a letter (got %q)", s)
	}
	return nil
}

// proverKinds are the goal-prover kinds the wizard can generate.
var proverKinds = []string{"command", "test-parser", "judge", "manual"}

var roleKeys = []string{"planner", "worker", "main"}

var findingFieldTypes = []string{"string", "number", "boolean"}

var toolOutputFormats = []string{"text", "go-test-json", "junit", "json"}

var proverFormats = []string{"go-test-json", "junit"}

// starterEntities is the accepted-blindly default for the entity loop: a
// generic entity with a real dedup key, so a pack generated from pure
// defaults still passes ValidatePack. Users rename/extend it in review.
func starterEntities() []EntityAnswers {
	return []EntityAnswers{{
		Name:     "item",
		Label:    "Item",
		DedupKey: []string{"name"},
		Description: "Starter entity type accepted by the wizard default. " +
			"Rename it and give it the real identity fields of your domain before use.",
	}}
}

// Questions returns the full declarative question flow, in the canonical
// order: identity -> domain model -> goal/prover -> tools -> guard ->
// tuning -> variables. This ordering is the question policy Phase 4's
// onboarding agent reuses — do not reorder casually.
//
// Invariant maintained here: accepting every default (and typing the
// required free-text fields) yields Answers that pass ValidateAnswers and
// a generated pack that passes pack.ValidatePack.
func Questions() []Question {
	return []Question{
		// --- identity ----------------------------------------------------
		{
			ID:       "domain.name",
			Prompt:   "Pack name",
			Help:     "kebab-case, e.g. software-dev or api-pentest. Becomes the pack identity and default directory name.",
			Type:     TypeString,
			Required: true,
			Validate: ValidateKebabName,
		},
		{
			ID:       "domain.description",
			Prompt:   "Description",
			Help:     "1-3 sentences: what does autonomous work look like in this domain? Opens the generated planner doctrine.",
			Type:     TypeString,
			Required: true,
		},
		{
			ID:     "domain.keywords",
			Prompt: "Keywords",
			Help:   "Comma-separated tags for pack discovery, e.g. coding, refactoring.",
			Type:   TypeStringList,
		},
		{
			ID:      "domain.language",
			Prompt:  "Doctrine language",
			Help:    "en (English, default) or zh (Chinese). Generated role prompts and doctrine are written in this language.",
			Type:    TypeChoice,
			Choices: []string{"en", "zh"},
			Default: "en",
		},

		// --- domain model --------------------------------------------------
		{
			ID:      "entities",
			Prompt:  "Entity types — the ground-truth objects of this domain (at least one required)",
			Help:    "Each entity type gets a unique index over its dedupKey payload fields. Press Enter on the first name to accept the starter entity; press Enter again to finish.",
			Type:    TypeEntityList,
			Default: starterEntities(),
			Fields: []Question{
				{
					ID:       "name",
					Prompt:   "Entity type name",
					Help:     "lowercase identifier, e.g. file, symbol, host. Press Enter to finish the list.",
					Type:     TypeString,
					Required: true,
					Validate: ValidateEntityName,
				},
				{
					ID:      "label",
					Prompt:  "  Label (human name, e.g. \"Source file\")",
					Type:    TypeString,
					Default: "",
				},
				{
					ID:      "description",
					Prompt:  "  Description (one line: what is one instance of this?)",
					Type:    TypeString,
					Default: "",
				},
				{
					ID:       "dedupKey",
					Prompt:   "  Dedup key fields",
					Help:     "Comma-separated payload field names whose tuple uniquely identifies one entity, e.g. repo, path. Leave empty ONLY for soft-identity types.",
					Type:     TypeStringList,
					Validate: ValidateIdentifier,
				},
				{
					ID:      "softIdentity",
					Prompt:  "  Soft identity (advisory dedup, no unique index)?",
					Help:    "Answer yes for types whose instances lack hard keys (defect instances, audience segments).",
					Type:    TypeBool,
					Default: false,
				},
				{
					ID:      "parents",
					Prompt:  "  Parent entity types",
					Help:    "Comma-separated names of entity types an instance of this can belong to. Must already be declared.",
					Type:    TypeStringList,
					Default: nil,
				},
			},
		},
		{
			ID:     "finding.extraFields",
			Prompt: "Finding payload fields — structured extras beyond the title (press Enter to skip)",
			Help:   "Findings always carry a title. Add fields your domain reports, e.g. severity, artifact.",
			Type:   TypeFieldList,
			Fields: fieldElementQuestions(),
		},

		// --- goal / prover ---------------------------------------------------
		{
			ID:      "goal.proverKind",
			Prompt:  "Goal prover kind — how is a goal objectively proven met?",
			Help:    "command: a command exits 0 on success. test-parser: parse structured test output. judge: an LLM grades against a rubric (stub generated for you to edit). manual: a human approves.",
			Type:    TypeChoice,
			Choices: proverKinds,
			Default: "command",
		},
		{
			ID:       "goal.command",
			Prompt:   "Prover command",
			Help:     "Comma-separated argv run from the pack root, e.g. go, test, -json, ./... . MUST exit nonzero on failure and zero on success.",
			Type:     TypeStringList,
			Required: true,
			When:     func(a *Answers) bool { return a.Goal.ProverKind == "command" || a.Goal.ProverKind == "test-parser" },
		},
		{
			ID:      "goal.passWhen",
			Prompt:  "Pass condition",
			Type:    TypeChoice,
			Choices: []string{"exitZero"},
			Default: "exitZero",
			When:    func(a *Answers) bool { return a.Goal.ProverKind == "command" },
		},
		{
			ID:      "goal.format",
			Prompt:  "Test output format",
			Help:    "go-test-json: `go test -json`. junit: JUnit XML from your test runner.",
			Type:    TypeChoice,
			Choices: proverFormats,
			Default: "go-test-json",
			When:    func(a *Answers) bool { return a.Goal.ProverKind == "test-parser" },
		},
		{
			ID:      "goal.baseline",
			Prompt:  "Diff against a baseline run (fail-to-pass / pass-to-pass)?",
			Help:    "Yes enables SWE-bench-style verdicts: tests that failed before and pass after.",
			Type:    TypeBool,
			Default: false,
			When:    func(a *Answers) bool { return a.Goal.ProverKind == "test-parser" },
		},
		{
			ID:      "goal.proverName",
			Prompt:  "Prover name",
			Help:    "Leave empty to derive it from the kind (command -> command, test-parser -> test-parser, ...).",
			Type:    TypeString,
			Default: "",
		},
		{
			ID:      "goal.autoProve",
			Prompt:  "Auto-prove (engine verifies the goal as soon as evidence is linked)?",
			Help:    "Yes (default) makes termination evidence-based; no reproduces LLM-asserted completion.",
			Type:    TypeBool,
			Default: true,
		},

		// --- tools -------------------------------------------------------------
		{
			ID:     "tools",
			Prompt: "Pack tools — CLI commands agents may call (press Enter to skip)",
			Help:   "Each tool is wrapped as a CLI tool exposed to the chosen roles. Only declare commands that are safe to run autonomously.",
			Type:   TypeToolList,
			Fields: []Question{
				{
					ID:       "name",
					Prompt:   "Tool name",
					Help:     "Identifier agents call it by, e.g. run_tests. Press Enter to finish the list.",
					Type:     TypeString,
					Required: true,
					Validate: ValidateIdentifier,
				},
				{
					ID:      "description",
					Prompt:  "  Description (when should an agent reach for this tool?)",
					Type:    TypeString,
					Default: "",
				},
				{
					ID:       "command",
					Prompt:   "  Command",
					Help:     "Comma-separated argv, e.g. go, test, -json, ./...",
					Type:     TypeStringList,
					Required: true,
				},
				{
					ID:       "roles",
					Prompt:   "  Roles",
					Help:     "Comma-separated subset of: planner, worker, main.",
					Type:     TypeMultiChoice,
					Choices:  roleKeys,
					Required: true,
				},
				{
					ID:      "outputFormat",
					Prompt:  "  Output format",
					Help:    "text (default), or a structured format so results parse into per-item verdicts.",
					Type:    TypeChoice,
					Choices: toolOutputFormats,
					Default: "text",
				},
				{
					ID:      "timeoutSec",
					Prompt:  "  Timeout (seconds; empty = engine default)",
					Type:    TypeInt,
					Default: 0,
					Validate: func(s string) error {
						n, err := parseInt(s)
						if err != nil || n < 0 {
							return fmt.Errorf("want a non-negative number of seconds (got %q)", s)
						}
						return nil
					},
				},
			},
		},

		// --- guard -----------------------------------------------------------
		{
			ID:      "guard.denyPatterns",
			Prompt:  "Guard deny patterns — commands agents must never run",
			Help:    "Comma-separated regexes over tool input, e.g. rm\\s+-rf\\s+/, git\\s+push\\s+--force. Must compile as Go regexps.",
			Type:    TypeStringList,
			Default: nil,
		},
		{
			ID:      "guard.askPatterns",
			Prompt:  "Guard ask patterns — commands that require human approval",
			Help:    "Comma-separated regexes, e.g. git\\s+push. Must compile as Go regexps.",
			Type:    TypeStringList,
			Default: nil,
		},

		// --- tuning ------------------------------------------------------------
		{
			ID:       "tuning.workers",
			Prompt:   "Worker count (parallel intents)",
			Type:     TypeInt,
			Default:  3,
			Validate: positiveInt,
		},
		{
			ID:       "tuning.debounceMs",
			Prompt:   "Debounce (milliseconds between planner wakes)",
			Type:     TypeInt,
			Default:  800,
			Validate: positiveInt,
		},
		{
			ID:       "tuning.heartbeatSeconds",
			Prompt:   "Heartbeat (seconds between planner heartbeats)",
			Type:     TypeInt,
			Default:  600,
			Validate: positiveInt,
		},

		// --- variables ---------------------------------------------------------
		{
			ID:     "variables",
			Prompt: "Configuration variables — {{var}} inputs the pack needs (press Enter to skip)",
			Help:   "Secret variables resolve from the environment only and are never persisted.",
			Type:   TypeVarList,
			Fields: []Question{
				{
					ID:       "name",
					Prompt:   "Variable name",
					Help:     "SCREAMING_CASE, e.g. GITHUB_TOKEN. Press Enter to finish the list.",
					Type:     TypeString,
					Required: true,
					Validate: ValidateScreamingCase,
				},
				{
					ID:      "description",
					Prompt:  "  Description (what breaks without it?)",
					Type:    TypeString,
					Default: "",
				},
				{
					ID:      "secret",
					Prompt:  "  Secret (environment-only, never persisted)?",
					Type:    TypeBool,
					Default: false,
				},
				{
					ID:      "required",
					Prompt:  "  Required (pack refuses to run without it)?",
					Type:    TypeBool,
					Default: false,
				},
			},
		},
	}
}

// fieldElementQuestions returns the element prompts shared by the finding
// extra-fields loop (extracted so Phase 4's goal-fields flow can reuse the
// same policy).
func fieldElementQuestions() []Question {
	return []Question{
		{
			ID:       "name",
			Prompt:   "Field name",
			Help:     "Simple payload key, e.g. severity. Press Enter to finish the list.",
			Type:     TypeString,
			Required: true,
			Validate: ValidateIdentifier,
		},
		{
			ID:      "type",
			Prompt:  "  Type",
			Type:    TypeChoice,
			Choices: findingFieldTypes,
			Default: "string",
		},
		{
			ID:      "required",
			Prompt:  "  Required (agents must always fill it)?",
			Type:    TypeBool,
			Default: false,
		},
		{
			ID:      "description",
			Prompt:  "  Description",
			Type:    TypeString,
			Default: "",
		},
	}
}

// fieldByID returns the element question with the given ID, or an error —
// a misconfigured loop is a programming error, not a runtime condition.
func fieldByID(q Question, id string) (Question, error) {
	for _, f := range q.Fields {
		if f.ID == id {
			return f, nil
		}
	}
	return Question{}, fmt.Errorf("wizard: question %q (%s) has no element question %q", q.ID, q.Type, id)
}

func positiveInt(s string) error {
	n, err := parseInt(s)
	if err != nil || n <= 0 {
		return fmt.Errorf("want a positive whole number (got %q)", s)
	}
	return nil
}

// parseInt is strconv.Atoi with surrounding whitespace tolerated.
func parseInt(s string) (int, error) {
	return strconv.Atoi(strings.TrimSpace(s))
}
