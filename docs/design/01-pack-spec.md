# Pack Spec: author's guide (apiVersion `artex-anything.dev/v1alpha1`)

A domain pack is a **directory bundle**. Layout (reserved names; unknown files are ignored, Helm-style). Why packs exist and the gate they must pass: [../positioning.md](../positioning.md) §2.4; whether your domain fits the engine at all: [../fit-guide.md](../fit-guide.md); generation workflow: [../guides/wizard.md](../guides/wizard.md).

```
my-pack/
├── pack.yaml          # manifest — the only required file
├── values.yaml        # optional non-secret runtime defaults (Helm-style split)
├── prompts/           # role prompt templates, Go text/template + {{var}} vars
│   ├── planner.md
│   ├── worker.md
│   └── main.md
├── policies/          # judge policy bodies (prose; envelope is engine-owned)
│   └── tool-judge.md
├── skills/            # agentskills.io SKILL.md packs; dir name = skill name
│   └── repo-conventions/SKILL.md
├── mcp.json           # optional; Claude Code .mcp.json-compatible server map
└── examples/          # ignored by the engine; golden-task fixtures live here
```

## pack.yaml reference

```yaml
# --- identity ------------------------------------------------------------
apiVersion: artex-anything.dev/v1alpha1   # required; schema ladder
$schema: https://artex-anything.dev/schemas/2026-11-26/pack.schema.json
name: software-dev                        # required; kebab-case ^[a-z][a-z0-9-]*$
version: 0.1.0                            # required; SemVer (pack content)
requires:
  engine: ">=0.1 <1.0"                    # Terraform-style constraint
description: Autonomous software development pack
license: Apache-2.0                       # SPDX
keywords: [coding, refactoring]
author: { name: ..., email: ..., url: ... }

# --- domain model ---------------------------------------------------------
domain:
  entities:            # ground-truth side-graph ("asset graph" analogue)
    - name: file
      label: Source file
      dedupKey: [repo, path]        # payload field paths → generated partial unique index
      parents: [repo]
      description: A file in a target repository
    - name: symbol
      dedupKey: [file, qualname]
      parents: [file]
    - name: test
      dedupKey: [file, name]
      parents: [file]
    - name: defect
      softIdentity: true            # advisory dedup; no unique index
      parents: [symbol]
  nodes:
    payloadSchemas:                  # JSON Schema per fixed kind
      finding:
        type: object
        required: [title]
        properties:
          title: {type: string}
          artifact: {type: string, description: path to diff/patch}
    stateExtensions:                 # extra states beyond engine-reserved machines
      finding: [hypothesized, fixed, false-cause]
    goalTemplate:
      prover: tests                  # default prover for goals
      autoProve: true                # engine verifies on evidence link
      fields:
        - {name: criteria, type: string, required: true}
  edges:
    extraRelations: [implements]     # reserved: spawns derived_from yields proves covers

# --- agents ---------------------------------------------------------------
roles:
  - key: planner                    # reserved keys: planner worker main
    kind: planner
    prompt: prompts/planner.md      # path, relative to pack root
    tools: [graph_overview, set_goals, add_intent, prove_goal, list_facts, run_tests]
    maxTurns: 40
    phases:
      - {name: triage, tools: [graph_overview, list_facts, node_detail, run_tests]}
  - key: worker
    kind: worker
    prompt: prompts/worker.md
    tools: [edit_file, run_tests, run_build, record_fact, insert_entities]
    model: cheaper-worker-model     # optional: route this role's LLM calls (worker role honored today)
  - key: main
    kind: main
    prompt: prompts/main.md

# --- tools ------------------------------------------------------------------
tools:
  - name: edit_file                 # verified mutation tool (first-class slot)
    kind: inprocess                 # handler from pack Go, engine builtin, or wrapper
    builtin: verified-edit
    feedback: syntax-check          # post-edit verification formatter id
    roles: [worker]
  - name: run_tests
    kind: cli
    command: [go, test, "-json", ./...]
    outputFormat: go-test-json      # structured parse → prover-grade result
    roles: [worker]
  - name: repo_search
    kind: mcp
    mcpServer: repo-index           # server must exist in mcp.json
    mcpTool: search
    roles: [worker, planner]
    deferred: true                  # advertise the name, withhold the schema (see below)
  - name: run_tests                 # override existing engine tool prose
    kind: override
    description: Run the test suite; returns structured pass/fail per test.
    defaults: {timeout_sec: 300}

# --- provers ----------------------------------------------------------------
provers:
  - name: build                     # template: command
    kind: command
    command: [go, build, ./...]
    passWhen: exitZero
    cost: cheap
  - name: tests                     # template: test-parser
    kind: test-parser
    command: [go, test, "-json", ./...]
    format: go-test-json            # | junit | jest
    baseline: true                  # run before change; verdict includes diff
    cost: expensive
  - name: readability               # template: judge (fuzzy goals)
    kind: judge
    rubric: policies/readability-rubric.md
    model: {}                       # optional per-prover LLM profile:
                                    #   model: <id>            advisory model id
                                    #   max_tokens: <int>      response cap (default 16384; thinking-forcing
                                    #                          providers spend it on the reasoning block)
    cost: expensive
  - name: human-signoff
    kind: manual
    approvers: [main]               # routed to HITL approval queue

# --- enrichment (async, non-AI entity completion) ----------------------------
enrichment:
  - name: symbol-index
    entityTypes: [file]
    cooldownSeconds: 300
    command: [tools/symindex, "{{entity.payload.path}}"]   # JSON out merges into payload
  - name: ci-status
    entityTypes: [commit]
    builtin: github-ci              # engine builtin jobs

# --- metrics (planner acceptance evidence + overview) -------------------------
metrics:
  - {name: coverage, builtin: true}             # engine builtin: scope⋈fact-anchors
  - {name: tests_passing, fromProver: tests}    # derived from prover verdicts

# --- guard -------------------------------------------------------------------
guard:
  enabledTools: [Bash, Edit, Write, edit_file, run_tests]
  rules:
    - {action: deny,  match: {tool: Bash, input: "rm -rf /"}, reason: destructive}
    - {action: deny,  match: {tool: Bash, input: "git push --force"}, reason: history rewrite}
    - {action: ask,   match: {tool: Bash, input: "git push"}, reason: external effect}
  judgePolicy: policies/tool-judge.md   # policy body; envelope engine-owned

# --- engine tuning (defaults shown = ARTEX values) ------------------------------
tuning:
  debounceMs: 800
  heartbeatSeconds: 600
  frontierTopN: 20
  workers: 3
  coldRounds: 6          # digest debounce (R)
  coldMinGroup: 2        # digest min group size (K)
  plannerWakePolicy: fixed   # | adaptive — skip heartbeat planner wakes mid-intent
  budgetTokens: 0            # 0 = unlimited; run token cap (see "Cost governance" below)
  overviewCaps: {openIntents: 30, recentDone: 12, facts: 20, findings: 10, digests: 15}

# --- configuration & secrets --------------------------------------------------
variables:
  - {name: GITHUB_TOKEN, secret: true, required: true}   # env-only resolution
  - {name: TEST_TIMEOUT, default: "300", required: false} # may live in values.yaml
```

### Engine tuning

All `tuning` fields are optional; zero/empty means "engine default" (the values shown above). Beyond the numeric constants, `plannerWakePolicy` selects how the planner heartbeat behaves:

- `fixed` (default, behavior-preserving): every heartbeat tick wakes the planner, whether or not anything is running.
- `adaptive`: a heartbeat tick that lands while at least one worker holds a claimed (running) intent is **skipped** — the engine does not build a planner session for it (no LLM tokens, no round activity row, no round-budget spend). Edge-triggered wakes are never suppressed: intent done-events and human hints always wake the planner. When *nothing* is running, heartbeat ticks fire exactly as under `fixed` — which is precisely the condition the planner's stall hard floor (STALLED → must emit an intent) guards, so the anti-stall safety net is preserved by construction. Packs with long-running intents (minutes per intent) should pair `adaptive` with a shorter `heartbeatSeconds`; the heartbeat remains the fallback that keeps the graph moving whenever the frontier is truly empty.

## Cost governance

Two fields make campaign cost honest and governable:

**`roles[].model`** routes a role's LLM calls to a named model. The engine honors it for the **worker** role today (workers are the bulk of campaign output-token spend); planner, main, and judge calls keep the host model. Because `llm.CompletionRequest` carries no model field, routing dispatches worker calls to a per-model provider instance (`loop.RoleRouter`, built by the manager when an override resolves). Precedence: the **pack value wins** when set; the `ARTEX_WORKER_MODEL` environment variable applies next (deployments can reroute packs that declare no model without editing them); the host default model last. Usage rows attribute each call to the model that actually served it (worker rows name the worker model); when a provider genuinely reports no input count, the row carries `input_tokens_reported: false` — input UNKNOWN, not free.

**`tuning.budgetTokens`** caps a run's cumulative spend: summed over usage rows' reported output + reported input (cache-read is a subset of input on every provider format and is not added again; calls with unreported input contribute output only). `0` = unlimited. On exhaustion the run degrades gracefully instead of dying mid-write:

1. workers stop claiming new intents (a running intent finishes and settles naturally);
2. the planner gets exactly one **prove-or-wrap-up** round — its wake message carries a `BUDGET EXHAUSTED — no new intents` line and the stall hard floor (STALLED → must dispatch) is suspended for that round. This line is prompt-level enforcement: `add_intent` is a graph tool the engine does not selectively block, so a disobedient planner can still waste one round, never more;
3. once nothing is running, the task settles with terminal reason **`budget_exhausted`** (status `stopped`) and a journal row stating spent vs limit. Proving is still allowed — spending on verification is the point, so an already-provable goal settles `goal_met` even under an exhausted budget.

## Prompt templates

- Go `text/template` with `{{var}}`-style payload vars; **`missingkey=error`** — an undeclared variable is a *load-time* validation error, not a silent runtime fallback (improvement over ARTEX, which falls back to the default template on error; we keep the fallback for runtime resilience but warn loudly).
- Engine-provided vars, always available: `{{.Now}}`, `{{.Task}}` (id/goal/description), `{{.Pack}}` (name/version), `{{.ArtifactsDir}}`, `{{.Role}}`.
- `${ENV_VAR}` is **reserved for environment expansion** in tool commands and MCP config — never interpolated into prompts. Two namespaces, deliberately separated (Claude Code convention).
- Resolution order (ARTEX mechanism, ported): DB override (if the host runs the DB-backed catalog) → pack file → engine default → raw fallback. Prompts are versioned wherever stored.

## MCP servers (`mcp.json`)

A **separate sibling file** — `pack.schema.json` covers only pack.yaml and
carries no MCP keys. Format is Claude Code `.mcp.json`-compatible:

```json
{
  "mcpServers": {
    "repo-index": {"command": "./bin/indexer", "args": ["--port", "9"], "env": {"IDX_TOKEN": "t"}},
    "web-search": {"url": "https://mcp.example.com/mcp", "headers": {"Authorization": "Bearer …"}},
    "legacy-sse": {"url": "https://old.example.com/sse", "type": "sse", "insecure": false}
  }
}
```

- **Transports** — `stdio` | `http` | `sse`, inferred from shape when
  absent: `command` present ⇒ stdio, `url` present ⇒ http; an explicit
  `type` (or `transport`) key overrides (`sse` for servers speaking only the
  2024-11-05 legacy transport; `http` is Streamable HTTP, 2025-06-18).
- **`env` doubles as headers** for http/sse servers — one spec shape serves
  both (a bearer token is `{"Authorization": "Bearer …"}`). The explicit
  `headers` key is accepted as the HTTP spelling and merges **over** `env`.
- **Exclusivity**: exactly one of `command`/`url` per server (a stdio server
  may not carry a url and vice versa). `insecure: true` skips TLS
  verification for self-signed remote endpoints.
- **Names** must match `^[A-Za-z][A-Za-z0-9_-]*$` — each name is embedded
  into `mcp__<name>__<tool>`, which must stay a valid tool identifier.
- **`enabled`** (default `true`): a disabled server stays declared (tool
  lists may reference it) but the engine never connects, and the server API
  refuses refresh with 409.
- **Load-time validation** (all failures are load errors naming the problem):
  malformed JSON (including **duplicate keys** — json otherwise silently
  keeps the last), missing transport shape, unknown transport, bad url
  (absolute http/https only), invalid names, and more than 64 servers per
  pack. An **absent** mcp.json is an empty map — packs predating MCP load
  unchanged.
- The packfest pass cross-references: a `tools[]` entry of `kind: mcp`
  whose `mcpServer` is not declared here is a validation error.
- `${ENV_VAR}` expansion is reserved for command args and header values at
  runtime (same namespace as CLI tool commands — never prompts). Only the
  `${VAR}` form expands (bare `$VAR` never does); an unset variable fails
  the connect with a named error —
  `environment variable X not set (referenced in mcp server "name" url)` —
  and the pool's warn-once semantics cache it. Files always store the
  raw template; the expanded value never persists anywhere.

### User-level MCP servers (`<DataDir>/mcp_servers.json`)

Beyond pack-scoped mcp.json, users configure servers that apply across ALL
packs in the data directory's registry file — same envelope, one extra
per-server field:

```json
{
  "mcpServers": {
    "acme.web-search-sse": {
      "url": "https://mcp.acme.example/web-search/sse?Authorization=${SEARCH_API_KEY}"
    },
    "scoped": {"command": "npx", "args": ["-y", "srv"], "roles": ["worker"]}
  }
}
```

- **`roles`** scopes the server to a role subset (absent/empty = all
  roles). Pack mcp.json rows may also carry it (additive), but only the
  user registry makes per-role scoping meaningful across packs.
- **Names** allow dots (`^[A-Za-z][A-Za-z0-9_.-]*$`) — Claude-Code-style
  names (`acme.web-search-sse`) are the motivating case. Dots are sanitized
  to `_` in the derived session tool name (`mcp__z_ai-web-search-sse__tool`)
  because provider tool-name rules forbid them; the registry name itself is
  unchanged everywhere else.
- **Merge**: at engine-run/chat-turn pool build, the registry merges UNDER
  the pack's mcp.json — on a name conflict the PACK server wins (pack
  authors explicitly declared it) and one warning names the dropped user
  row. The registry is re-read per run/turn, so CRUD edits apply without a
  restart. User servers attach EAGERLY to every role they are scoped to
  (no pack tool spec needed), routed through the run's guard policy.
- **Secrets**: values are `${VAR}` templates expanded from the serve
  process environment at connect time only — never at load/save/registry
  read time. The CRUD API (see 03-server-api.md §MCP user registry) stores
  and returns templates verbatim. There is deliberately no raw-secret
  detection on write: the documented contract is "reference secrets as
  `${VAR}`".
- Same validation taxonomy as mcp.json (name regex minus dots, transport
  inference + enum, command xor url, env/headers merge, duplicate-key
  rejection, 64-server cap), atomic whole-file persistence
  (write-temp-rename), and a broken registry degrades to "no user servers"
  with a warning — never a failed run.

### Role visibility & attachment (`kind: mcp`)

A `kind: mcp` tool reaches a role's session only when **both** dimensions
line up (engine/loop assembly, decision CP3-C):

- **Visibility** (pack scoping): the tool's `roles:` list names the role,
  **or** that role's `tools:` list names the tool. If neither matches, the
  tool is not scoped to the role at all and is silently absent.
- **Attachment** (server wiring): the server must be *attached* for the
  role — directly bound (a `role.Tools` entry names the tool) or
  skill-gated (a visible skill's `mcps:` frontmatter names the server).

**Roles-only scoping with no attachment is skipped by design** — the engine
journals a warning naming the tool, the role, and the server, and assembles
without it. Rationale: an mcp tool whose server no role ever binds could
never appear in the session's tool list anyway; a loud skip beats a silent
phantom binding.

The resulting disclosure classes for a `kind: mcp` tool:

| Binding | `deferred: true` | Effect |
|---|---|---|
| `role.Tools` entry | no | eager — schema advertised, directly callable |
| `role.Tools` entry | yes | deferred — name advertised, schema withheld (see below) |
| skill `mcps:` only | no/yes | **locked** — name advertised, schema withheld, not callable until the skill is invoked |

A non-deferred `kind: cli` tool is eager with `roles:` scoping alone —
`locked` is an MCP-only class, because only a skill's `mcps:` can unlock a
server and cli tools have no server.

### Deferred tools (advertised vs unlocked)

`deferred: true` on a `cli` or `mcp` tool changes disclosure, not
permission: the schema is withheld from the model's tool list while the
**name** is advertised in a deferred-tools block appended as the last
system-prompt segment. The model can discover the tool (names only) and
call it through the harness's extra-tool execution path; the session's
`UnlockSet` gates which advertised tools are actually callable.

The `UnlockSet` is always constructed explicitly during assembly. A nil set
combined with advertised names would auto-unlock everything in the harness,
silently defeating skill gating — so "advertised" and "unlocked" are
independent states, and `deferred` tools are seeded unlocked while locked
(skill-gated) tools stay out until their skill fires.

### Skills (`skills/`)

- Directory of [agentskills.io](https://agentskills.io) `SKILL.md` packs;
  the directory name is the skill name and must match the frontmatter.
- Frontmatter `mcps:` lists MCP server names (from `mcp.json`) the skill
  gates. Servers named there are attached to every role that can see the
  skill, and their tools assemble in the `locked` class: advertised by
  name, schema withheld, not callable until the skill is invoked — which
  reveals them in a follow-up block and adds them to the session's
  `UnlockSet`. This is the lazy-load pattern: a pack can ship a server's
  whole tool surface without paying its schema tokens until a skill call
  asks for it.
- Chat (fresh session per turn) replays persisted `Skill` tool_use rows
  from the transcript so skills invoked on prior turns re-unlock their
  tools for the new session.

## Variables & secrets
- `secret: true` variables resolve **only from the environment** at runtime; they are never defaulted, never logged, never persisted by the loader.
- Non-secret values live in `values.yaml` or the host's task config; `pack.yaml` declares the schema, values instantiate it (Helm split).
- Loader validation: every `{{var}}` used in prompts/commands must be either engine-provided or declared in `variables` — otherwise the pack fails to load.

## Validation (two passes)

1. **Structural** — `pack.schema.json` (date-stamped `$schema` URL, SchemaStore-compatible: IDE squiggles + CI via `check-jsonschema`).
2. **Semantic** (`packfest` loader pass) — the Claude Code checklist adapted: referenced paths exist (`prompt:`, `rubric:`, `judgePolicy:`, skills); skill name matches directory; `mcpServer`/`mcpTool`/`override` targets resolve; `dedupKey` field names exist in the entity's payload schema or engine common fields; `{{var}}` closure check; no duplicate tool names across kinds; `autoProve: true` requires the named prover to exist; constraint: `softIdentity` entities cannot appear in `coverage` denominators unless a match rule is declared.

## Versioning & compatibility

- `apiVersion` is the format contract; alpha (v1alpha1) may break freely, beta preserves forward compat, GA removal follows the K8s deprecation window (≥2 minor engine releases with warnings).
- `requires.engine` uses Terraform-style constraint strings (`>=0.1 <1.0`, `~>`).
- The loader converts older `apiVersion`s forward after decode, then applies defaults, then validates (K8s pipeline: default → convert → validate).
