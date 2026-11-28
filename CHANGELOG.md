# Changelog

## v1.0.0 — campaign orchestration, worker supervision, multi-channel chat

The open-source release: the engine hardened around its four structural
claims (O(1) planner context in breadth, verification-gated termination,
process-death survivability, evidence-graph deliverables) — see
`docs/positioning.md` for the analysis and `docs/fit-guide.md` for when to
use it versus a direct agent.

### Worker supervision + steering (ARTEX parity)

- `paused` intent state with a full pause/resume lifecycle; **steer_work /
  kill_work** planner tools; steering injects via a PreToolUse hook that
  blocks the worker's next tool call (empty-turn nudge capped at 2/intent);
  human→worker messaging with pause-then-send semantics and detached runs
  outside the pool; deterministic per-intent sessions
  (`exp<task>-worker-i<intent>`) with transcript resume.
- Per-intent working directories; intent block moved into the system prompt
  (compaction-proof).

### Multi-channel chat

- Task channels: **main agent** and **planner** (chat wakes the planner via
  hints); per-intent worker channels with a paused-gated composer.
- **Settled-task auto-resume**: new work requested through main chat writes
  goals/intents to the graph and the engine restarts itself (ARTEX
  `resumeTask` parity), with the main agent carrying an engine-baseline
  graph toolset and an engine-owned resume-contract prompt block.
- Standalone conversations bound to the planner/main/worker identities;
  read-only side questions over frozen channel snapshots; runtime
  worker-count setting (default 3) read fresh per launch.

### Reliability hardening

- Budget/`MaxDuration` settlement wrap-up: exhausted intents checkpoint
  their work instead of losing it.
- Provider-failure retry with terminal-outcome classification (transient
  retried ≤3 attempts with backoff; terminal classes and control causes
  never); stuck-loop detector blocking repeated identical calls.
- **Boot auto-resume**: interrupted campaigns recover on restart
  (`ARTEX_RESUME_ON_BOOT=0` = inspect-first); mid-campaign restart proven
  exactly-once by `TestRestartMidCampaign`.
- **Cold-graph digesting**: cold facts fold into digest nodes with
  `expand_digest` restore — the overview stays bounded at 500+ facts.
- Worker→planner authority demotion (injection defense); verdict-fact
  dedup; finding→planner mid-flight wakes; effort-scaled dispatch doctrine;
  worker-pool/claim events in the ledger.

### Cost governance

- Honest token metering (input-unreported rows are *marked*, not guessed);
  per-role input/output/cache splits in the usage API.
- Role-level model routing: `roles[].model` > `ARTEX_WORKER_MODEL` > host
  model, per-model provider instances with safe fallback.
- Task token budget (`tuning.budgetTokens`): workers stop claiming, the
  planner gets one prove-or-wrap-up round, the run settles
  `budget_exhausted` with spent/limit journalled.

### Example packs

- `examples/dev` — software-dev bugfix campaign (test suite as oracle).
- `examples/repo-audit` — flagship broad-audit campaign: six parallel
  audit dimensions, evidence citations validated against disk by the
  acceptance checker (L0/L1 gated; L2 is the live-LLM gate).

### Also in this cycle

- User-level MCP server registry (CRUD API + UI, `${VAR}` connect-time
  interpolation); MCP registry page and live logs stream.
- Bilingual en/zh UI; worker lane colors fixed (stable hash).
- Effort-scaled dispatch doctrine (dev pack + wizard templates); pack
  validation hardened against phantom role bindings.
- Positioning docs: `docs/positioning.md`, `docs/fit-guide.md`, rewritten
  README with an honest decision table versus direct agents.

## Phase 6 — cleanup, MCP/agent tooling, bug register cleared

### Codebase cleanup

- Legacy CLI entrypoints (`cmd/golden`, `cmd/wizard`, `cmd/interview`,
  `cmd/verify-pack`) deleted — **−2.7k lines**; every behavior already lives in
  the consolidated `artex` binary (`init` / `run` / `wizard` / `interview` /
  `verify` / `serve`), and their tests were ported before deletion. Use
  `artex …` subcommands everywhere.
- Shared helpers deduplicated (`engine/textutil.TruncRunes` replaces three
  copies; the loop's `RoleFor` is exported and the manager's mirror copy
  deleted).
- Noise comments pruned (decision/contract comments kept verbatim); dead code
  removed; reserved vocabularies are now enforced at pack validation instead of
  merely documented.

### Bug register cleared

- **Judge dedup** — identical evidence re-proves with zero model calls (verdict
  memo keyed on prover + goal + evidence ids); evidence growth re-judges.
- **Per-goal rubric** — a goal payload `rubric` overrides the pack's default
  judge rubric (criteria re-parsed, weighted scoring over the override).
- **Phantom bindings** — role tool lists referencing unregistered engine tools
  warn per name; `list_facts`/`get_worker_output` are real store-backed reads;
  dev-pack bindings no longer name phantom tools.
- **Chat parity & usage** — chat turns now assemble exactly what an engine
  session assembles (pack cli/mcp tools, deferred disclosure, skills, guard
  policy over the shared approval ledger) and journal token usage into the same
  ledger the engine writes.
- **`SetTaskStatus` surfacing** — start/settle status failures journal an error
  row and fail the run / name the failure on the settle line, instead of
  vanishing.
- **Judge model binding** — an explicit per-prover `model` binds a real
  provider (host provider on a model match, `ProviderFromEnv` otherwise);
  misconfiguration now fails at registry construction, not mid-run.
- **Prover-skip warnings** — filtered manual/scheduled/custom provers leave
  persistent warning rows and a settle-line mention.
- **CI webui job** — the web UI builds and gates on CI: `npm ci`, biome
  (errors only), `tsc --noEmit`, tests, production build, and a grep-lint
  keeping hardcoded CJK out of `webui/src` (UI copy flows through next-intl).

### MCP / agent tooling

- **`mcp.json` pack config** — Claude Code-compatible sibling of `pack.yaml`:
  `stdio`/`http`/`sse` transports (shape-inferred, `type` overrides), `env`
  doubling as headers for remote servers, `insecure`, `enabled`, duplicate-key
  and shape validation, name constraints (names embed into
  `mcp__<server>__<tool>`).
- **Clients** — clean-room Streamable HTTP (2025-06-18) and legacy SSE
  (2024-11-05) adapters plus norma stdio, behind a per-run MCP pool: one lazy
  connection per server, shared by every planner/worker session and chat turn;
  stdio children never outlive the run.
- **Deferred tools & skills** — `deferred: true` advertises tool names with
  schemas withheld; an explicitly-constructed `UnlockSet` gates callability,
  and a skill's `mcps:` frontmatter attaches its servers with their tools
  locked until the skill is invoked (skill-gated-only servers attach without
  any role tool binding).
- **Registry & logs** — `GET /api/mcp` (+ `/tools`, per-server `refresh`,
  `health`) over every pack's declarations merged with an on-disk cache mirror
  — reads never connect; a 1000-entry log ring streams live over
  `GET /api/logs/stream` (SSE, `Last-Event-ID` resume).
- **UI** — System → MCP registry page (refresh, health with latency, cached
  tool lists) and System → Logs live terminal; the whole UI is biome/tsc clean
  and bilingual (en/zh) via next-intl.

### Notes

- Packs predating MCP load unchanged — an absent `mcp.json` is an empty map.
- Format reference: [docs/design/01-pack-spec.md](docs/design/01-pack-spec.md);
  API contract: [docs/design/03-server-api.md](docs/design/03-server-api.md).
