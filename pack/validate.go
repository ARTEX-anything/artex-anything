package pack

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// ReservedEngineTools is the single source of truth for the graph-tool names
// the engine itself provides (see engine/graphtools). Role tool lists may
// reference these directly; anything else must be declared in the pack's
// tools[] (and cli/inprocess tools must NOT appear in role tool lists —
// they attach via tools[].roles scoping; see roleBindingErr). Consumers
// outside this package (cmd/verify-pack, wizard) must use this list instead
// of keeping their own copies — TestReservedEngineTools… in validate_test.go
// pins it against the tools graphtools actually registers.
//
// NOTE: the list includes reserved vocabulary the engine does not (yet)
// register — get_worker_trace, search_all_worker_traces, list_worker_traces
// (docs/design/00-domainpack.md §6) — so the reference dev pack and wizard
// output validate against their planned toolsets. (expand_digest WAS in this
// group; wave-2 promoted it to a registered tool — cold-graph digesting,
// engine/graphtools/digest.go.) The test documents that split so drift is
// visible in both directions.
var ReservedEngineTools = []string{
	"graph_overview",
	"add_intent",
	"record_fact",
	"report_finding",
	"set_goals",
	"insert_entities",
	"prove_goal",
	"node_detail",
	"get_worker_output",
	"get_worker_trace",
	"search_all_worker_traces",
	"list_worker_traces",
	"expand_digest",
	"list_facts",
}

// validFieldName matches a "simple name": a dedupKey field path must be a
// plain identifier, not a dotted/slash path (paths are payload-JSON keys
// materialized into a unique index, so nesting is rejected).
var validFieldName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Name patterns mirrored from schema/pack.schema.json (the conformance test
// asserts the mirroring): pack name, entity type name.
var (
	packNameRe   = regexp.MustCompile(`^[a-z][a-z0-9]*(-[a-z0-9]+)*$`)
	entityNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// known tool kinds / prover kinds / role kinds / rule actions
var (
	knownToolKinds   = []string{"mcp", "cli", "inprocess", "override"}
	knownProverKinds = []string{"command", "test-parser", "judge", "manual", "scheduled", "custom"}
	knownRoleKinds   = []string{"planner", "worker", "main", "custom"}
	knownActions     = []string{"allow", "ask", "deny"}
	// knownPlannerWakePolicies mirrors the schema enum for
	// tuning.plannerWakePolicy ("" = engine default = fixed).
	knownPlannerWakePolicies = []string{"fixed", "adaptive"}
)

// Validate runs the semantic "packfest" pass over the manifest (docs/design/
// 01-pack-spec.md §Validation, pass 2). It complements the structural JSON
// Schema pass: every referenced file path, every cross-reference between
// declared objects, and the identity/secrets invariants are checked here.
//
// Relative paths (prompt, rubric, judgePolicy) are resolved against the
// process working directory — run it with the pack root as cwd, or use
// ValidatePack(dir). ALL problems are reported in one error, one line per
// problem, in field-path form:
//
//	pack: roles[0].prompt: file not found: prompts/planner.md
func (p *Pack) Validate() error {
	return p.validateIn("")
}

// ValidatePack loads the pack rooted at dir and validates it with relative
// paths resolved against dir.
func ValidatePack(dir string) error {
	p, err := Load(dir)
	if err != nil {
		return err
	}
	return p.validateIn(dir)
}

func (p *Pack) validateIn(dir string) error {
	v := &validator{pack: p, dir: dir}

	v.checkIdentity()
	v.checkRoles()
	v.checkMCPServers()
	v.checkTools()
	v.checkProvers()
	v.checkEntities()
	v.checkGoalTemplate()
	v.checkMetrics()
	v.checkVariables()
	v.checkGuard()
	v.checkEnrichment()
	v.checkTuning()
	v.checkReservedVocabulary()

	if len(v.problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(v.problems, "\n"))
}

type validator struct {
	pack *Pack
	dir  string
	// proverNames is populated by checkProvers before goal checks use it.
	proverNames map[string]bool
	problems    []string
}

func (v *validator) add(field, format string, args ...any) {
	v.problems = append(v.problems, fmt.Sprintf("pack: %s: %s", field, fmt.Sprintf(format, args...)))
}

// checkFile verifies a manifest-referenced relative path exists.
func (v *validator) checkFile(field, path string) {
	if path == "" {
		return
	}
	full := path
	if v.dir != "" {
		full = filepath.Join(v.dir, filepath.FromSlash(path))
	}
	if fi, err := os.Stat(full); err != nil {
		if os.IsNotExist(err) {
			v.add(field, "file not found: %s", path)
		} else {
			v.add(field, "cannot stat %s: %v", path, err)
		}
	} else if fi.IsDir() {
		v.add(field, "path is a directory, want a file: %s", path)
	}
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// --- roles ---------------------------------------------------------------

func (v *validator) checkRoles() {
	counts := map[string]int{}
	for i, r := range v.pack.Roles {
		if r.Key == "" {
			v.add(fmt.Sprintf("roles[%d].key", i), "key is required")
			continue
		}
		counts[r.Key]++
		if r.Kind == "" {
			v.add(fmt.Sprintf("roles[%d].kind", i), "kind is required")
		} else if !contains(knownRoleKinds, r.Kind) {
			v.add(fmt.Sprintf("roles[%d].kind", i), "unknown kind %q (want %s)", r.Kind, strings.Join(knownRoleKinds, "|"))
		}
		// Schema minima; 0 means "engine default" and skips the check.
		if r.RunSeconds != 0 && r.RunSeconds < 30 {
			v.add(fmt.Sprintf("roles[%d].runSeconds", i), "%d below the schema minimum 30 (0 = engine default)", r.RunSeconds)
		}
		if r.MaxTurns < 0 {
			v.add(fmt.Sprintf("roles[%d].maxTurns", i), "%d below the schema minimum 1 (0 = engine default)", r.MaxTurns)
		}
		// roles[].model: optional model-id override; when declared it must be
		// a non-empty (non-whitespace) string — an empty string would route
		// nowhere silently.
		if strings.TrimSpace(r.Model) == "" && r.Model != "" {
			v.add(fmt.Sprintf("roles[%d].model", i), "model must be a non-empty string (empty = no override; omit the field)")
		}
		if r.Prompt == "" {
			v.add(fmt.Sprintf("roles[%d].prompt", i), "prompt path is required")
		} else {
			v.checkFile(fmt.Sprintf("roles[%d].prompt", i), r.Prompt)
		}
		if r.Wrapup != "" {
			v.checkFile(fmt.Sprintf("roles[%d].wrapup", i), r.Wrapup)
		}
		for _, t := range r.Tools {
			if msg := v.roleBindingErr(t); msg != "" {
				v.add(fmt.Sprintf("roles[%d].tools", i), "%s", msg)
			}
		}
		for pi, ph := range r.Phases {
			for _, t := range ph.Tools {
				if msg := v.roleBindingErr(t); msg != "" {
					v.add(fmt.Sprintf("roles[%d].phases[%d].tools", i, pi), "%s", msg)
				}
			}
		}
	}
	for _, key := range ReservedRoleKeys {
		switch counts[key] {
		case 0:
			v.add("roles", "missing required role key %q", key)
		case 1:
		default:
			v.add("roles", "role key %q declared %d times (must exist exactly once)", key, counts[key])
		}
	}
}

// packToolKind looks a pack-declared tool up by name ("" when undeclared).
func (v *validator) packToolKind(name string) string {
	for _, t := range v.pack.Tools {
		if t.Name == name {
			return t.Kind
		}
	}
	return ""
}

// roleBindingErr validates one role.Tools / phase.Tools entry. role tool
// lists bind GRAPH tools (engine-reserved names) or, for kind:mcp pack
// tools, name the tool for direct session binding. cli/inprocess tools are
// attached through their own tools[].roles scoping instead — listing them
// here is a silent no-op at runtime (the engine warns per session), so it is
// rejected at validation time.
func (v *validator) roleBindingErr(name string) string {
	if contains(ReservedEngineTools, name) {
		return ""
	}
	kind := v.packToolKind(name)
	switch kind {
	case "":
		return fmt.Sprintf("tool %q is neither a reserved engine tool nor declared in tools[]", name)
	case "mcp":
		return ""
	default:
		return fmt.Sprintf("tool %q is kind %s: cli/inprocess tools attach via their tools[].roles scoping, not role tool lists — remove this entry", name, kind)
	}
}

// checkMCPServers re-applies the mcp.json invariants for in-memory packs
// (Validate() must stand alone — wizard-generated manifests never round-trip
// through Load). The loader already rejects malformed files; this pass covers
// a Pack struct assembled programmatically and keeps the error taxonomy in
// field-path form.
func (v *validator) checkMCPServers() {
	for _, name := range mcpServerNames(v.pack.MCPServers) {
		s := v.pack.MCPServers[name]
		field := fmt.Sprintf("mcpServers.%s", name)
		if !mcpServerNameRe.MatchString(name) {
			v.add(field, "name %q must match ^[A-Za-z][A-Za-z0-9_-]*$ (names become mcp__<name>__<tool>)", name)
		}
		switch s.Transport {
		case MCPTransportStdio:
			if s.Command == "" {
				v.add(field, "transport stdio requires command")
			}
		case MCPTransportHTTP, MCPTransportSSE:
			if s.URL == "" {
				v.add(field, "transport %s requires url", s.Transport)
			}
		case "":
			v.add(field, "transport is required (stdio|http|sse)")
		default:
			v.add(field, "unknown transport %q (want %s)", s.Transport, strings.Join(knownMCPTransports, "|"))
		}
		if s.Command != "" && s.URL != "" {
			v.add(field, "command and url are mutually exclusive")
		}
	}
}

// mcpServerNames returns the sorted server names (deterministic error lines).
func mcpServerNames(m map[string]MCPServerSpec) []string {
	out := make([]string, 0, len(m))
	for name := range m {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// --- tools ----------------------------------------------------------------

func (v *validator) checkTools() {
	seen := map[string]bool{}
	for i, t := range v.pack.Tools {
		field := fmt.Sprintf("tools[%d] (%s)", i, t.Name)
		if t.Name == "" {
			field = fmt.Sprintf("tools[%d]", i)
			v.add(field, "name is required")
		} else if seen[t.Name] {
			v.add(field, "duplicate tool name (tool names must be unique across kinds)")
		}
		seen[t.Name] = true

		switch t.Kind {
		case "mcp":
			if t.MCPServer == "" {
				v.add(field, "kind mcp requires mcpServer")
			} else if _, ok := v.pack.MCPServers[t.MCPServer]; !ok {
				v.add(field, "mcpServer %q is not declared in mcp.json (declared: %s)",
					t.MCPServer, strings.Join(mcpServerNames(v.pack.MCPServers), ", "))
			}
			if t.MCPTool == "" {
				v.add(field, "kind mcp requires mcpTool")
			}
		case "cli":
			if len(t.Command) == 0 {
				v.add(field, "kind cli requires a non-empty command")
			}
			if t.Workdir != "" {
				// The engine joins spec.Workdir onto the run working
				// directory (cmd.Dir). An absolute path or a '..' segment
				// would escape the run's workspace entirely — the audit pack
				// contract is that declared workdirs live INSIDE the target.
				if filepath.IsAbs(t.Workdir) || containsDotDot(t.Workdir) {
					v.add(field, "workdir %q must be a relative path without '..' segments (it is joined under the run working directory)", t.Workdir)
				}
			}
		case "inprocess":
			if t.Builtin == "" {
				v.add(field, "kind inprocess requires builtin handler id")
			}
		case "override":
			if t.Target == "" {
				v.add(field, "kind override requires target")
			} else if !contains(ReservedEngineTools, t.Target) {
				v.add(field, "override target %q not found in engine tool set", t.Target)
			}
		default:
			v.add(field, "unknown kind %q (want %s)", t.Kind, strings.Join(knownToolKinds, "|"))
		}
	}
}

// --- provers ----------------------------------------------------------------

func (v *validator) checkProvers() {
	v.proverNames = map[string]bool{}
	for i, pr := range v.pack.Provers {
		field := fmt.Sprintf("provers[%d] (%s)", i, pr.Name)
		if pr.Name == "" {
			field = fmt.Sprintf("provers[%d]", i)
			v.add(field, "name is required")
		} else if v.proverNames[pr.Name] {
			v.add(field, "duplicate prover name (prover names must be unique)")
		}
		v.proverNames[pr.Name] = true

		if !contains(knownProverKinds, pr.Kind) {
			v.add(field, "unknown kind %q (want %s)", pr.Kind, strings.Join(knownProverKinds, "|"))
			continue
		}
		switch pr.Kind {
		case "command":
			if len(pr.Command) == 0 {
				v.add(field, "kind command requires a non-empty command")
			}
			if pr.PassWhen != "" && pr.PassWhen != "exitZero" {
				v.add(field, "passWhen %q unsupported for kind command (only \"exitZero\")", pr.PassWhen)
			}
		case "test-parser":
			if len(pr.Command) == 0 {
				v.add(field, "kind test-parser requires a non-empty command")
			}
			if f := pr.Format; f != "go-test-json" && f != "junit" && f != "jest" {
				v.add(field, "format %q unsupported (want go-test-json|junit|jest)", f)
			}
		case "judge":
			if pr.Rubric == "" {
				v.add(field, "kind judge requires a rubric path")
			} else {
				v.checkFile(fmt.Sprintf("provers[%d].rubric", i), pr.Rubric)
			}
		case "manual":
			if len(pr.Approvers) == 0 {
				v.add(field, "kind manual requires at least one approver")
			}
			for _, a := range pr.Approvers {
				if !contains(ReservedRoleKeys, a) {
					v.add(fmt.Sprintf("provers[%d].approvers", i), "approver %q is not a reserved role key", a)
				}
			}
		}
	}
}

// --- entities ---------------------------------------------------------------

func (v *validator) checkEntities() {
	// Schema: domain.entities is required (and an entity graph with no entity
	// types cannot exist).
	if len(v.pack.Domain.Entities) == 0 {
		v.add("domain.entities", "entities is required and must be non-empty")
	}
	declared := map[string]bool{}
	for _, e := range v.pack.Domain.Entities {
		declared[e.Name] = true
	}
	seen := map[string]bool{}
	for i, e := range v.pack.Domain.Entities {
		field := fmt.Sprintf("domain.entities[%d] (%s)", i, e.Name)
		if e.Name == "" {
			field = fmt.Sprintf("domain.entities[%d]", i)
			v.add(field, "name is required")
		} else if seen[e.Name] {
			v.add(field, "duplicate entity type name")
		} else if !entityNameRe.MatchString(e.Name) {
			v.add(field, "name %q must match ^[a-z][a-z0-9_]*$ (schema entityType.name.pattern)", e.Name)
		}
		seen[e.Name] = true

		if !e.SoftIdentity && len(e.DedupKey) == 0 {
			v.add(field, "dedupKey is required and must be non-empty unless softIdentity: true")
		}
		for j, f := range e.DedupKey {
			if !validFieldName.MatchString(f) {
				v.add(fmt.Sprintf("%s.dedupKey[%d]", field, j),
					"field %q must be a simple name (payload key), not a path", f)
			}
		}
		for j, parent := range e.Parents {
			if !declared[parent] {
				v.add(fmt.Sprintf("%s.parents[%d]", field, j),
					"parent entity type %q not declared in domain.entities", parent)
			}
		}
	}
}

// --- goal template / metrics / variables / guard ------------------------------

func (v *validator) checkGoalTemplate() {
	gt := v.pack.Domain.Nodes.GoalTemplate
	if gt.Prover != "" && !v.hasProver(gt.Prover) {
		v.add("domain.nodes.goalTemplate.prover", "prover %q not declared in provers[]", gt.Prover)
	}
	if gt.AutoProve && gt.Prover == "" {
		v.add("domain.nodes.goalTemplate", "autoProve: true requires goalTemplate.prover to be set")
	}
	knownFieldTypes := []string{"string", "number", "boolean", "object", "array"}
	for i, f := range gt.Fields {
		if f.Name == "" {
			v.add(fmt.Sprintf("domain.nodes.goalTemplate.fields[%d]", i), "name is required")
		}
		if !contains(knownFieldTypes, f.Type) {
			v.add(fmt.Sprintf("domain.nodes.goalTemplate.fields[%d].type", i),
				"unknown type %q (want %s)", f.Type, strings.Join(knownFieldTypes, "|"))
		}
	}
}

func (v *validator) hasProver(name string) bool {
	if v.proverNames == nil {
		v.proverNames = map[string]bool{}
		for _, pr := range v.pack.Provers {
			v.proverNames[pr.Name] = true
		}
	}
	return v.proverNames[name]
}

func (v *validator) checkMetrics() {
	for i, m := range v.pack.Metrics {
		if m.Name == "" {
			v.add(fmt.Sprintf("metrics[%d]", i), "name is required")
		}
		if m.FromProver != "" && !v.hasProver(m.FromProver) {
			v.add(fmt.Sprintf("metrics[%d].fromProver", i), "prover %q not declared in provers[]", m.FromProver)
		}
		if !m.Builtin && m.FromProver == "" {
			v.add(fmt.Sprintf("metrics[%d]", i), "must set builtin: true or fromProver")
		}
	}
}

func (v *validator) checkVariables() {
	for i, va := range v.pack.Variables {
		field := fmt.Sprintf("variables[%d] (%s)", i, va.Name)
		if va.Name == "" {
			v.add(fmt.Sprintf("variables[%d]", i), "name is required")
		}
		// Secrets resolve from the environment only — never defaults, never
		// persisted (decision D6). A defaulted secret is a contradiction.
		if va.Secret && va.Required && va.Default != "" {
			v.add(field, "required secret variables must not carry a default (secrets resolve from the environment only)")
		}
		if !va.Secret && !va.Required && va.Default == "" {
			// Declares nothing usable; warn-level, not fatal.
			v.add(field, "variable has neither default, required, nor secret — it can never resolve")
		}
	}
}

func (v *validator) checkGuard() {
	g := v.pack.Guard
	if g.JudgePolicy != "" {
		v.checkFile("guard.judgePolicy", g.JudgePolicy)
	}
	for i, r := range g.Rules {
		field := fmt.Sprintf("guard.rules[%d]", i)
		if !contains(knownActions, r.Action) {
			v.add(field, "unknown action %q (want allow|ask|deny)", r.Action)
		}
		if r.Match.Tool == "" && r.Match.Input == "" {
			v.add(field, "match must set tool and/or input")
		}
	}
}

// checkReservedVocabulary rejects pack-declared names that collide with the
// engine-reserved vocabularies (docs/design/00-domainpack.md §6). Node
// kinds, edge relations, and the intent state machine are engine-owned
// namespaces: a tool or prover named like a node kind would shadow the
// reasoning graph's vocabulary in prompts and role tool lists; an
// extraRelations entry duplicating a reserved relation is ambiguity, not
// extension (extras are appended to the reserved set); and the intent state
// machine is documented as non-extendable (see NodeSpec.StateExtensions).
func (v *validator) checkReservedVocabulary() {
	for i, t := range v.pack.Tools {
		if contains(ReservedNodeKinds, t.Name) {
			v.add(fmt.Sprintf("tools[%d] (%s)", i, t.Name),
				"name %q collides with the engine-reserved node-kind vocabulary (rename the tool)", t.Name)
		}
	}
	for i, pr := range v.pack.Provers {
		if contains(ReservedNodeKinds, pr.Name) {
			v.add(fmt.Sprintf("provers[%d] (%s)", i, pr.Name),
				"name %q collides with the engine-reserved node-kind vocabulary (rename the prover)", pr.Name)
		}
	}
	for i, rel := range v.pack.Domain.Edges.ExtraRelations {
		if contains(ReservedEdgeRels, rel) {
			v.add(fmt.Sprintf("domain.edges.extraRelations[%d]", i),
				"relation %q is engine-reserved (extras are appended to the reserved set; duplicates are rejected)", rel)
		}
	}
	if _, ok := v.pack.Domain.Nodes.StateExtensions["intent"]; ok {
		v.add("domain.nodes.stateExtensions",
			`"intent" is engine-reserved: the intent state machine cannot be extended`)
	}
}

// checkIdentity enforces the schema's pack-name constraints: required,
// pattern ^[a-z][a-z0-9]*(-[a-z0-9]+)*$, maxLength 64. (Load enforces
// apiVersion and non-empty name/version; Validate() must also stand on its
// own for in-memory packs, e.g. wizard-generated manifests.)
func (v *validator) checkIdentity() {
	if v.pack.Name == "" {
		v.add("name", "name is required")
		return
	}
	if !packNameRe.MatchString(v.pack.Name) {
		v.add("name", "name %q must match ^[a-z][a-z0-9]*(-[a-z0-9]+)*$ (schema pack.name.pattern)", v.pack.Name)
	}
	if len(v.pack.Name) > 64 {
		v.add("name", "name is %d characters long, schema maximum is 64", len(v.pack.Name))
	}
}

// checkEnrichment validates the enrichment[] jobs against the schema's
// enrichJob definition: name required and unique, entityTypes non-empty and
// declared in domain.entities, exactly one of command/builtin (the runner is
// one or the other, never both, never neither), cooldownSeconds >= 30 when
// set (0 = engine default 300).
func (v *validator) checkEnrichment() {
	if len(v.pack.Enrichment) == 0 {
		return
	}
	declared := map[string]bool{}
	for _, e := range v.pack.Domain.Entities {
		declared[e.Name] = true
	}
	seen := map[string]bool{}
	for i, job := range v.pack.Enrichment {
		field := fmt.Sprintf("enrichment[%d] (%s)", i, job.Name)
		if job.Name == "" {
			field = fmt.Sprintf("enrichment[%d]", i)
			v.add(field, "name is required")
		} else if seen[job.Name] {
			v.add(field, "duplicate enrichment job name (job names must be unique)")
		}
		seen[job.Name] = true

		if len(job.EntityTypes) == 0 {
			v.add(field+".entityTypes", "entityTypes is required and must be non-empty")
		}
		for j, et := range job.EntityTypes {
			if !declared[et] {
				v.add(fmt.Sprintf("%s.entityTypes[%d]", field, j),
					"entity type %q not declared in domain.entities", et)
			}
		}

		hasCommand, hasBuiltin := len(job.Command) > 0, job.Builtin != ""
		switch {
		case !hasCommand && !hasBuiltin:
			v.add(field, "requires command or builtin (exactly one)")
		case hasCommand && hasBuiltin:
			v.add(field, "command and builtin are mutually exclusive (set exactly one)")
		}

		if job.CooldownSeconds != 0 && job.CooldownSeconds < 30 {
			v.add(field+".cooldownSeconds", "%d below the schema minimum 30 (0 = engine default 300)", job.CooldownSeconds)
		}
	}
}

// checkTuning enforces the schema's tuning minimums and overviewCaps
// positivity. 0 always means "engine default" (pack.schema.json defaults) and
// skips the check; anything set must respect the schema minimum.
func (v *validator) checkTuning() {
	t := v.pack.Tuning
	for _, m := range []struct {
		field    string
		got, min int
	}{
		{"tuning.debounceMs", t.DebounceMs, 100},
		{"tuning.heartbeatSeconds", t.HeartbeatSeconds, 60},
		{"tuning.frontierTopN", t.FrontierTopN, 1},
		{"tuning.workers", t.Workers, 1},
		{"tuning.coldRounds", t.ColdRounds, 1},
		{"tuning.coldMinGroup", t.ColdMinGroup, 2},
	} {
		if m.got != 0 && m.got < m.min {
			v.add(m.field, "%d below the schema minimum %d (0 = engine default)", m.got, m.min)
		}
	}
	// budgetTokens: 0 = unlimited; anything else must be positive.
	if t.BudgetTokens < 0 {
		v.add("tuning.budgetTokens", "%d must be >= 0 (0 = unlimited)", t.BudgetTokens)
	}
	if p := t.PlannerWakePolicy; p != "" && !contains(knownPlannerWakePolicies, p) {
		v.add("tuning.plannerWakePolicy", "unknown policy %q (want %s; empty = engine default)",
			p, strings.Join(knownPlannerWakePolicies, "|"))
	}
	caps := v.pack.Tuning.OverviewCaps
	for _, c := range []struct {
		field string
		got   int
	}{
		{"tuning.overviewCaps.openIntents", caps.OpenIntents},
		{"tuning.overviewCaps.recentDone", caps.RecentDone},
		{"tuning.overviewCaps.facts", caps.Facts},
		{"tuning.overviewCaps.findings", caps.Findings},
		{"tuning.overviewCaps.digests", caps.Digests},
	} {
		if c.got < 0 {
			v.add(c.field, "%d must be positive (0 = engine default)", c.got)
		}
	}
}

// containsDotDot reports whether the path contains a '..' path segment
// (not a bare substring — "a..b" and "..-backup" are legitimate names).
// ToSlash first: on Windows a raw backslash form is still segment-checked.
func containsDotDot(p string) bool {
	for _, seg := range strings.Split(filepath.ToSlash(p), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}
