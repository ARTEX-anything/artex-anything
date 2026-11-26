// assemble.go: one role's session toolset — graph tools, pack cli/mcp tools,
// deferred disclosure, skills — built by ONE assembly pass shared by the
// planner, the workers, and the manager chat path (bug 2/7 parity: chat
// assembles exactly what an engine session assembles).
//
// Disclosure model (decision D3, two-dimensional):
//   - eager    — schema advertised, directly callable.
//   - deferred — spec declares `deferred: true` (cli or mcp): schema
//     withheld, NAME advertised in the system prompt's deferred block,
//     callable via ExecuteExtraTool; seeded into the session's UnlockSet.
//   - locked   — tools of an MCP server attached only through a visible
//     skill's `mcps:` frontmatter: advertised like deferred, but NOT
//     callable until the skill is invoked (OnInvoke → unlock.Add + reveal
//     block). A server is attached for a role when a role.Tools entry names
//     one of its tools OR a visible skill names the server.
//
// The UnlockSet is ALWAYS constructed explicitly here. norma's nil
// UnlockSet + non-empty DeferredTools auto-unlocks every deferred tool
// (agentcore.go), which would silently defeat skill gating.
//
// Collisions are rejected at assembly with an error naming both tools — a
// pack tool resolving to an already-assembled name is authoring breakage,
// not last-writer-wins shadowing.
package loop

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/skill"
	"github.com/Autumn-27/norma/tool"

	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/pack"
)

// SessionTools is the assembled output for one role: everything a fresh
// agentcore session needs beyond its rendered system prompt.
type SessionTools struct {
	// tools is the full registry contents: the graph tools the assembly
	// started from plus every assembled pack tool — eager and withheld
	// alike. The harness filters the withheld schemas from the model's tool
	// list (Options.DeferredTools); the tools stay callable through
	// ExecuteExtraTool.
	tools []tool.CoreTool
	// deferred: advertised names, unlocked. locked: advertised names,
	// locked until their skill is invoked.
	deferred []string
	locked   []string
	unlock   *tool.UnlockSet
	skills   *skill.Registry
	// skillTools maps a skill name to the tool names its invocation unlocks
	// (the locked tools of the skill's mcps servers).
	skillTools map[string][]string
}

// DeferredNames returns the advertised (withheld-schema) tool names:
// deferred and locked combined.
func (st *SessionTools) DeferredNames() []string {
	out := make([]string, 0, len(st.deferred)+len(st.locked))
	out = append(out, st.deferred...)
	out = append(out, st.locked...)
	return out
}

// UnlockedNames returns the deferred names callable without a skill invoke
// (the UnlockSet's initial seeding).
func (st *SessionTools) UnlockedNames() []string {
	return append([]string(nil), st.deferred...)
}

// Unlock returns the session's deferred-tool gate. The same set travels with
// the options (skill OnInvoke adds to it; history replay seeds it).
func (st *SessionTools) Unlock() *tool.UnlockSet { return st.unlock }

// Skills returns the pack's skill registry (nil when the pack ships none).
func (st *SessionTools) Skills() *skill.Registry { return st.skills }

// Apply folds the assembly into agentcore.Options: appends every assembled
// tool, sets DeferredTools + the explicitly-seeded UnlockSet, appends the
// deferred-names block as the LAST system-prompt segment (DynamicBoundary
// covers the whole prompt — the names are fixed per session, so the prompt
// stays cacheable), and attaches the skills registry with its OnInvoke
// unlock hook.
func (st *SessionTools) Apply(opts *agentcore.Options) {
	opts.Tools = append(opts.Tools, st.tools...)
	names := st.DeferredNames()
	if len(names) > 0 {
		opts.DeferredTools = names
		// Never nil: nil + non-empty DeferredTools makes norma unlock
		// everything, which would defeat skill gating (package doc).
		opts.UnlockSet = st.unlock
		opts.SystemPrompt = append(opts.SystemPrompt, tool.RenderDeferredToolsBlock(names))
		opts.DynamicBoundary = len(opts.SystemPrompt)
	}
	if st.skills != nil && len(st.skills.List()) > 0 {
		st.skills.OnInvoke = func(s skill.Skill) string {
			names := st.skillTools[s.Name]
			if len(names) == 0 {
				return ""
			}
			st.unlock.Add(names...)
			return tool.RenderDeferredToolsBlock(names)
		}
		opts.Skills = st.skills
	}
}

// SessionAssembler assembles one role's session toolset. The loop builds one
// per role session (shared pool, shared cached skills); the manager chat
// path builds its own per turn over a per-invocation pool.
type SessionAssembler struct {
	pack    *pack.Pack
	packDir string
	role    pack.RoleSpec
	pool    *MCPPool
	policy  *guardPolicy
	skills  *skill.Registry
	workDir string
	logf    func(format string, args ...any)
}

// NewSessionAssembler builds the assembler for one role. packDir may be
// empty (no skills); pool may be nil (no MCP servers reachable); policy may
// be nil (no guard rules — allow-all).
func NewSessionAssembler(p *pack.Pack, packDir string, role pack.RoleSpec, pool *MCPPool, policy *GuardPolicy, workDir string, logf func(format string, args ...any)) *SessionAssembler {
	var inner *guardPolicy
	if policy != nil {
		inner = policy.inner
	}
	return &SessionAssembler{
		pack:    p,
		packDir: packDir,
		role:    role,
		pool:    pool,
		policy:  inner,
		skills:  loadSkills(packDir, logf),
		workDir: workDir,
		logf:    logf,
	}
}

func (a *SessionAssembler) log(format string, args ...any) {
	if a.logf != nil {
		a.logf(format, args...)
	}
}

// loadSkills loads the pack bundle's skills/ directory (nil when absent).
// A read failure degrades to empty with a log line — skills are additive
// disclosure, never a session blocker.
func loadSkills(packDir string, logf func(format string, args ...any)) *skill.Registry {
	if packDir == "" {
		return nil
	}
	dir := filepath.Join(packDir, "skills")
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	reg, err := skill.LoadDir(dir)
	if err != nil {
		if logf != nil {
			logf("loading pack skills from %s: %v", dir, err)
		}
		return nil
	}
	return reg
}

// Assemble builds the role's toolset: graph tools (the collision namespace
// starts from them), then every pack tool spec visible to the role. Returns
// an error on a tool-name collision — the caller treats it as an
// infrastructure failure (AbortEngineError), not a task outcome.
func (a *SessionAssembler) Assemble(ctx context.Context, graphTools []tool.CoreTool) (*SessionTools, error) {
	st := &SessionTools{
		tools:      append([]tool.CoreTool(nil), graphTools...),
		unlock:     tool.NewUnlockSet(), // replaced below with the deferred seeding
		skills:     a.skills,
		skillTools: map[string][]string{},
	}
	// The collision namespace spans the graph tools, the norma built-ins
	// (the session wraps tool.DefaultTools() in), and the two deferred
	// access tools norma auto-adds.
	seen := map[string]bool{}
	for _, t := range graphTools {
		seen[t.Name()] = true
	}
	for _, t := range tool.DefaultTools() {
		seen[t.Name()] = true
	}
	seen[tool.SearchExtraToolsName] = true
	seen[tool.ExecuteExtraToolName] = true
	seen["Skill"] = true // norma adds the Skill tool when skills are attached

	// skillServers: servers named by any visible skill's mcps frontmatter —
	// the skill-gated attachment path.
	skillServers := map[string]bool{}
	if a.skills != nil {
		for _, s := range a.skills.List() {
			for _, srv := range s.MCPs {
				skillServers[srv] = true
			}
		}
	}
	// lockedByServer collects locked tool names per server so the skillTools
	// map below can attach them to the skills that gate them.
	lockedByServer := map[string][]string{}

	for _, spec := range a.pack.Tools {
		switch spec.Kind {
		case "cli":
			if !roleMatches(spec.Roles, a.role.Key) {
				continue
			}
			name, err := claimName(&spec, seen)
			if err != nil {
				return nil, err
			}
			t := cliTool(spec, a.policy, a.workDir, a.logf)
			st.tools = append(st.tools, t)
			if spec.Deferred {
				st.deferred = append(st.deferred, name)
			}
			// A non-deferred cli tool is eager even without a role.Tools
			// entry (Roles scoping is the binding); locked is an MCP-only
			// class — no skill maps cli tools, so "locked" cli could never
			// be unlocked.
		case "mcp":
			if err := a.assembleMCP(ctx, spec, seen, st, skillServers, lockedByServer); err != nil {
				return nil, err
			}
		default:
			a.log("pack tool %q (kind %s) skipped: only kinds cli and mcp are wired; kind %s has no handler", spec.Name, spec.Kind, spec.Kind)
		}
	}

	// User-level MCP servers (the global <DataDir>/mcp_servers.json
	// registry): role-scoped, eager, failure-tolerant (see
	// AssembleUserMCP in mcp.go).
	a.AssembleUserMCP(ctx, seen, st)

	// Attach locked names to their gating skills: a skill reveals + unlocks
	// the locked tools of exactly the servers its mcps names.
	if a.skills != nil {
		for _, s := range a.skills.List() {
			for _, srv := range s.MCPs {
				st.skillTools[s.Name] = append(st.skillTools[s.Name], lockedByServer[srv]...)
			}
		}
	}
	// Seed the unlock set with the deferred (globally callable) names — the
	// locked names stay out until a skill invoke adds them. Constructed
	// explicitly ALWAYS: nil here would make norma unlock every deferred
	// tool, defeating skill gating.
	if len(st.deferred) > 0 {
		st.unlock = tool.NewUnlockSet(st.deferred...)
	}
	return st, nil
}

// assembleMCP resolves one kind:mcp spec into the assembly. Visibility is
// the pack scoping (spec.Roles or a role.Tools entry); attachment additionally
// requires the server to be reachable for this role — directly bound (a
// role.Tools entry names the tool) or skill-gated (a visible skill names the
// server). Connection happens here, lazily: assembly is the first reference.
func (a *SessionAssembler) assembleMCP(ctx context.Context, spec pack.ToolSpec, seen map[string]bool, st *SessionTools, skillServers map[string]bool, lockedByServer map[string][]string) error {
	if !contains(spec.Roles, a.role.Key) && !contains(a.role.Tools, spec.Name) {
		return nil // not scoped to this role at all
	}
	attached := contains(a.role.Tools, spec.Name) || skillServers[spec.MCPServer]
	if !attached {
		// Scoped by Roles but attached nowhere: the tool can never surface
		// in this role's tool list.
		a.log("pack tool %q (kind mcp, server %q) skipped: server is neither bound by role %q tool lists nor named by a visible skill's mcps",
			spec.Name, spec.MCPServer, a.role.Key)
		return nil
	}
	if a.pool == nil {
		a.log("pack tool %q (kind mcp, server %q) skipped: no mcp.json servers declared", spec.Name, spec.MCPServer)
		return nil
	}
	remote, err := a.pool.Resolve(ctx, spec.MCPServer, spec.MCPTool)
	if err != nil {
		// ARTEX semantics: a broken server never fails the run; the pool
		// already journalled the warning. The role assembles without it.
		a.log("pack tool %q (kind mcp) skipped: %v", spec.Name, err)
		return nil
	}
	name, err := claimName(&spec, seen)
	if err != nil {
		return err
	}
	st.tools = append(st.tools, mcpTool(spec, remote, a.policy))
	switch {
	case spec.Deferred:
		st.deferred = append(st.deferred, name)
	case contains(a.role.Tools, spec.Name):
		// directly bound: eager, nothing to record
	default:
		// skill-gated only: advertised but locked
		st.locked = append(st.locked, name)
		lockedByServer[spec.MCPServer] = append(lockedByServer[spec.MCPServer], name)
	}
	return nil
}

// claimName reserves spec.Name in the collision namespace. A duplicate is an
// assembly error naming both claims — silent shadowing is the bug class this
// rule exists to prevent (two pack tools with one name, or a pack tool
// colliding with a graph tool / norma built-in).
func claimName(spec *pack.ToolSpec, seen map[string]bool) (string, error) {
	if seen[spec.Name] {
		return "", fmt.Errorf("loop: tool name collision: pack tool %q (kind %s) resolves to a name already assembled by another tool (graph tool, norma built-in, or earlier pack tool) — rename one of them", spec.Name, spec.Kind)
	}
	seen[spec.Name] = true
	return spec.Name, nil
}

// mcpTool wraps one pack ToolSpec (kind:mcp) — backed by a pool-resolved
// remote CoreTool — as a norma CoreTool named spec.Name. The schema is the
// spec's override or the remote tool's own; permissions route through the
// run's guard policy exactly like cliTool; Call delegates to the remote
// client (truncation and error wrapping stay with the transport adapter).
func mcpTool(spec pack.ToolSpec, remote tool.CoreTool, policy *guardPolicy) tool.CoreTool {
	schema := spec.Schema
	if schema == nil {
		schema = remote.InputSchema()
	}
	readOnly := spec.ReadOnly != nil && *spec.ReadOnly
	description := spec.Description
	if description == "" {
		description = remote.Description()
	}
	return tool.Build(tool.Spec{
		Name:        spec.Name,
		Description: description,
		Prompt:      description,
		Schema:      schema,
		ReadOnly:    func(json.RawMessage) bool { return readOnly },
		Permissions: func(ctx context.Context, in json.RawMessage, _ permission.Context) permission.Decision {
			return policy.decide(ctx, spec.Name, in)
		},
		Run: func(ctx context.Context, in json.RawMessage, tc *tool.ToolContext) (tool.Result, error) {
			return remote.Call(ctx, in, tc)
		},
	})
}

// SeedUnlockFromHistory replays persisted Skill tool_use rows and re-unlocks
// the invoked skills' MCP tools. Used by the chat path on each fresh turn:
// every turn is a new session with a fresh UnlockSet, so the skills a prior
// turn invoked must unlock again from the transcript. rows are the task's
// activity rows (Tool == "Skill", Detail == the tool_use input JSON);
// unknown skill names and unparseable rows are skipped.
func (st *SessionTools) SeedUnlockFromHistory(rows []store.ActivityRow) {
	if st == nil || st.unlock == nil {
		return
	}
	for _, r := range rows {
		if r.Kind != EventToolUse || r.Tool != "Skill" {
			continue
		}
		var in struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal([]byte(r.Detail), &in); err != nil || in.Name == "" {
			continue
		}
		if names := st.skillTools[in.Name]; len(names) > 0 {
			st.unlock.Add(names...)
		}
	}
}
