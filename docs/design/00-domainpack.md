# Design: The DomainPack Interface

Phase 1 deliverable. This doc defines what a domain pack is, what the engine owns vs what the pack owns, and the decision record behind every choice. Evidence basis: (1) ARTEX variability-surface inventory (code survey, Nov 2026), (2) norma v0.4.3 verified API reference, (3) pack-format precedent research (Claude Code plugins, Helm, K8s CRDs, MCP server.json), (4) dev-domain requirements derived against SWE-agent/OpenHands/Aider literature.

Context: where packs sit in the project's positioning and the acceptance gate they must pass — [../positioning.md](../positioning.md) (§2.4), the practical fit criteria in [../fit-guide.md](../fit-guide.md), and the author's workflow in [../guides/wizard.md](../guides/wizard.md).

## 1. Design principles

Inherited from ARTEX, each verified in code:

1. **Agents are ephemeral; the blackboard is eternal.** Every planner wake is a fresh session; state lives in the graph + todolist, rebuilt from the DB. Consequence: the pack describes *state and doctrine*, never conversation.
2. **Termination is evidence-based, not self-reported.** ARTEX's `prove_goal(evidence_id)` links a fact/finding to a goal. In ARTEX the "prover" is implicitly the planner LLM (quantitative acceptance lives only in prompt prose — `agent/planner.go:315`). We formalize it: the **Prover is a pluggable interface**, and the LLM-assert path is just one builtin implementation.
3. **Schema-as-data.** The engine hardcodes nothing per domain. Node payload shapes, entity dedup keys, tool prose, prompts, judge policies are pack files.
4. **Interface quality > model choice.** SWE-agent's ACI research (+7.7pt from a single well-designed edit tool) and ARTEX's own tool-surface governance both say the pack's *tool declarations* are the highest-leverage content. The interface gives them first-class status.

## 2. The pack model

```
Engine (generic, Go)                      Domain Pack (declarative + optional Go)
┌────────────────────────────┐            ┌──────────────────────────────┐
│ norma harness              │            │ pack.yaml     (manifest)     │
│ planner/worker loop        │            │ values.yaml   (runtime cfg)  │
│ frontier + todolist        │  loads     │ prompts/<role>.md            │
│ cold-graph digests         │◄───────────│ policies/<name>.md (judges)  │
│ trace memory + activity    │            │ skills/<name>/SKILL.md       │
│ evidence store (CAS blobs) │            │ mcp.json      (servers)      │
│ intercept gate + audit     │            │ entities/nodes/tools/        │
│ LLM pool + usage ledger    │            │   provers/enrichment/        │
│ coverage + metric feeds    │            │   guard/tuning  (in yaml)    │
│ enrichment worker pool     │            │ optional Go: ToolProvider,   │
└────────────────────────────┘            │ EnrichJob, Sink implementations│
                                          └──────────────────────────────┘
```

A pack with no Go code must be fully loadable: provers come from **builtin templates** (command, test-parser, judge, manual, scheduled) parameterized in YAML; tools come from MCP servers, CLI wrappers, or prose-overrides of engine tools.

## 3. Runtime interfaces (Go side)

```go
// DomainPack is what a loaded pack contributes to the engine at assembly time.
type DomainPack interface {
    Manifest() pack.Pack                  // parsed+validated pack.yaml
    Provers() []Prover                    // goal verification
    Tools(ctx context.Context) ([]tool.CoreTool, error) // in-process pack tools (kind: inprocess)
    Enrichment() []EnrichJob              // async non-AI entity completion jobs
    Metrics() []MetricFeed                // named metrics surfaced to overview + planner
    Sinks() []Sink                        // optional extra write-back sinks (issue trackers, CRMs)
}
```

### Prover — the most important interface

```go
type Prover interface {
    Spec() pack.ProverSpec
    Verify(ctx context.Context, req VerifyRequest) (Verdict, error)
}

type VerifyRequest struct {
    TaskID       int64
    Goal         Node       // goal node incl. payload (acceptance criteria)
    Evidence     []Node     // fact/finding nodes linked via `proves`
    ArtifactsDir string     // where the prover may spill artifacts
}

type Verdict struct {
    Result    VerdictResult // "pass" | "fail" | "error" | "inconclusive"
    Score     *float64      // partial credit (judge provers); nil = binary
    Items     []ItemVerdict // per-test / per-criterion: {Name, Pass, Detail}
    Artifacts []ArtifactRef // {Path, SHA256, Kind: diff|log|report} → evidence store
    Summary   string        // one-paragraph, planner-readable
    Metrics   map[string]float64 // e.g. coverage_pct measured by this run
}
```

Why typed and not just exit codes (dev-domain requirement #2): test-parser provers must emit per-test pass/fail lists for baseline diffing (fail-to-pass / pass-to-pass, SWE-bench semantics); judge provers need scores so coverage-style progress signals work; artifacts flow through the content-addressed evidence store exactly as pentest findings bind traffic snapshots.

**Goal schema (pack-declared, engine-enforced):**

```yaml
# in pack.yaml → domain.nodes.goalTemplate
goalTemplate:
  fields:            # pack-specific payload fields agents fill at set_goals
    - {name: criteria, type: string, required: true}
    - {name: quant, type: object}     # quantitative acceptance, e.g. {coverage_pct: 90}
  prover: tests       # default prover name for goals of this pack
  autoProve: true     # engine runs the prover on evidence link; LLM assert path if false
```

Flow: `prove_goal(goal_id, evidence_id)` → engine links `evidence --proves--> goal` → if the goal has a prover and `autoProve`, engine runs `Verify` and sets goal state from the verdict (pass→met, fail→open with verdict fact written back) → when all goals met, task completes (ARTEX `tools.go:1187` semantics). `autoProve: false` reproduces ARTEX behavior exactly (LLM asserts, planner prose enforces quantitative checks).

### MetricFeed — the planner's acceptance evidence

ARTEX's planner prompt cites `coverage.pct` / `findings_total` as prove-blockers (`planner.go:316`) and `graph_overview` hardcodes those keys. Generalized: the overview renders a `metrics:` map from registered feeds; coverage ships as the builtin feed (denominator = scoped entities, numerator = entities anchored to a fact — the ARTEX formula survives both domains unchanged, dev requirement #7); packs add feeds (e.g. `tests_passing`, `open_findings`). Quantitative goal criteria reference metric names; the engine *can now check them in code* where ARTEX checked them in prose.

### EnrichJob — async entity completion

ARTEX's `enrich.Engine` (DNS/HTTP probes, per-entity cooldown, worker pool) is generic machinery; the jobs are pentest. Interface:

```go
type EnrichJob interface {
    Spec() pack.EnrichJobSpec  // {name, entityTypes, cooldownSeconds, cost}
    Run(ctx context.Context, ent EntityRef, sink EnrichSink) error
}
```

Devs: tree-sitter symbol extraction, git blame, CI status. Pentest: DNS resolution, HTTP probing. YAML-only packs can declare `command` jobs (a CLI invocation whose JSON output merges into the entity payload).

### Sink — generalized finding dual-write

ARTEX `report_finding` dual-writes the graph node + a standalone findings table. Generalized: packs register sinks (`Sink.Record(ctx, RecordInput, artifactRefs) error`). Dev sinks: issue tracker, PR creator, changeset log. Engine always writes the graph node; sinks are additive.

## 4. Declarative surface (pack.yaml side)

Go types: [`pack/pack.go`](../../pack/pack.go). JSON Schema: [`schema/pack.schema.json`](../../schema/pack.schema.json). Author's guide: [01-pack-spec.md](01-pack-spec.md).

Key shapes:

- **Entities** (`domain.entities[]`): `{name, label, dedupKey: [payload fields], softIdentity: bool, parents: [types]}`. Engine materializes one polymorphic `entities` table and **generates a partial unique index per type** from `dedupKey` — the exact mechanism ARTEX uses (7 hand-written partial unique indexes in `db/schema.sql:83-91`), now pack-declared. `softIdentity: true` (marketing audience segments; dev defect instances) → no unique index, advisory dedup via match query (dev requirement #5).
- **Node kinds are a fixed six**: `goal, intent, fact, finding, hint, digest`. Packs declare **payload schemas** per kind and **state extensions** (extra states beyond the engine-reserved machines). Rationale: ARTEX's intent state machine (`open→running→done|blocked|exhausted|stopped`) maps verbatim onto dev ("exhausted" = "this fix didn't work, try another"); adding a *kind* is schema churn across CHECK constraints, digests, cold-graph, and every tool — adding a *state* is a value. Every researched domain (pentest, dev, marketing) fits the six (dev requirement #10).
- **Edge relations**: five reserved (`spawns, derived_from, yields, proves, covers`) + pack extras. `covers` stays engine-reserved (digest membership).
- **Roles**: pack-declared; `planner`/`worker`/`main` keys carry engine semantics (frontier claiming, single-mandate prompts, HITL chat); custom roles are free. Each role binds: prompt path, tools, **per-phase bindings** (plan-phase = read-only tools, mechanically enforced — dev requirement #4's plan-mode finding), budgets, LLM profile, wrapup prompt.
- **Tools** (`tools[]`): `kind: mcp | cli | inprocess | override`. `override` targets an engine tool by name with description/schema/defaults prose (ARTEX `DecorateTool` semantics). One slot is special: **verified mutation tool** (`feedback:` formatter) — dev's `edit_file` with post-edit syntax check (+7.7pt ACI), pentest's structured probe. Engine cannot invent these; packs must (dev requirement #4).
- **Provers** (`provers[]`): builtin templates parameterized in YAML (see spec doc), or a Go `Prover` for `kind: custom`.
- **Guard** (`guard:`): rule seeds (`allow|ask|deny` × tool × pattern) + judge policy body path (prose). The judge envelope (input trust boundary, output contract) is engine-owned; the policy body is pack doctrine. **Deliberate deviation from ARTEX:** the verdict contract becomes locale-neutral strict JSON `{decision, comment}` — ARTEX's `ParseVerdict` hard-parses a 3-section Chinese comment shape, which is policy coupling we don't carry forward.
- **Tuning** (`tuning:`): every engine constant ARTEX hardcodes becomes profile config, with ARTEX values as defaults: `debounceMs: 800`, `heartbeatSeconds: 600`, `frontierTopN: 20`, `workers: 3`, `coldRounds: 6`, `coldMinGroup: 2`, overview caps, trace caps. (Inventory: ARTEX `engine.go:390`, `tasks.go:83`, `manager.go:284`, `coldgraph.go:45`, `tools.go:411-503`.)

## 5. Decision record

| # | Decision | Choice | Evidence |
|---|---|---|---|
| D1 | Language / SDK | Go, pin `github.com/Autumn-27/norma v0.4.3` | norma is the proven harness; v0.4.3→main drift is additive-only (verified against tarball, commit 09c5cab) |
| D2 | Pack format | Chart-style directory bundle, reserved names, unknown files ignored | Claude Code plugins & Helm charts both directory bundles; prompts/judge policies are long-form text unfit for inline YAML |
| D3 | Versioning | Three axes: `apiVersion` (schema, v1alpha1 ladder), `version` (pack, SemVer), `requires.engine` (constraint string) | Helm's chart version ≠ apiVersion ≠ kubeVersion; K8s deprecation policy; Terraform constraint syntax |
| D4 | Validation | Date-stamped `$schema` JSON Schema + semantic loader pass | kubeconform / values.schema.json / MCP server.json precedent; free IDE+CI support |
| D5 | Template syntax | `{{var}}` for prompt params; `${ENV_VAR}` reserved for env expansion | Langfuse & promptfoo conventions; two cleanly separated namespaces |
| D6 | Secrets | `variables[] {name, required, secret}`; secret vars env-only, never defaulted | MCP server.json `isSecret`; Raycast preferences; Helm manifest/values split |
| D7 | Node kinds | Fixed six, payload schemas + state extensions pack-declared | Dev/pentest/marketing all map onto six; kind-adding is schema churn (ARTEX CHECK constraints ×6 tables) |
| D8 | Prover | Interface with typed Verdict + builtin YAML templates; `autoProve` flag | ARTEX prover is implicit LLM-assert; ADAS/AFlow lesson: generation/verification needs a measurable oracle; dev needs per-test structure & baselines |
| D9 | Entities | Pack-declared types → generated partial unique indexes; `softIdentity` escape hatch | ARTEX dedup is pure SQL; marketing segments & defect instances lack hard keys |
| D10 | Coverage | Builtin MetricFeed, ARTEX formula unchanged; optional prover-verified sub-count | Formula (scope⋈fact-anchors) survives dev unchanged; verified-vs-anchored distinction is dev-specific add |
| D11 | Tools | Engine graph tools auto-derived from kind vocabulary; pack tools 4 kinds; verified-mutation slot | ARTEX graph tools reduce to AddNode+Link (verified in inventory); SWE-agent ACI data |
| D12 | Guard | Envelope engine-owned; policy body pack prose; verdict contract simplified | ARTEX boundary+contract generic; DefaultJudgePrompt pentest; ParseVerdict policy coupling dropped |
| D13 | Evidence | Content-addressed store engine-owned; capture adapters pack-side (dev: command+diff; pentest: MITM) | ARTEX store is generic (sha256 snapshots, GC grace); MITM is pure pentest |
| D14 | Onboarding (future) | Pack-first, exemplar-grounded generation in Phase 4 | IaC-Eval 19% pass@1 unattended; ADAS/AFlow succeed only vs measurable reward; Skill Creator precedent |

## 6. Reserved vocabularies (engine-owned, packs may not redefine)

- Node kinds: `goal intent fact finding hint digest`
- Intent states: `open running paused done blocked exhausted stopped deleted` (packs may add states to other kinds)
- Edge rels: `spawns derived_from yields proves covers`
- Engine tool names: `graph_overview add_intent record_fact prove_goal set_goals node_detail get_worker_trace search_all_worker_traces list_worker_traces get_worker_output expand_digest kill_work steer_work`
- Role keys: `planner worker main`
- Entity type names: pack-namespaced; engine reserves none.

## 7. Open questions

1. ~~**Licensing**~~ **Resolved (2026-11-26; updated)**: the whole repository is published under **AGPL-3.0** (`LICENSE`). norma is Apache-2.0 (per repo). The engine (`engine/`, `pack/`, `wizard/`) remains **clean-room against ARTEX's documented semantics** (port map describes behavior, not copied code); `webui/` files copied from ARTEX's AGPL frontend are individually manifested in `webui/PROVENANCE.md`. If engine code is ever copied verbatim from ARTEX, update that manifest too.
2. **`scheduled` prover semantics**: external data sources (analytics APIs) resolve late — poll-as-fact vs webhook model. Defer to Phase 2 with the dev pack; marketing will need it.
3. **Multi-pack composition** (pack dependencies, `name@semver` refs): deferred — single-pack v1, marketplace later.
4. **Intent execution strategies** (fixed sub-pipelines à la Agentless alongside free agent loops): speculative; minimum viable version is a goal/intent payload hint, not an interface.
