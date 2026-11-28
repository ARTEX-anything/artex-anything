// Package pack defines the domain-pack manifest types and loader for
// ARTEX-anything. A pack is a directory bundle: pack.yaml manifest plus
// prompts/, policies/, skills/, mcp.json (see docs/design/01-pack-spec.md).
//
// Design references:
//   - Decision record: docs/design/00-domainpack.md (D1–D14)
//   - Format precedents: Claude Code plugins, Helm charts, K8s CRDs, MCP server.json
//
// NOTE (Phase 1): written against norma v0.4.3 (verified API reference,
// 2026-11-26). Not yet compiled — no Go toolchain on the design machine.
// Validation is two-pass: pack.schema.json (structural) + Load (semantic).
package pack

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// APIVersion is the only pack-format version this loader accepts.
const APIVersion = "artex-anything.dev/v1alpha1"

// Reserved vocabularies — packs may extend but never redefine these.
var (
	ReservedNodeKinds    = []string{"goal", "intent", "fact", "finding", "hint", "digest"}
	ReservedEdgeRels     = []string{"spawns", "derived_from", "yields", "proves", "covers"}
	ReservedIntentStates = []string{"open", "running", "paused", "done", "blocked", "exhausted", "stopped", "deleted"}
	ReservedRoleKeys     = []string{"planner", "worker", "main"}
)

// Pack is the parsed pack.yaml manifest.
type Pack struct {
	APIVersion  string   `yaml:"apiVersion" json:"apiVersion"`
	SchemaRef   string   `yaml:"$schema,omitempty" json:"$schema,omitempty"`
	Name        string   `yaml:"name" json:"name"`
	Version     string   `yaml:"version" json:"version"`
	Requires    Requires `yaml:"requires,omitempty" json:"requires,omitempty"`
	Description string   `yaml:"description,omitempty" json:"description,omitempty"`
	License     string   `yaml:"license,omitempty" json:"license,omitempty"`
	Keywords    []string `yaml:"keywords,omitempty" json:"keywords,omitempty"`
	Author      Author   `yaml:"author,omitempty" json:"author,omitempty"`

	Domain     DomainSpec   `yaml:"domain" json:"domain"`
	Roles      []RoleSpec   `yaml:"roles" json:"roles"`
	Tools      []ToolSpec   `yaml:"tools,omitempty" json:"tools,omitempty"`
	Provers    []ProverSpec `yaml:"provers,omitempty" json:"provers,omitempty"`
	Enrichment []EnrichJob  `yaml:"enrichment,omitempty" json:"enrichment,omitempty"`
	Metrics    []MetricSpec `yaml:"metrics,omitempty" json:"metrics,omitempty"`
	Guard      GuardSpec    `yaml:"guard,omitempty" json:"guard,omitempty"`
	Tuning     TuningSpec   `yaml:"tuning,omitempty" json:"tuning,omitempty"`
	Variables  []Variable   `yaml:"variables,omitempty" json:"variables,omitempty"`

	// MCPServers comes from the sibling mcp.json (not pack.yaml — hence no
	// yaml tag). Empty when the pack ships no mcp.json; tool specs of
	// kind:mcp reference entries here by name (MCPServer field).
	MCPServers map[string]MCPServerSpec `yaml:"-" json:"mcpServers,omitempty"`
}

type Requires struct {
	Engine string `yaml:"engine,omitempty" json:"engine,omitempty"`
}

type Author struct {
	Name  string `yaml:"name,omitempty" json:"name,omitempty"`
	Email string `yaml:"email,omitempty" json:"email,omitempty"`
	URL   string `yaml:"url,omitempty" json:"url,omitempty"`
}

// DomainSpec declares the domain's ground-truth entity graph and the
// reasoning-node vocabulary extensions.
type DomainSpec struct {
	Entities []EntityType `yaml:"entities" json:"entities"`
	Nodes    NodeSpec     `yaml:"nodes,omitempty" json:"nodes,omitempty"`
	Edges    EdgeSpec     `yaml:"edges,omitempty" json:"edges,omitempty"`
}

// EntityType declares one ground-truth entity type. DedupKey field paths are
// materialized by the engine as a partial unique index over the polymorphic
// entities table (ARTEX db/schema.sql:83-91 mechanism, pack-declared).
type EntityType struct {
	Name         string   `yaml:"name" json:"name"`
	Label        string   `yaml:"label,omitempty" json:"label,omitempty"`
	Description  string   `yaml:"description,omitempty" json:"description,omitempty"`
	DedupKey     []string `yaml:"dedupKey,omitempty" json:"dedupKey,omitempty"`
	SoftIdentity bool     `yaml:"softIdentity,omitempty" json:"softIdentity,omitempty"` // advisory dedup, no unique index
	Parents      []string `yaml:"parents,omitempty" json:"parents,omitempty"`           // allowed parent entity types
}

type NodeSpec struct {
	// PayloadSchemas: JSON Schema per reserved node kind.
	PayloadSchemas map[string]map[string]any `yaml:"payloadSchemas,omitempty" json:"payloadSchemas,omitempty"`
	// StateExtensions: extra legal states per kind. Intent's machine is
	// engine-reserved and cannot be extended (see ReservedIntentStates).
	StateExtensions map[string][]string `yaml:"stateExtensions,omitempty" json:"stateExtensions,omitempty"`
	GoalTemplate    GoalTemplate        `yaml:"goalTemplate,omitempty" json:"goalTemplate,omitempty"`
}

type GoalTemplate struct {
	Prover    string      `yaml:"prover,omitempty" json:"prover,omitempty"`
	AutoProve bool        `yaml:"autoProve,omitempty" json:"autoProve,omitempty"`
	Fields    []GoalField `yaml:"fields,omitempty" json:"fields,omitempty"`
}

type GoalField struct {
	Name        string `yaml:"name" json:"name"`
	Type        string `yaml:"type" json:"type"` // string|number|boolean|object|array
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

type EdgeSpec struct {
	// ExtraRelations appended to ReservedEdgeRels; 'covers' stays engine-only.
	ExtraRelations []string `yaml:"extraRelations,omitempty" json:"extraRelations,omitempty"`
}

// RoleSpec declares one agent role. Keys planner/worker/main carry engine
// semantics (frontier claiming, single-mandate execution, HITL chat).
type RoleSpec struct {
	Key        string         `yaml:"key" json:"key"`
	Kind       string         `yaml:"kind" json:"kind"`     // planner|worker|main|custom
	Prompt     string         `yaml:"prompt" json:"prompt"` // path relative to pack root
	Tools      []string       `yaml:"tools,omitempty" json:"tools,omitempty"`
	Phases     []PhaseBinding `yaml:"phases,omitempty" json:"phases,omitempty"`
	MaxTurns   int            `yaml:"maxTurns,omitempty" json:"maxTurns,omitempty"`
	RunSeconds int            `yaml:"runSeconds,omitempty" json:"runSeconds,omitempty"`
	LLMProfile string         `yaml:"llmProfile,omitempty" json:"llmProfile,omitempty"`
	Wrapup     string         `yaml:"wrapup,omitempty" json:"wrapup,omitempty"`
	// Model is the LLM model id this role's calls are routed to. The engine
	// honors it for the worker role today (workers are the bulk of campaign
	// spend — route them to a cheaper model); planner/main/judge calls keep
	// the host model. Precedence (see loop.WorkerModel): this pack value
	// wins when set; otherwise the ARTEX_WORKER_MODEL environment variable;
	// otherwise the host default model. Empty = no override.
	Model string `yaml:"model,omitempty" json:"model,omitempty"`
}

// PhaseBinding restricts a role's toolset while in a named phase
// (mechanically enforced, ARTEX planner/worker binding pattern).
type PhaseBinding struct {
	Name  string   `yaml:"name" json:"name"`
	Tools []string `yaml:"tools" json:"tools"`
}

// ToolSpec declares a pack tool. Kind decides where the handler lives:
//
//	mcp       — from an mcp.json server (norma mcp client or mcphttp)
//	cli       — wrapped command; outputFormat enables structured parsing
//	inprocess — Builtin handler id (engine-provided, e.g. verified-edit)
//	override  — prose/schema/defaults override of Target engine tool
//	  (ARTEX DecorateTool semantics: handlers stay in code, prose is data)
type ToolSpec struct {
	Name        string         `yaml:"name" json:"name"`
	Kind        string         `yaml:"kind" json:"kind"`
	Description string         `yaml:"description,omitempty" json:"description,omitempty"`
	Schema      map[string]any `yaml:"schema,omitempty" json:"schema,omitempty"`
	Roles       []string       `yaml:"roles,omitempty" json:"roles,omitempty"`
	ReadOnly    *bool          `yaml:"readOnly,omitempty" json:"readOnly,omitempty"`
	Deferred    bool           `yaml:"deferred,omitempty" json:"deferred,omitempty"`
	Defaults    map[string]any `yaml:"defaults,omitempty" json:"defaults,omitempty"`

	Builtin      string   `yaml:"builtin,omitempty" json:"builtin,omitempty"`   // kind: inprocess
	Feedback     string   `yaml:"feedback,omitempty" json:"feedback,omitempty"` // verified-mutation formatter
	Command      []string `yaml:"command,omitempty" json:"command,omitempty"`   // kind: cli
	Workdir      string   `yaml:"workdir,omitempty" json:"workdir,omitempty"`
	OutputFormat string   `yaml:"outputFormat,omitempty" json:"outputFormat,omitempty"`
	TimeoutSec   int      `yaml:"timeoutSec,omitempty" json:"timeoutSec,omitempty"`
	MCPServer    string   `yaml:"mcpServer,omitempty" json:"mcpServer,omitempty"`
	MCPTool      string   `yaml:"mcpTool,omitempty" json:"mcpTool,omitempty"`
	Target       string   `yaml:"target,omitempty" json:"target,omitempty"` // kind: override
}

// ProverSpec declares a goal verifier. Builtin kinds are parameterized
// entirely in YAML; kind:custom resolves to a registered Go Prover.
type ProverSpec struct {
	Name     string   `yaml:"name" json:"name"`
	Kind     string   `yaml:"kind" json:"kind"` // command|test-parser|judge|manual|scheduled|custom
	Cost     string   `yaml:"cost,omitempty" json:"cost,omitempty"`
	Command  []string `yaml:"command,omitempty" json:"command,omitempty"`
	Workdir  string   `yaml:"workdir,omitempty" json:"workdir,omitempty"`
	PassWhen string   `yaml:"passWhen,omitempty" json:"passWhen,omitempty"` // exitZero|parse
	Format   string   `yaml:"format,omitempty" json:"format,omitempty"`     // go-test-json|junit|jest
	Baseline bool     `yaml:"baseline,omitempty" json:"baseline,omitempty"`
	Rubric   string   `yaml:"rubric,omitempty" json:"rubric,omitempty"`
	// Model is a free-form per-prover LLM profile. Keys read by the engine
	// (judge kind): "model" — advisory model id; "max_tokens" — per-request
	// response-token cap (default 16384; raise it for providers whose
	// thinking blocks consume the budget). Unknown keys are ignored.
	Model     map[string]any `yaml:"model,omitempty" json:"model,omitempty"`
	Approvers []string       `yaml:"approvers,omitempty" json:"approvers,omitempty"`
	Handler   string         `yaml:"handler,omitempty" json:"handler,omitempty"`
}

type EnrichJob struct {
	Name            string   `yaml:"name" json:"name"`
	EntityTypes     []string `yaml:"entityTypes" json:"entityTypes"`
	CooldownSeconds int      `yaml:"cooldownSeconds,omitempty" json:"cooldownSeconds,omitempty"`
	Command         []string `yaml:"command,omitempty" json:"command,omitempty"` // JSON output merges into payload
	Builtin         string   `yaml:"builtin,omitempty" json:"builtin,omitempty"`
}

type MetricSpec struct {
	Name       string `yaml:"name" json:"name"`
	Builtin    bool   `yaml:"builtin,omitempty" json:"builtin,omitempty"`       // scope⋈fact-anchors coverage
	FromProver string `yaml:"fromProver,omitempty" json:"fromProver,omitempty"` // derived from prover verdicts
}

type GuardSpec struct {
	EnabledTools []string    `yaml:"enabledTools,omitempty" json:"enabledTools,omitempty"`
	Rules        []GuardRule `yaml:"rules,omitempty" json:"rules,omitempty"`
	JudgePolicy  string      `yaml:"judgePolicy,omitempty" json:"judgePolicy,omitempty"` // policy body path; envelope engine-owned
}

type GuardRule struct {
	Action         string         `yaml:"action" json:"action"` // allow|ask|deny
	Match          GuardRuleMatch `yaml:"match" json:"match"`
	Reason         string         `yaml:"reason,omitempty" json:"reason,omitempty"`
	TimeoutSeconds int            `yaml:"timeoutSeconds,omitempty" json:"timeoutSeconds,omitempty"`
}

type GuardRuleMatch struct {
	Tool  string `yaml:"tool,omitempty" json:"tool,omitempty"`
	Input string `yaml:"input,omitempty" json:"input,omitempty"` // regex/substring over serialized input
}

// TuningSpec carries the engine constants ARTEX hardcodes; zero values
// fall back to the ENGINE constants in engine/loop (60s heartbeat, 2
// workers, 800ms debounce) — pack.schema.json documents suggested values
// but the loader never applies them automatically: a zero value always
// means "engine default", never "schema default".
type TuningSpec struct {
	DebounceMs       int `yaml:"debounceMs,omitempty" json:"debounceMs,omitempty"`
	HeartbeatSeconds int `yaml:"heartbeatSeconds,omitempty" json:"heartbeatSeconds,omitempty"`
	FrontierTopN     int `yaml:"frontierTopN,omitempty" json:"frontierTopN,omitempty"`
	Workers          int `yaml:"workers,omitempty" json:"workers,omitempty"`
	// ColdRounds and ColdMinGroup are validated (schema minimums, see
	// Validate's checkTuning) but not yet consumed by the engine
	// (schema-ahead): no loop code reads them today, so setting them is a
	// forward declaration, not a behavior change (decision D7).
	ColdRounds   int `yaml:"coldRounds,omitempty" json:"coldRounds,omitempty"`
	ColdMinGroup int `yaml:"coldMinGroup,omitempty" json:"coldMinGroup,omitempty"`
	// PlannerWakePolicy selects the planner heartbeat wake policy:
	// "fixed" (default; every heartbeat tick wakes the planner) or
	// "adaptive" (heartbeat ticks are skipped while at least one worker
	// holds a claimed intent — done events and hints always wake, and the
	// heartbeat stays the stall safety net whenever nothing is running).
	// Empty = engine default = fixed (behavior-preserving; packs opt in).
	PlannerWakePolicy string `yaml:"plannerWakePolicy,omitempty" json:"plannerWakePolicy,omitempty"`
	// BudgetTokens caps the run's cumulative token spend: summed over every
	// journalled usage row's reported output + reported input (cache-read is
	// a subset of input on every provider format, so it is NOT added again;
	// calls whose provider reports no input count contribute their output
	// only). 0 = unlimited. On exhaustion the run degrades gracefully: no
	// new intent claims, the planner is told to prove-or-wrap-up instead of
	// dispatching, and the task settles with terminal reason
	// budget_exhausted once nothing is running.
	BudgetTokens int         `yaml:"budgetTokens,omitempty" json:"budgetTokens,omitempty"`
	OverviewCaps OverviewCap `yaml:"overviewCaps,omitempty" json:"overviewCaps,omitempty"`
}

type OverviewCap struct {
	OpenIntents int `yaml:"openIntents,omitempty" json:"openIntents,omitempty"`
	RecentDone  int `yaml:"recentDone,omitempty" json:"recentDone,omitempty"`
	Facts       int `yaml:"facts,omitempty" json:"facts,omitempty"`
	Findings    int `yaml:"findings,omitempty" json:"findings,omitempty"`
	Digests     int `yaml:"digests,omitempty" json:"digests,omitempty"`
}

// Variable declares a config input. Secret variables resolve from the
// environment only — never defaults, never persisted (decision D6).
type Variable struct {
	Name        string `yaml:"name" json:"name"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
	Default     string `yaml:"default,omitempty" json:"default,omitempty"`
	Required    bool   `yaml:"required,omitempty" json:"required,omitempty"`
	Secret      bool   `yaml:"secret,omitempty" json:"secret,omitempty"`
}

// Load reads and structurally parses a pack from its directory. Semantic
// validation (paths exist, references resolve, {{var}} closure) lives in
// (*Pack).Validate() — the packfest pass — implemented in Phase 2 alongside
// the engine, so its error taxonomy can match the loader's.
func Load(dir string) (*Pack, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "pack.yaml"))
	if err != nil {
		return nil, fmt.Errorf("pack: reading pack.yaml: %w", err)
	}
	var p Pack
	if err := yaml.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("pack: parsing pack.yaml: %w", err)
	}
	if p.APIVersion != APIVersion {
		return nil, fmt.Errorf("pack: apiVersion %q not supported (want %q)", p.APIVersion, APIVersion)
	}
	if p.Name == "" || p.Version == "" {
		return nil, fmt.Errorf("pack: name and version are required")
	}
	servers, err := loadMCPServers(dir)
	if err != nil {
		return nil, err
	}
	p.MCPServers = servers
	return &p, nil
}

// ProverByName returns the pack's prover declaration by name.
func (p *Pack) ProverByName(name string) (ProverSpec, bool) {
	for _, pr := range p.Provers {
		if pr.Name == name {
			return pr, true
		}
	}
	return ProverSpec{}, false
}

// RoleByKey returns the pack's role declaration by key.
func (p *Pack) RoleByKey(key string) (RoleSpec, bool) {
	for _, r := range p.Roles {
		if r.Key == key {
			return r, true
		}
	}
	return RoleSpec{}, false
}
