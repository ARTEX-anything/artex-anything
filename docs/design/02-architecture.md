# Architecture & Engine Port Map

How ARTEX's Go codebase maps onto ARTEX-anything's generic engine. Source of truth: the Nov 2026 variability-surface inventory (ARTEX code survey with file:line evidence) and the verified norma v0.4.3 API reference.

## Implemented layout (Phase 2)

The port map below was written pre-implementation; where Phase 2 actually landed, the code lives as follows (this section is the source of truth for file locations):

| Component | Location |
|---|---|
| Engine loop (planner loop, workers, drain, terminal taxonomy) | `engine/loop/` — package `loop`: `loop.go`, `planner.go`, `worker.go` |
| Core types (`Task`, `Node`, `Edge`, `Entity`, `DoneEvent`, `TerminalReason`) | `engine/types.go` (package `engine`) |
| LLM provider (Anthropic-format, env-configured) | `engine/provider.go` (`ProviderFromEnv`) |
| Graph tools (pack-derived planner/worker tools) | `engine/graphtools/` — `api.go`, `tools.go`, `overview.go` |
| Goal provers (builtin `command` + `test-parser` + `judge` — rubric-driven LLM verifier, Phase-4 prereq #1; `manual`/`scheduled`/`custom` remain stubs, registry) | `engine/provers/` |
| Persistence contract (`GraphStore`, `ActivityHit`, driver registration) | `engine/store/store.go` (package `store`) |
| SQLite store (modernc.org/sqlite, CGO-free; registers via `store.RegisterDriver` — callers blank-import `engine/store/sqlite` and call `store.Open`) | `engine/store/sqlite/` |
| Golden-task runner | `artex run -goal "..."` (absorbed the legacy `cmd/golden`; see `cmd/artex/run.go`) |
| Pack manifest types + Prover interface | `pack/` |

Note on placement: the loop cannot live in package `engine` itself — the frozen `store`/`graphtools` packages import `engine`, so the loop there would be an import cycle — hence `engine/loop`. Port-map rows whose target (`engine/catalog`, `engine/digest`, `engine/trace`, `engine/entities`, `engine/enrich`) has no directory above are **not yet implemented** (Phase 3+); their ARTEX disposition mapping still stands as design intent. `engine/guard` has since landed (the guard/approval gate; see [docs/positioning.md](../positioning.md) for which claims are code-backed vs planned).

## Module map

| ARTEX module | Disposition in ARTEX-anything | Notes |
|---|---|---|
| `norma` (SDK) | **Dependency**, pinned v0.4.3 | Domain-neutral already; host owns prompts |
| `server/engine.go` (planner loop, debounce, heartbeat, frontier claim, drain, terminal taxonomy) | **Port** → `engine/` | Constants → `TuningSpec`; trigger-event drain is already generic |
| `server/manager.go` (task lifecycle, notify channel) | **Port** → `engine/` | Task = goal + scope + exploration, all generic |
| `agent/planner.go` (wake prompt, todolist, hard-floor rule) | **Port** → `engine/planner` | Prompt body becomes pack template; wake structure stays |
| `agent/worker.go` (single mandate, write-back sinks, resume) | **Port** → `engine/worker` | Three sinks generalized: entities/facts/findings |
| `agent/coldgraph.go` + `compaction.go` + `tools_digest.go` | **Port** → `engine/digest` | R/K → TuningSpec; digest kind/`covers` rel reserved |
| `agent/tools.go` graph tools | **Rewrite** → `engine/graphtools` | Tools auto-derived from pack vocabulary; batch conventions + honest totals kept verbatim (windows-with-totals, `omitted_step_ids`) |
| `agent/toolcatalog.go` + `server/assembly.go` | **Port** → `engine/catalog` | `ToolSeed`/`DecorateTool`/`ToolResolve` seam is the pack injection point |
| `db/` exploration graph | **Port** with kinds parameterized | `AddNode/Link/ClaimIntent` already generic; CHECK constraints → generated from pack vocab; kind literals (≈40 sites) → constants from pack |
| `db/assets.go` + `task_scope.go` | **Rewrite** → `engine/entities` | Per-type `Upsert*` family → one payload-based upsert + generated partial unique indexes from `dedupKey`; coverage CTE → generated from scope-kind × entity-field mapping |
| `db/` activity + traces | **Port** → `engine/trace` | ILIKE search, drill-down, terminal-state-fused reads all generic |
| `evidence/` + `traffic/` | **Store ports; capture adapters split** | Content-addressed store + GC grace is generic; MITM proxy stays pentest-pack-side; dev adapter = command output + diff snapshots |
| `guard/` + `intercept/` | **Port** → `engine/guard` | Envelope + pending/decide/channel flow generic; `DefaultJudgePrompt` & `ParseVerdict` policy coupling dropped (locale-neutral JSON contract) |
| `llmpool/`, `llmrec/` | **Port** verbatim | Fully domain-neutral (circuit breakers, failover, usage lanes) |
| `mcphttp/` | **Port** verbatim | norma has no streamable-HTTP client; this fills the gap |
| `agent/prompt.go` render chain | **Port** | DB → pack → default fallback; `missingkey=error` kept |
| `agent/goals.go`, `retester.go`, `mainagent.go`, `sidequestion/`, `notify/` | **Port** with vocabulary parameterized | Retester's typed verdicts (`reproduced/fixed/inconclusive`) = a builtin judge prover |
| `enrich/` | **Port pool, drop jobs** → `engine/enrich` | Jobs become pack `EnrichJob`s (builtin or `command`) |
| `web/` (Next.js UI) | **Phase 3+** | Dashboard/tasks/graph/coverage views are domain-agnostic; finding/traffic views are pack-renderable |
| MITM CA pinning, ScopeSentry sync, pentest prompts/skills | **Stay in the pentest pack** (not built in v1) | The pentest pack is a future proof-of-equivalence, not the first deliverable |

## Database schema strategy

One polymorphic `entities` table replaces `assets`:

```sql
CREATE TABLE entities (
  id BIGSERIAL PRIMARY KEY,
  pack TEXT NOT NULL, type TEXT NOT NULL,      -- pack-namespaced type
  payload JSONB NOT NULL DEFAULT '{}',
  task_ids BIGINT[] NOT NULL DEFAULT '{}',
  company_id BIGINT,                            -- generic "owner" FK, optional per pack
  created_at/last_seen timestamptz ...
);
-- generated per entity type from dedupKey (example for {repo, path}):
CREATE UNIQUE INDEX uq_ent_file ON entities (
  payload->>'repo', payload->>'path'
) WHERE pack='software-dev' AND type='file';
```

`exploration_nodes` / `exploration_edges` / `exploration_anchors` port nearly verbatim; the CHECK constraints enumerating kinds/states/rels are **generated DDL from the pack vocabulary** (plus reserved sets), applied idempotently at pack-load — same "restart is migration" discipline as ARTEX's `schema.sql` rerun.

## Process model

Unchanged from ARTEX: one process, embedded UI, per-task engine instance (1 planner loop + N worker goroutines), event-driven wake on graph change with debounce, heartbeat fallback, CAS frontier claiming, named cancellation causes, settlement-on-budget, five-layer LLM retry.

## Interface seams (where packs plug in)

1. **Assembly** (`engine/catalog`): pack tools + MCP + skills → per-role `ToolResolve` chain (ARTEX `wireTools`/`wireAgentAugment` shape preserved, DB override layer included).
2. **Graph writes**: `graphtools` derives `add_intent`/`record_fact`/`report_finding`/`set_goals` from pack payload schemas; handlers reduce to `AddNode` + `Link` (verified: all ARTEX handlers do exactly this).
3. **Provers**: registered by name; goals reference provers; `autoProve` runs the engine-side verify loop and writes verdict facts back into the graph (so the planner reads *measured* acceptance, not asserted acceptance).
4. **Metrics**: feeds render into `graph_overview.metrics`; quantitative goal criteria are checked in code against feeds at `prove_goal` time.
5. **Enrichment/Sinks**: registered jobs and sinks, engine owns pool, serialization, cooldowns.

## Phase plan

- **Phase 2 (done)**: engine skeleton — load pack → build schema → run one golden task end-to-end on a tiny real repo with `provers: [build, tests]`, `autoProve: true`. **Verified outcome**: the golden task reaches a terminal `goal_met` state (goal → intents → facts → auto-proved completion) with zero pentest vocabulary anywhere; the repo's test suites total ~70 green tests (`scripts/verify.sh` / CI). See "Implemented layout (Phase 2)" above for where the code lives.
- **Phase 3**: static setup wizard (questionnaire → draft pack → packfest validation → human review). The `wizard.Answers` schema (`wizard/answers.go`, `survey/v1alpha1`) is the frozen contract Phase 4's agentic interview targets; demo answers live in `examples/surveys/`, the user guide in `docs/guides/wizard.md`. Engine-side, Phase 3 also fixed the settlement wrinkle: a task settling (e.g. `goal_met`) now cancels workers, waits a bounded grace, and sweeps intents still `running` → `stopped` before marking done (`engine/loop`, `complete`/`sweepRunningIntents`) — no settled task ever shows intents stuck in flight.
- **Phase 4**: agentic onboarding — interview → generate pack → **golden-task smoke test against the pack's own provers** → present diff-from-exemplar. Grounded by the Phase-2 dev pack as few-shot exemplar.

All four phases plus the server/UI/CLI consolidation have shipped (see [CHANGELOG.md](../../CHANGELOG.md) and [docs/positioning.md](../positioning.md) for the current capability inventory and its code-level evidence).
