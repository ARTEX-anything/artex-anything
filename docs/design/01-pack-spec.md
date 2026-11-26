# Pack Spec: author's guide (apiVersion `artex-anything.dev/v1alpha1`)

A domain pack is a **directory bundle**. Layout (reserved names; unknown files are ignored, Helm-style):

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

## Prompt templates

- Go `text/template` with `{{var}}`-style payload vars; **`missingkey=error`** — an undeclared variable is a *load-time* validation error, not a silent runtime fallback (improvement over ARTEX, which falls back to the default template on error; we keep the fallback for runtime resilience but warn loudly).
- Engine-provided vars, always available: `{{.Now}}`, `{{.Task}}` (id/goal/description), `{{.Pack}}` (name/version), `{{.ArtifactsDir}}`, `{{.Role}}`.
- `${ENV_VAR}` is **reserved for environment expansion** in tool commands and MCP config — never interpolated into prompts. Two namespaces, deliberately separated (Claude Code convention).
- Resolution order (ARTEX mechanism, ported): DB override (if the host runs the DB-backed catalog) → pack file → engine default → raw fallback. Prompts are versioned wherever stored.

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
