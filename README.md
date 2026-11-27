# ARTEX-anything

A Go multi-agent **campaign orchestration engine**: a planner decomposes a goal
into intents on a durable SQLite evidence graph, a pool of stateless worker
sessions claims them off a CAS frontier, and the run cannot settle as
successfully complete until provers (`command` / `test-parser` / `judge`)
verify every goal. Domains are declarable as **packs** with an acceptance
gate. Generalized from [ARTEX](https://github.com/Autumn-27/ARTEX), the Baidu
"Agent+" champion for autonomous LLM pentesting.

[![CI](https://github.com/artex-anything/artex-anything/actions/workflows/ci.yml/badge.svg)](https://github.com/artex-anything/artex-anything/actions/workflows/ci.yml)

## Who this is for

- **Security automation engineers** — standing campaigns (recon → findings →
  verified fixes, posture sweeps across a fleet) where state must survive
  restarts and findings must carry evidence, not assertions.
- **Platform / infra team leads** — bulk multi-target work with a hard
  verifier (migrations, ports, test backfill, dependency/license sweeps):
  one intent per unit, CI as the oracle, a queryable graph as the deliverable.
- **Research / analysis leads** — deep-research grids and due-diligence files
  where each conclusion must be anchored to sourced facts and a judge rubric,
  across more units than one context window can hold.

**Who this is not for:** anyone whose work is interactive, small, or cheap.
A measured "simple" 5-page microsite build consumed ~515k output tokens
across 713 model calls (input unmeasured, plausibly 3–5M). The engine has a
high fixed cost floor — a fresh planner session per round, a fresh worker
session per intent, judge calls on every verification. For that job, Claude
Code or Codex is the better tool: simpler, cheaper, more mature. The analysis:
[docs/positioning.md](docs/positioning.md).

## Fit formula

Run work here when its units are **independent**, **meaty** (~10+ tool calls
each), **verifiable** (a command exit code, a test parse, or a judge rubric —
no verifier, no trustworthy completion), and at least one of: **numerous**
(50+ units — planner context stays bounded by construction), **long**
(multi-day, restart-surviving), or **high-value-per-unit** (worth ≫10× a
single-agent session). Crossover heuristic: task value must exceed ~10× the
single-agent cost, or the work must be structurally impossible for one
context window.

| Task shape | Use |
|---|---|
| Quick edits, one-shot questions, debugging, scripts, anything interactive | **Claude Code / Codex** |
| One repo, one thread of work, even if long | **Claude Code / Codex** |
| Units too small to cost ~10+ tool calls, or with no verifier | batch them up, or **don't automate here at all** |
| Broad parallel audits/sweeps (security, compliance, dependency/license) | **this engine** |
| Bulk creation with a hard verifier (migrations, ports, test backfill; one intent per unit, CI as oracle) | **this engine** |
| Deep research with source verification (MCP search tools + judge rubric) | **this engine** |
| Long-horizon stateful programs (incremental hardening, standing monitoring) | **this engine** |
| HITL-steered campaigns (chat/planner channels, pause-message-resume, steer/kill) | **this engine** |

The full decision aid, anti-patterns, and a worked checklist:
[docs/fit-guide.md](docs/fit-guide.md).

## Architecture in brief

**Agents are ephemeral; the persistent graph is eternal.**

```
                 goal
                  │ planner (fresh session per wake)
                  │  reads: done-event one-liners + windowed overview
                  ▼
        ┌─────────────────────┐        ┌──────────────────────┐
        │  SQLite graph       │◀──CAS──│ worker pool          │
        │  goals/intents      │ claim  │ (stateless slots,    │
        │  facts/findings     │        │  fresh session per   │
        │  verdict facts      │───────▶│  intent, event-      │
        │  activity+usage     │  done  │  driven wakes)       │
        └─────────┬───────────┘ events└──────────────────────┘
                  │ all goals met?            ▲
                  ▼                           │ guard gate (deny/ask→
        provers: command │ test-parser │ judge│   human approval queue)
        (verdict written back as a fact)     │
                  │                          │
        goal_met ──┴──▶ done    chat channels: main (steer/kill) +
                                planner hints; pause/message/resume
```

| Layer | What it is | Domain-specific? |
|---|---|---|
| **norma SDK** | Agent harness: loop, tools, permissions, hooks, compaction, transcripts, MCP (`github.com/Autumn-27/norma`, Apache-2.0) | No — used as-is |
| **Engine** (`engine/`, `internal/`) | Event-driven planner/worker loop, CAS intent frontier, SQLite store (CGO-free), provers + judge memo, guard/approval gate, usage ledger, chat supervision, MCP clients | No |
| **Domain pack** (`examples/dev`, `pack/`) | Entity vocabulary, node semantics, tools, prompts, judge doctrine, **provers** (acceptance), guard rules, tuning | **Yes — this is the pack** |

A run: **goal → planner intents → workers execute tools and record facts →
provers verify against the evidence → every goal `met` → done.** Domain
behavior is a versioned pack bundle validated by `artex verify`
(L0 structure → L1 provers → L2 a real golden run) — see
[docs/positioning.md](docs/positioning.md) §2.4.

## Quickstart

Prerequisites:

- **Go 1.26+** (the only hard requirement; everything below works with no Node, no cgo, no Docker).
- Optional: **Node.js** — only needed to rebuild the embedded web UI (`webui/`; the server
  binary ships without it unless built with `-tags embedui`).
- An LLM provider credential (`ARTEX_MODEL` / `ARTEX_BASE_URL`, or the config emitted by
  `artex init`; secrets stay in environment variables, never in the config file).

```bash
# 1. Install (binaries will also land in GitHub Releases once published)
go install github.com/artex-anything/artex-anything/cmd/artex@latest

# 2. Seed ~/.artex with the bundled dev pack and a starter config
artex init

# 3. Golden run, headless: the engine autonomously fixes the bundled tinyrepo
#    fixture (goal → intents → workers → provers → goal_met). Exits non-zero
#    unless every goal verified.
artex run --goal "Make 'go test ./...' pass in the target repository."
#    -pack / -workdir / -sqlite / -timeout / -json available; -json emits one
#    result document on stdout for scripts.

# 4. Or drive campaigns from a browser (task creation and chat are server-side;
#    there is no `artex chat` subcommand):
artex serve   # first visit walks you through a setup password, then:
#    Tasks → create (pack + goal) → the dashboard streams live activity over SSE
#    Chat tab → talk to the run: channel "main" holds steer_work/kill_work on a
#      live run and auto-resumes a settled task when you write new goals/intents;
#      channel "planner" injects HUMAN HINT lines into the next planner wake
#    guard ask-rules queue human approvals (System → Approvals)
#    System → LLM / MCP / Logs / Settings (worker-pool size) / usage per task
```

The bundled `examples/dev/testdata/tinyrepo` is a tiny broken Go repository with failing tests;
the golden run terminates with `reason=goal_met` after the engine's edits make the suite pass.
On a real repository, point the pack's workspace at your checkout.

**Cost and survivability knobs** (no code, config/env only):

- `roles[].model` in `pack.yaml` (or `ARTEX_WORKER_MODEL`) routes worker-role
  calls to a cheaper model — planner/main keep the host model; a broken
  override falls back to the host.
- `tuning.budgetTokens` in `pack.yaml` caps a run's cumulative token spend:
  intent claims gate at the boundary, the planner gets one prove-or-wrap-up
  round, then the run settles `budget_exhausted` (or `goal_met`, if that
  round proves the goals).
- `ARTEX_MAX_ROUNDS` caps planner rounds for server-launched campaigns —
  default **200** (the engine's CLI default stays 25; campaigns need headroom
  past wake #26, the token budget is the spend cap).
- `ARTEX_RESUME_ON_BOOT=0` turns boot auto-resume into an inspect-first sweep
  (default ON: interrupted campaigns resume, mid-flight intents re-claim and
  their transcripts continue).

**Making a pack for your domain:**

```bash
artex wizard    # deterministic questionnaire → draft pack (or -answers file.yaml)
artex interview -description "triage bug reports"   # agentic onboarding, same schema
artex verify -pack my-pack -level 2 -workdir /srv/target   # acceptance gate:
#   L0 structure → L1 provers build → L2 golden run (PASS iff goal_met) + exemplar diff
```

Pack authoring: [docs/design/01-pack-spec.md](docs/design/01-pack-spec.md),
[docs/guides/wizard.md](docs/guides/wizard.md).

**Shipped packs:**

- [`examples/dev`](examples/dev) — **software-dev**: the bugfix campaign and
  few-shot exemplar. The target repository's own test suite is the acceptance
  oracle (`command` + `test-parser` provers with fail-to-pass baselines); the
  bundled `testdata/tinyrepo` fixture gives a golden run real work.
- [`examples/repo-audit`](examples/repo-audit) — **repository audit**: the
  flagship broad-audit example. Six audit dimensions run as parallel worker
  intents (the manifest, not a hardcoded six, defines them); every fact and
  finding carries `file:line` citations, and acceptance is fully
  deterministic — the `audit-check` command prover validates the report
  structure and each citation against the files on disk. Pack-validation
  gated in CI (`TestValidateRepoAuditPack`).

## The four structural claims — and what proves them

Every claim here is pinned by a test in the repo; run `scripts/verify.sh` to see them pass.

1. **O(1) planner context in breadth.** The planner never reads the whole
   graph: each wake gets done-event one-liners (conclusions capped and
   demoted as untrusted) plus a `graph_overview` where every list is a capped
   window with an honest total (open intents 30, done 12, facts 20, findings
   10 — pack-overridable). Scheduling is a store query + CAS claim
   (`store.Frontier`/`ClaimIntent`), not a model decision.
   *Proof:* `TestOverviewWindowsTotalsAndCoverage`,
   `TestPoisonedConclusionDemotedInWakeMessage`,
   `TestPlannerWakeShowsWorkerPool` (`engine/graphtools`, `engine/loop`) —
   and, with numbers, `TestSoakHundredIntents`: a 100-intent campaign
   (4 workers) settles `goal_met` in 26 planner wakes with wake size
   3549 B → 4908 B; the test fails CI if the last wake exceeds the first by
   more than a constant, so an O(N) leak cannot land. Cold-graph digesting
   extends the bound to graph depth: past the fold threshold the oldest
   facts fold into digest nodes (deterministic condensed summaries + covered
   id range; the raw facts stay in the graph as `archived` evidence, never
   deleted), the overview lists digests with honest totals, and
   `expand_digest(id)` restores verbatim on demand — no LLM summarization.
   *Proof:* `TestDigestFoldArchivesBeyondWindow`,
   `TestExpandDigestReturnsCoveredFacts`, `TestOverviewBoundedWithDigests`,
   `TestSoakGraphStaysBelowFoldThreshold` (below the threshold the engine is
   byte-identical to pre-digest).

2. **Verification-gated termination.** With the pack's `autoProve` declared
   (the dev pack does), a goal closes only on a passing prover verdict — a
   rejected verdict leaves it open — and `goal_met` is unreachable while any
   goal is unmet. Honest edges: a pack without `autoProve` falls back to
   planner assertion (kept as a tested path), and bounded exits
   (`max_rounds`, `budget_exhausted`, cancel) settle without `goal_met` —
   the gate guards success, not every exit. *Proof:*
   `TestProveGoalAutoProveFailStaysOpen`,
   `TestProveGoalAutoProvePass`, `TestProveGoalLLMAssertPath`,
   `TestGoalMetCompletes`, `TestJudgePackAutoProvesGoal` (`engine/graphtools`,
   `engine/loop`).

3. **Process-death survivability.** Goals, intents, claims, coverage,
   approvals, and the usage ledger live in SQLite (pure-Go driver, CGO-free).
   Workers are anonymous pool slots; identity lives in the intent. Boot
   recovery auto-resumes interrupted campaigns (`Options.ResumeOnBoot`,
   default ON; `ARTEX_RESUME_ON_BOOT=0` = inspect-first sweep instead):
   mid-flight intents are CASed back to open and their transcripts resume.
   With resume off, orphans are swept to `stopped` with a journalled row and
   resumption is explicit — a second `Run` over the task, or a main-chat turn
   that writes new goals/intents; paused intents survive and resume
   mid-conversation either way.
   *Proof:* `TestRestartMidCampaign` (process killed at intent #40 of 100; a
   new manager boots and all 100 complete with exactly one result row per
   intent), `TestBootRecoversInterruptedCampaign` (`internal/manager`),
   `TestBootReconciliation`, `TestRunResumesSettledTask` (`engine/loop`),
   `TestAutoResumeAfterChatGraphWrites`, `TestPauseResumeRoundTrip`.

4. **Evidence-graph deliverables + deployable packs.** Facts require evidence
   and confidence and link `intent --yields--> fact`; findings anchor to
   intents and entities; prover verdicts are deduplicated fact nodes linked
   `--proves--> goal`; entities dedup via pack `dedupKey` unique indexes.
   Everything is queryable over graph tools and HTTP without a model. A pack
   is a versioned bundle (schema, tools, provers, doctrine, guard rules)
   gated by `artex verify` L0/L1/L2.
   *Proof:* `TestEntityDedupByDedupKey`,
   `TestVerdictFactDedupSameVerdictDifferentGoals`,
   `TestLevel0GeneratedPackPasses`, `TestLevel1JudgePack`,
   `TestVerifyLevel0OnSeededPack`, `pack/conformance_test.go`.

**Cost governance is part of the same structure, and measured.** Usage rows
carry per-role input/output/cache splits, and input tokens the provider proxy
never reports are **marked** (`input_tokens_reported:false`, surfaced as
`input_unreported`) — unknown is never counted as free. Worker calls route by
precedence (pack `roles[].model` → `ARTEX_WORKER_MODEL` → host; a broken
override falls back to the host), and `tuning.budgetTokens` caps spend:
claims are gated at the boundary, the planner gets one prove-or-wrap-up
round, and the run settles `budget_exhausted` — unless that wrap-up round
proves the goals, in which case it still settles `goal_met`.
*Proof:* `TestWorkerModelPrecedence`, `TestRoleRouterDispatchesByRole`,
`TestBudgetExhaustedSettlesGracefully`, `TestBudgetExhaustedStillProvesGoal`,
`TestWorkerRetrySucceedsOnSecondAttempt`/`TestRetryDoesNotRunAfterKill`
(retry: transient provider failures retried to a cap of 3 total attempts per
claim — first run plus up to two retries, 1s/3s backoff; terminal classes
never retried; kill/pause/cancel win over retry).

Mechanisms, file-level pointers, the ceiling analysis, and the roadmap
(all four ceiling-raisers landed: metering — with the input-unreported
caveat marked —, model routing, token budgets, and cold-graph digesting;
retry and boot auto-resume landed): [docs/positioning.md](docs/positioning.md).

## MCP & agent tooling

Packs declare external agent tooling in a sibling `mcp.json`
(Claude Code `.mcp.json`-compatible): `stdio`/`http`/`sse` transports,
per-role binding, deferred disclosure (schemas withheld until a skill
unlocks them), a read-only registry API with health probes, and a live log
tail. Broken servers never fail a run. Format reference:
[docs/design/01-pack-spec.md](docs/design/01-pack-spec.md); API:
[docs/design/03-server-api.md](docs/design/03-server-api.md).

## Development

```bash
scripts/verify.sh   # the local gate: tracked-binary check, gofmt, vet, build, tests
scripts/build.sh    # CGO_ENABLED=0 release matrix (windows/amd64, linux/amd64+arm64, darwin/arm64)
```

CI ([.github/workflows/ci.yml](.github/workflows/ci.yml)) runs the same checks on Linux plus
`staticcheck` and `go test -race`. The design machine has no C toolchain, so `-race` is CI-only.

See [CONTRIBUTING.md](CONTRIBUTING.md) before opening a PR — contributions
that strengthen the four claims above (code + pinning tests), packs with real
acceptance gates, and reproducible cost measurements are the ones that matter.

## Documentation

| Document | Contents |
|---|---|
| [docs/positioning.md](docs/positioning.md) | The ceiling analysis: measured floor, the four structural properties with file-level evidence, the O(breadth) argument, comparison vs single-agent harnesses, roadmap |
| [docs/fit-guide.md](docs/fit-guide.md) | The practical decision aid: fit formula, work categories, anti-patterns, "is my task a fit?" checklist |
| [docs/design/00-domainpack.md](docs/design/00-domainpack.md) | DomainPack interface, decision record, reserved vocabularies |
| [docs/design/01-pack-spec.md](docs/design/01-pack-spec.md) | Pack directory layout, `pack.yaml` reference, `mcp.json` format, deferred tools & skills, variables & secrets, validation |
| [docs/design/02-architecture.md](docs/design/02-architecture.md) | ARTEX module → engine module mapping, DB schema strategy |
| [docs/design/03-server-api.md](docs/design/03-server-api.md) | HTTP/SSE API contract (implemented; a route-list test pins every route) |
| [docs/guides/wizard.md](docs/guides/wizard.md) | Building a pack with the wizard or the interview agent |

## License

The whole repository is licensed under the **GNU Affero General Public License v3.0**
([LICENSE](LICENSE)).

- **Provenance:** the engine (`engine/`, `internal/`, `pack/`, `wizard/`) is written
  **clean-room against ARTEX's documented semantics** — its behavior derives from ARTEX's
  documented design, not from copied Go code; any Go file with ARTEX-derived code is listed
  in [PROVENANCE_GO.md](PROVENANCE_GO.md). The web UI (`webui/`) is different: its files
  **are** adapted from ARTEX's frontend, and every copied file is listed with its source path
  in [webui/PROVENANCE.md](webui/PROVENANCE.md) (AGPL-compliant, since this repo is AGPL-3.0 too).
- **Credits:** [ARTEX](https://github.com/Autumn-27/ARTEX) (Autumn-27) for the architecture this
  project generalizes, and the [norma SDK](https://github.com/Autumn-27/norma) (Apache-2.0) for
  the agent harness.
