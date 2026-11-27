# Fit guide: is my task a fit for ARTEX-anything?

ARTEX-anything is a multi-agent **campaign orchestration engine**. It is not a
better ChatGPT and not a better coding assistant — a live 5-page-HTML-microsite
build consumed ~515k output tokens across 713 model calls (input unmeasured;
plausibly 3–5M). That is a high fixed floor: per-intent worker sessions, a
per-round planner wake, and a verification culture that spends calls proving
completion. For small, interactive, or cheap work, use Claude Code or Codex.
See [positioning.md](positioning.md) for the full ceiling analysis; this guide
is the practical decision aid.

## The fit formula

A task fits this engine when its units of work are:

1. **Independent** — decomposable into intents that don't share a working
   context (or share only state expressible on the graph),
2. **Meaty** — each unit needs roughly 10+ tool calls (a worker session has
   per-intent startup cost; one-call units waste it),
3. **Verifiable** — each unit has a check that can run without a human
   (command exit code, test parser, or judge rubric) — no verifier, no
   trustworthy `goal_met`, and
4. **Scaled** — at least one of:
   - **numerous**: 50+ units (breadth — planner context stays O(1) in the
     number of intents because the SQLite graph is the scheduler), or
   - **long**: multi-day horizons (the campaign survives process restarts;
     state lives in SQLite, not in a model's context window), or
   - **high-value-per-unit**: each unit's outcome is worth more than ~10× a
     single-agent session's cost.

**Crossover heuristic:** run it here only when the task's total value exceeds
~10× what a single agent harness would charge for it, *or* when the work is
structurally impossible for one context window (more units than a lead model
can hold summaries of). Below that line, the direct agent is the better tool —
simpler, cheaper, more mature.

## Work categories that fit

### 1. Broad parallel audits and sweeps

Many independent targets, one shared doctrine, machine-checkable coverage.
The graph is the deliverable: findings anchored to facts with evidence links,
deduplicated, queryable.

- Security posture sweep across a fleet of hosts/repos — one intent per host,
  a scanner or checklist command as the prover. Shipped example:
  [`examples/repo-audit`](../examples/repo-audit) — six parallel audit
  dimensions with `file:line`-cited findings and a deterministic
  `audit-check` prover that validates every citation against the files on
  disk.
- Compliance mapping — one intent per control per system, judge prover
  against the control rubric, findings report the gaps.
- Dependency/license/CVE audit of a large monorepo or an organization's
  repos — one intent per package, `command` provers pin exact versions.

### 2. Multi-target creation with a hard verifier

Bulk work where each unit has a mechanical oracle (usually CI). One intent per
unit; the prover is the existing test suite or compiler.

- Bulk migrations (API rename across 200 files/packages, framework port) —
  prover: `test-parser` over the suite, fail-to-pass baseline.
- Porting a library to a new language/platform, one module per intent —
  prover: `command` (build + test per module).
- Test backfill — one intent per untested package, prover: coverage delta or
  the new tests passing.

### 3. Deep research with source verification

Many independent questions, each requiring retrieval + synthesis, each
answer verifiable against its sources. Wire MCP search/fetch tools into the
pack; use a judge prover with a source-citation rubric so synthesis without
sources cannot close a goal.

- Competitive/landscape surveys (N products × M criteria — a grid, not a page).
- Due-diligence files: one intent per subject entity, facts carry source
  evidence links, findings are the conclusions.
- Standards/regulation mapping: one intent per clause family, judge prover on
  the rubric, every claim anchored to a quoted source.

### 4. Long-horizon stateful programs

Work that outlives any single context window and changes state over days.
Restart survivability is structural: claims, intents, and coverage live in
SQLite with boot reconciliation, so killing the process loses nothing.

- Incremental hardening campaigns (fix the top-N reliability issues, week
  over week, coverage tracked on the graph).
- Standing monitoring + response (scheduled sweeps → findings → triage
  intents → verified fixes).
- Security campaigns in the original ARTEX shape: recon → exploit → report,
  where state accumulates in the evidence graph across sessions.

### 5. HITL-steered campaigns

Any of the above, run with a human in the loop. Chat has two channels: `main`
(a full-capability assistant session over the run's tools, holding
`steer_work`/`kill_work` while a run is live) and `planner` (a hint injected
into the next planner wake as `HUMAN HINT`). Intents can be paused, messaged
(`POST /api/tasks/:id/intents/:id/messages` after pause), and resumed; a
settled task auto-resumes from the main channel when you send a new message.

- A red-team engagement where the operator steers priorities mid-campaign
  without stopping the worker pool.
- A hardening campaign where the lead reviews findings daily and nudges the
  planner toward the next tranche.

## Anti-patterns — what NOT to run here

- **One-shot questions, quick edits, small scripts.** Direct chat or Claude
  Code. The engine's fixed floor makes this strictly worse.
- **Tight read-modify-write loops on one file or one hot context.** The units
  share context; a single session is faster and cheaper than graph round-trips.
- **Units with no verifier.** If nothing can check a unit's completion, the
  termination gate degrades to judgment, and you pay judge calls for a verdict
  you don't trust. Either add a checkable criterion or use a direct agent with
  your own review.
- **Trivial units.** One tool call per unit: per-intent session cost dominates.
  Batch units until each is meaty (10+ tool calls) or don't use the engine.
- **Exploratory debugging with unknown shape.** The planner commits to intents;
  a meandering single-threaded investigation is what Claude Code is good at.
- **Latency-sensitive interactive work.** Planner rounds + worker pools + proof
  passes are slower than one session; this engine buys reliability and scale,
  not speed.
- **Anything needing sub-10× value/cost ratio at low unit count.** The math
  doesn't close.

## The "is my task a fit?" checklist

Answer each; score at the end.

1. Can I state the goal as acceptance criteria a prover could check?
   (command / test-parser / judge rubric) — **No → stop.**
2. Does the work decompose into units that don't share a live context? —
   **No → stop** (use a direct agent).
3. Is each unit ~10+ tool calls of real work? — **No → batch units up, or
   stop.**
4. Is there a verifier per unit that runs without a human? — **No → stop**, or
   restate the goal until there is one.
5. Is the campaign **50+ units**, **multi-day**, or **per-unit value ≫ 10× a
   single-agent session**? — **No → stop** (Claude Code/Codex is the better
   tool here, honestly).
6. Do I want the deliverable as a queryable evidence graph (facts → findings
   with evidence links), or is a chat transcript enough? — Transcript-only
   needs are usually cheaper served directly.

Four or more "yes" on 1–5 → run it here. Any "no" on 1 or 4 → fix the task
shape first, or don't run it here at all.

## Where to go next

- [positioning.md](positioning.md) — why the engine wins where it wins
  (the four structural properties, with code-level evidence).
- [../README.md](../README.md) — quickstart and architecture.
- [design/01-pack-spec.md](design/01-pack-spec.md) — authoring a pack
  (schema, provers, guard rules) for your domain.
- [guides/wizard.md](guides/wizard.md) — generating a draft pack with the
  wizard or the interview agent, then passing the `artex verify` gate.
