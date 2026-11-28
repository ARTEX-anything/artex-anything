# Positioning: engineering campaigns you can inspect and resume

This document is the project's positioning analysis. It is written for
engineers evaluating the engine, and it is deliberately honest: the first
section is about why this engine is usually the *wrong* tool.


**What ARTEX-anything is:** a Go multi-agent **campaign orchestration
engine**. A planner decomposes a goal into intents in a SQLite evidence
graph; a pool of stateless worker sessions claims intents off a CAS frontier;
completion is gated by provers (`command` / `test-parser` / `judge`); humans
steer through chat channels. Domains are declarative packs with an acceptance
gate (`artex verify`). It is a clean-room generalization of ARTEX's
architecture (see the README provenance note).

**What it is not:** a better ChatGPT or a better Claude Code. Skip to
[fit-guide.md](fit-guide.md) if you just want the decision rule.

---

## 1. The measured floor: why small work doesn't pay for this engine

An operator-measured campaign — build a "simple" 5-page HTML microsite —
consumed:

| Measurement | Value | Caveat |
|---|---|---|
| Model calls | 713 | counted by the usage ledger |
| Output tokens | ~515,000 | metered |
| Input tokens | not measured; plausibly 3–5M | estimate, not metered |
| Derived mean | ~720 output tokens per call | arithmetic, not a claim |

This was *not* a runaway: it is the engine's **fixed cost floor**, which
comes from its structure — the same structure that makes it good at breadth:

| Call site | Frequency | Why it exists |
|---|---|---|
| Planner session | one fresh session per planning round (up to `MaxRounds` — engine/CLI default 25, `ARTEX_MAX_ROUNDS` default 200 for server-launched campaigns) | agents are ephemeral; every wake rebuilds context from the graph (`engine/loop/planner.go`, `runPlannerRound`) |
| Worker session | one fresh session per claimed intent (plus re-runs on pause/resume/chat messages) | per-intent isolation is what makes workers stateless (`engine/loop/worker.go`, `runIntent`) |
| Judge prover calls | per goal verification, until a pass (memoized: identical evidence re-uses the verdict at zero cost) | verification culture (`engine/provers/judge.go`, `engine/provers/memo.go`) |
| Main-chat turns | per human turn | HITL sessions are full engine assemblies (`internal/manager/chat.go`) |

Nothing shares a context window across these sites — that is the design, not
an accident. So a 5-page microsite that Claude Code would build in one session
for a tiny fraction of the cost gets decomposed into intents, planned in
rounds, and proven, and pays the floor on every unit.

**The corollary is the positioning.** The floor is roughly constant per unit
of work. It is amortized only when units are numerous, long-running, or
valuable enough to dominate the floor. The engine is worth its cost *above*
the single-agent ceiling — work that one context window cannot hold, schedule,
or survive.

The usage ledger that produced the first two rows is a built-in, reproducible
measurement: every provider call journals an activity row (`kind:"usage"`,
`{"model","input_tokens","output_tokens","cache_read_tokens"}`) with role
attribution (`engine/loop/usage.go`), aggregated at
`GET /api/tasks/{id}/usage` and `GET /api/usage` (`internal/server/usage.go`).
Any cost claim you see about this engine can be re-measured with it.

---

## 2. The four structural properties

These are the mechanisms that beat a direct agent at breadth. Each is stated
with its mechanism and its code-level evidence; nothing here is aspirational
without being marked as such.

### 2.1 O(1) planner context in breadth

**Claim:** the planner's per-round context stays bounded as the number of
intents grows. At 100+ intents, a lead-agent design (one model orchestrating
subagents) drowns in subagent summaries and compaction eats the plan. Here the
scheduler is the database, not a context window.

**Mechanism:**

- The planner never sees the whole graph. Its per-round input is:
  drained `DoneEvent`s — one line each, conclusion truncated to 800 runes,
  worker-authored text demoted into labeled untrusted blocks
  (`engine/loop/planner.go` `plannerWakeMessage`; `graphtools.DemoteWorkerOutput`)
  — plus a prefetched `graph_overview` whose every list is a **capped window
  paired with an honest total**: open intents 30, recent done 12, facts 20,
  findings 10 (pack-overridable via `Tuning.OverviewCaps`;
  `engine/graphtools/overview.go` `overviewCaps`).
- Scheduling is a store query, not a prompt: workers dequeue from
  `store.Frontier` (priority-ordered open intents over a covering index) and
  claim via `store.ClaimIntent` CAS — first writer wins, no coordinator model
  involved (`engine/store/store.go` `Frontier`/`ClaimIntent`;
  `engine/store/sqlite/store.go` `idx_nodes_frontier`;
  `engine/loop/worker.go` `claimAndRun`).

**One nuance, stated plainly:** the done-event batch is bounded by the
debounce drain window, not by a fixed constant. Breadth-independence comes
from the per-event cap (a one-line summary) and the overview windows, not from
a hard event-count cap.

**Depth, not just breadth:** capping alone would let facts older than the
window silently vanish from the planner's view on long campaigns. Cold-graph
digesting closes that: past the fold threshold, the oldest facts fold into
digest nodes (deterministic condensed summaries + covered id range; the raw
facts stay in the graph as `archived` evidence, never deleted), the overview
lists digests with honest totals, and `expand_digest(id)` restores verbatim
on demand. No LLM summarization — a deliberate v1 simplification vs ARTEX's
LLM-folded digests — so the fold is testable without a provider.

**Pinned by:** `TestOverviewWindowsTotalsAndCoverage` (window caps with
honest totals), `TestPoisonedConclusionDemotedInWakeMessage`,
`TestTimestampLivesInUserTurnNotSystemPrompt` (byte-stable system prompts →
prompt-cache stability across wakes) — and now **with numbers**:
`TestSoakHundredIntents` runs a 100-intent campaign (4 workers, scripted
provider) to `goal_met` in 26 planner wakes in ~25s, and fails if the last
wake's prompt size exceeds the first by more than a constant (measured:
3549 B → 4908 B). The O(1)-in-breadth claim is a CI assertion, not prose.
Digesting: `TestDigestFoldArchivesBeyondWindow` (fold archives, evidence
kept), `TestExpandDigestReturnsCoveredFacts` (verbatim restore),
`TestOverviewBoundedWithDigests` (overview stays bounded once digests
exist), `TestSoakGraphStaysBelowFoldThreshold` (below the threshold the
engine is byte-identical to pre-digest — the fold never fires spuriously).

### 2.2 Verification-gated termination

**Claim:** a run cannot settle as **`done` with reason `goal_met`** unless
every goal node is `met`, and — when the pack declares `autoProve` — a goal
cannot become `met` without a passing prover verdict. The dev pack always
declares it.

**Mechanism:**

- `prove_goal(goal_id, evidence_id)` links a fact/finding to a goal; with
  `autoProve` the engine runs the goal's prover over the linked evidence set
  and writes the verdict back as a fact **before** flipping the goal to
  `met`. A rejected verdict leaves the goal open with an explicit
  "strengthen the evidence" message (`engine/graphtools/tools.go`
  `proveGoalTool`, `writeVerdictFact`).
- Provers are builtins: `command` (exit-code oracle), `test-parser`
  (go-test-json / JUnit, fail-to-pass baselines), `judge` (rubric-driven LLM
  verdict with a 24k-rune prompt budget; memoized so identical evidence
  re-proves at zero model calls). `manual` / `scheduled` / `custom` kinds
  have no builtin; goals bound to them are filtered with persistent warnings,
  because they can never auto-prove (`engine/provers/`, `engine/loop/loop.go`
  registry build).
- The settle check is structural: `wake()` step 1 queries the graph — all
  goals `met` → `complete(goal_met)`; otherwise the run continues or exits
  via `max_rounds`/cancel/error (`engine/loop/loop.go` `wake`).

**Honest inverse, in the same breath:**

- Gating is **per-pack**. A pack that does not declare `autoProve` gets the
  ARTEX-era behavior: the planner's bare assertion closes a goal. The gate is
  a property of packs that opt in (the shipped dev pack does; `artex verify`
  L2 exercises exactly that path).
- The gate guards **success**, not every exit. A run that exhausts
  `max_rounds` or its token budget, is cancelled, or errors settles
  `stopped`/`failed`/`budget_exhausted` with goals still open — that is
  correct behavior (a bounded run must be able to give up), but it means "the
  run cannot settle while a goal is unproven" is false as a universal
  statement. What is true: it cannot settle *successfully* while one is
  unproven.

**Pinned by:** `TestProveGoalAutoProveFailStaysOpen` (rejected verdict → goal
stays open), `TestProveGoalAutoProvePass`, `TestProveGoalLLMAssertPath` (the
ungated path, kept honest), `TestGoalMetCompletes`, `TestJudgePackAutoProvesGoal`,
`TestVerdictFactDedupSameVerdictDifferentGoals`.

### 2.3 Process-death survivability

**Claim:** orchestration state — goals, intents, claims, facts, findings,
coverage, approvals, the usage ledger — lives in SQLite (pure-Go
`modernc.org/sqlite`, CGO-free), so a multi-day campaign survives process
death — including the kill itself, now that boot auto-resume has landed.
Worker sessions are disposable pool slots; identity lives in the intent, not
the worker.

**Mechanism:**

- On boot, `internal/manager/manager.go` reconciles interrupted campaigns:
  with `Options.ResumeOnBoot` (default ON; `ARTEX_RESUME_ON_BOOT=0` selects
  an inspect-first sweep instead), a task persisted `running` has its
  mid-flight intents CASed back to `open` — re-claimable, transcripts resume —
  and the engine relaunches. With resume off, orphans are swept to `stopped`
  with a journalled sweep row.
- Explicit resumption remains: a second engine `Run` over the same task
  continues from the graph (`TestRunResumesSettledTask`);
  `manager.resumeTask` revives a settled task; sending new work through the
  **main chat channel auto-resumes** a settled task — a turn that writes
  `set_goals`/`add_intent` restarts the engine; a turn that only chats never
  does (`internal/manager/resume.go` `maybeAutoResume`).
- Individual intents survive mid-flight: pause CASes the intent to a durable
  `paused` state; resume or a chat message CASes it back and a fresh session
  continues the prior transcript (`engine/loop/control.go`,
  `engine/loop/worker.go` `runIntent` + `sess.Resume`).
- The SSE/activity layer rides the same durability: replay comes from the
  store (`Last-Event-ID`), never from an in-memory broadcast
  (`docs/design/03-server-api.md` §SSE).
- Related and adjacent: provider failures retry with terminal-outcome
  classification — transient classes retried to a cap of 3 total attempts
  per claim (first run + up to two retries, 1s/3s backoff), terminal classes
  never, and kill/pause/cancel always win over retry — so a flaky provider no
  longer ends a campaign prematurely (`engine/loop/worker.go`
  `maxIntentAttempts`, `engine/loop/retry_test.go`).

**Pinned by:** `TestRestartMidCampaign` — the process is killed at intent
#40 of 100, a new manager boots, all 100 intents complete, with exactly one
result row per intent (exactly-once across process death) — plus
`TestBootRecoversInterruptedCampaign`, `TestBootReconciliation`,
`TestRunResumesSettledTask`, `TestAutoResumeAfterChatGraphWrites`,
`TestChatWithoutGraphWritesDoesNotResume`, `TestPauseResumeRoundTrip`,
`TestCompleteSweepsPausedIntent`, and the retry tests
(`TestWorkerRetrySucceedsOnSecondAttempt`, `TestRetryDoesNotRunAfterKill`,
`TestRetryDoesNotRunAfterPause`).

### 2.4 Evidence-graph deliverables + deployable packs

**Claim:** the deliverable of a campaign is a queryable evidence graph, and
the engine's domain behavior is a versioned, gated, deployable bundle.

**Mechanism:**

- Facts require an evidence line and an explicit confidence
  (`observed|inferred`) and link `intent --yields--> fact`; findings link
  `intent --yields--> finding` and anchor to entities. Prover verdicts are
  themselves facts linked `--proves--> goal`, deduplicated so N goals proven
  by one suite don't produce N identical fact nodes
  (`engine/graphtools/tools.go` `recordOneFact` / `reportOneFinding` /
  `writeVerdictFact`).
  Precision: findings anchor to **intents and entities**; facts carry the
  evidence strings; verdict facts and entities are deduplicated (entities via
  pack `dedupKey` → generated partial unique indexes), findings themselves
  are not.
- Everything is queryable without a model: graph tools
  (`graph_overview`/`list_facts`/`node_detail`/`get_worker_output`) and HTTP
  (`/api/tasks/{id}/graph|nodes|entities|overview|activity`,
  `SearchActivity`).
- A domain pack is a versioned directory bundle — schema vocabulary, tools,
  provers, prompts/doctrine, guard rules, tuning (`pack/pack.yaml`,
  `apiVersion artex-anything.dev/v1alpha1`, SemVer, engine constraint) —
  validated at load (`pack.ValidatePack`) and gated by `artex verify`:
  **L0** structural (load + validate + tool resolution), **L1** provers
  build (strict registry with the provider injected), **L2** a real golden
  run against a real workdir, PASS iff `goal_met` with ≥1 goal verified, plus
  an exemplar diff for human review (`cmd/artex/verify_levels.go`,
  `cmd/artex/verify_diff.go`).

**Pinned by:** `TestEntityDedupByDedupKey`, `TestSoftIdentityAdvisoryDedup`,
`TestVerdictFactDedupSameVerdictDifferentGoals`,
`TestLevel0GeneratedPackPasses`, `TestLevel1JudgePack`,
`TestVerifyLevel0OnSeededPack`, pack conformance tests (`pack/conformance_test.go`).

---

## 3. The O(breadth) argument against lead-agent designs

A single-context orchestrator (Claude Code with subagents, Codex, OpenHands'
planner patterns) pays for breadth in its own context: every finished
subagent returns a summary, summaries accumulate, and the harness compacts —
losing plan fidelity precisely when the plan is largest. Cost per unit also
grows: the lead re-reads an ever-longer history between dispatches.

This engine moves that state into SQLite:

| Concern | Lead-agent design | ARTEX-anything |
|---|---|---|
| Where the plan lives | lead model's context (compacted under pressure) | `nodes`/`edges` rows; the frontier is a query |
| Scheduling | the lead model decides, in context, per dispatch | `store.Frontier` + CAS claim; the planner only *writes* intents |
| What a finished unit costs the coordinator | a summary appended to context forever (until compaction) | one bounded DoneEvent line for the *next* wake only |
| Wake context size | grows with completed units | bounded: windows (30/12/20/10) + per-event one-liners |
| N units later | compaction pressure, degraded planning | identical per-round context shape |

The claim is not that this engine is smarter per call. Per call it is usually
dumber — smaller windows, fresh sessions. The claim is that its per-round
context is **independent of how many units have completed**, which is the
property you need at 100+ intents and cannot retrofit onto a context window.

---

## 4. Honest comparison with agent platforms

| Dimension | Claude Code / Codex | Devin | OpenHands-class frameworks | ARTEX-anything |
|---|---|---|---|---|
| Coordination substrate | the model's context window (+harness compaction) | managed cloud runtime | framework state + planner context | SQLite graph + CAS frontier |
| Termination criterion | the model stops when it believes it's done; checks are advisory hooks | task-complete assertion + managed CI checks | task-complete assertion, verifier optional | `goal_met` requires every goal `met`; with `autoProve`, met requires a passing prover verdict |
| Survivability | session files; resumable conversation, no orchestration state machine | managed sessions, audit logs | runtime-dependent | claims/intents/coverage/approvals durable; boot sweep + explicit/chat-triggered resume |
| Deliverable class | diff + transcript | PRs + session logs | diff + logs | evidence graph: facts→findings with evidence links, verdict facts, queryable over HTTP |
| Cost profile | one context; cheapest per unit | per-session pricing | moderate | high fixed floor (planner rounds + per-intent sessions + judge calls) |
| Interactivity | excellent (native chat) | managed sessions | variable | campaigns + two chat channels (`main` with steering, `planner` hints), pause/message/resume per intent; worse for ad-hoc chat |
| Maturity | years of production polish | production product | active research | early (v1alpha packs); smaller tool ecosystem |
| Self-host + inspect verdict logic | full source, local | no (managed) | full source | full source; verdict path is in-repo Go |

A note on Devin specifically: it is the closest product comparison for bulk
engineering (parallel tasks, migrations, repeatable workflows, PR-oriented
delivery) and the more natural choice when a team primarily wants managed
ticket-to-PR execution. ARTEX-anything competes when the team wants to
self-host the orchestration, own the SQLite evidence graph, and inspect or
change how a campaign reaches a verdict — and when the domain's evidence
requirements should be versioned in a pack rather than configured in a
managed product.
|---|---|---|---|
| Coordination substrate | the model's context window (+harness compaction) | framework state + planner context | SQLite graph + CAS frontier |
| Termination criterion | the model stops when it believes it's done; checks are advisory hooks | task-complete assertion, verifier optional | `goal_met` requires every goal `met`; with `autoProve`, met requires a passing prover verdict |
| Survivability | session files; resumable conversation, no orchestration state machine | partial (runtime-dependent) | claims/intents/coverage/approvals durable; boot sweep + explicit/chat-triggered resume |
| Deliverable class | diff + transcript | diff + logs | evidence graph: facts→findings with evidence links, verdict facts, queryable over HTTP |
| Cost profile | one context; cheapest per unit | moderate | high fixed floor (planner rounds + per-intent sessions + judge calls) |
| Interactivity | excellent (native chat) | variable | campaigns + two chat channels (`main` with steering, `planner` hints), pause/message/resume per intent; worse for ad-hoc chat |
| Maturity | years of production polish | active research | early (v1alpha packs); smaller tool ecosystem |
| Sweet spot | interactive work of any size below the ceiling | benchmark-driven SWE research | breadth/longevity/verifiability above the ceiling |

Read the last row with [fit-guide.md](fit-guide.md): most real work sits below
the ceiling, and the direct tool is the right answer there. This project's own
docs say so.

---

## 5. Roadmap: what would raise the ceiling

Status per the actual code (Nov 2026), not ambition:

| Item | Status | Evidence |
|---|---|---|
| **Usage metering** | **LANDED (partial — honestly)** | every provider call journals a usage row with role attribution; per-role input/output/cache-read splits in `UsageTotals`; `GET /api/tasks/{id}/usage` and `GET /api/usage` (`by_worker_split`, `input_unreported`) (`engine/loop/usage.go`, `internal/server/usage.go`). The honest caveat: the provider proxy never reports input tokens — root cause verified in code; rows carry `input_tokens_reported:false` and the aggregate counts them in `input_unreported`. Unknown is marked, never invented and never counted as free |
| **Model routing** | **LANDED** | precedence pack `roles[].model` → `ARTEX_WORKER_MODEL` → host; per-model provider instances dispatched by the same role context usage attribution reads (`engine/loop/routing.go`); a broken override falls back to the host provider; planner/main/judge keep the host model (judge also keeps its per-prover binding, `ProverSpec.Model`) |
| **Budgets / cost caps** | **LANDED** | `tuning.budgetTokens` caps cumulative spend (output + reported input; cache-read is a subset of input, not double-counted): worker claims gate at the boundary, the planner gets one prove-or-wrap-up round (stall floor suspended), then the run settles the distinct `budget_exhausted` terminal with a journal row carrying spent/limit — unless the wrap-up round proves the goals, which still settles `goal_met`. `ARTEX_MAX_ROUNDS` (server default 200; the engine CLI default stays 25) bounds planner rounds for campaigns |
| **Provider-failure retry** | **LANDED** | transient classes (model_error, transport death, empty-completed-no-work) retried to a cap of 3 total attempts per claim (first run + up to two retries; 1s/3s backoff); terminal classes never retried; control causes (kill/pause/cancel) win over retry; retry warning rows in the ledger (`engine/loop/worker.go` `maxIntentAttempts`, `engine/loop/retry_test.go`) |
| **Cold-graph digesting** | **LANDED** | when confirmed facts exceed the overview's facts window plus the fold batch (`DigestBatchSize` = 50, `engine/graphtools/digest.go`), the loop folds the oldest facts beyond the window into a `digest` node — a condensed summary line list plus the covered id range — and marks them `archived` (origin and evidence are never deleted; `node_detail` and coverage still see them). The overview lists digests with honest totals; `expand_digest(id)` restores the covered facts verbatim on demand. The fold is **deterministic — no LLM summarization** (a deliberate v1 simplification vs ARTEX's LLM-folded digests; same output every run, testable without a provider). It runs once per planner round after the wake (`engine/loop/loop.go` step 6.5) and is a no-op below the threshold, so small graphs stay byte-identical |

Sequencing logic, now fully executed except what remains open: metering
(landed, with the input-unreported caveat marked) → budgets (landed: the
fixed floor is a bounded risk, not an unbounded one) → routing (landed: cuts
per-call cost on the bulk of spend, the worker sessions) → digesting
(landed: the overview stays bounded in graph *depth*, not just breadth).

---

## 6. Heritage

The architecture is a clean-room generalization of
[ARTEX](https://github.com/Autumn-27/ARTEX) (Baidu "Agent+" autonomous
pentesting champion): the claim ARTEX demonstrated — agent *architecture*, not
model size, drives capability — is the thesis this project carries into
non-pentest domains. Provenance rules and copied-file ledgers live in
[PROVENANCE_GO.md](../PROVENANCE_GO.md) and [webui/PROVENANCE.md](../webui/PROVENANCE.md).
