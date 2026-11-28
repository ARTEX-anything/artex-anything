<div align="center">

# ARTEX-anything

### Run a repo-wide engineering campaign. See what passed, what failed, and the evidence for each result.

An open-source Go engine that coordinates workers through SQLite and lets each domain define
what counts as done. Generalized from [ARTEX](https://github.com/Autumn-27/ARTEX), the Baidu
"Agent+" champion for autonomous LLM pentesting.

[![CI](https://github.com/artex-anything/artex-anything/actions/workflows/ci.yml/badge.svg)](https://github.com/artex-anything/artex-anything/actions/workflows/ci.yml)
![License](https://img.shields.io/badge/license-AGPL--3.0-blue)
![Go](https://img.shields.io/badge/Go-1.26%2B-00ADD8)

</div>

---

## Screenshots

> Captured from the running console in demo mode (`?mock=1` — a full simulated campaign, no LLM key).

| Dashboard (campaign overview, token splits, activity) | Tasks |
| :---: | :---: |
| ![Dashboard](docs/screenshots/dashboard.png) | ![Tasks](docs/screenshots/tasks.png) |

| Task detail — overview / result verdict | Sessions — per-channel and per-intent views |
| :---: | :---: |
| ![Detail](docs/screenshots/detail.png) | ![Sessions](docs/screenshots/sessions.png) |

| Exploration graph (goals → intents → facts → verdicts) | Findings (evidence-linked) |
| :---: | :---: |
| ![Graph](docs/screenshots/graph.png) | ![Findings](docs/screenshots/findings.png) |

| MCP registry (user servers + health probes) | Guard approvals (persisted queue) |
| :---: | :---: |
| ![MCP](docs/screenshots/mcp.png) | ![Approvals](docs/screenshots/approvals.png) |

| LLM configuration | Live logs |
| :---: | :---: |
| ![LLM](docs/screenshots/llm.png) | ![Logs](docs/screenshots/logs.png) |

---

## Why: engineering campaigns you can inspect and resume

Claude Code, Codex, and Devin already delegate parallel work well. ARTEX-anything is built for
the harder question that comes *after* the agents have worked:

> Which units are actually finished? Which need a decision? If I stop this on Friday, can someone
> else pick it up on Monday?

Every goal, fact, and verdict lives in a queryable SQLite graph. Acceptance checks are code you
version in a **pack** — not a model's judgment. A campaign that stops on Friday resumes on Monday
with its state, transcripts, and pending decisions intact.

| Alternative | Why someone picks it | When ARTEX-anything earns its overhead |
|---|---|---|
| [Claude Code](https://code.claude.com/) | Interactive coding, subagents, parallel worktrees | The deliverable is a campaign record another engineer can query and continue |
| [Codex](https://developers.openai.com/codex/) | Parallel subagents, automations — a strong audit baseline | You want the domain's evidence requirements and acceptance checks versioned in a pack, reusable across targets |
| [Devin](https://docs.devin.ai/) | Managed ticket-to-PR execution, audit logs, APIs | You want to self-host the orchestration, own the evidence graph, and inspect how a campaign reaches a verdict |
| **An agent CLI + script + CI** | Cheap, easy, excellent when the worklist and checks are known upfront | Findings change what gets dispatched next; a human steers a live run; tracking dozens of units has become its own project |

**Precise limits**, stated up front: verification gates success only when the pack declares
`autoProve` — a passing verdict is only as good as its check. Restart recovery is not exactly-once
for arbitrary external side effects. Local execution is not OS sandboxing — see
[SECURITY.md](SECURITY.md) for the privilege model. A measured "simple" 5-page site build cost
~515k output tokens here; for small work, a direct agent is the better tool
([full analysis](docs/positioning.md), [fit guide](docs/fit-guide.md)).

---

## Quick start — the tested path

Prerequisites: **Go 1.26+** and **Node.js** (both required for the embedded-UI build below; the
server itself is CGO-free).

```bash
git clone https://github.com/artex-anything/artex-anything
cd artex-anything

# build the web UI, then the server binary with the UI embedded
npm ci --prefix webui && npm run build --prefix webui
go build -tags embedui -o artex ./cmd/artex

# seed ~/.artex with the dev pack + starter config
./artex init

# start the console (walks you through a setup password on first visit)
./artex serve     # http://127.0.0.1:8787
```

Then: **Tasks → create** a campaign on the seeded dev pack — the bundled
`examples/dev/testdata/tinyrepo` fixture has failing tests, and the campaign ends
`reason=goal_met` after the engine's edits make the suite pass. Every page also renders a full
simulated campaign at `?mock=1` (no LLM key) — that is what the screenshots above show.

> Note: a plain `go build ./cmd/artex` (without `-tags embedui`) serves the **API only** — the
> console 404s. Use the embed build above, or `scripts/build.sh` for the full release matrix
> (windows/linux/darwin + SHA256SUMS).

### The self-audit — the system auditing its own code

Before tagging v1.0.0, we pointed the shipped [repo-audit pack](examples/repo-audit) at the
engine's own concurrency core. The headline finding was a timing bug we could explain to another
engineer: a worker could start connecting to a tool server while the engine was shutting down —
shutdown cleared the connection map, the worker returned and wrote to the nil map, crashing the
process. **Fixed and regression-pinned before the release** (finding and fix in
[docs/audit-findings-v1.md](docs/audit-findings-v1.md); regression test:
`TestMCPPoolEntryRaceWithClose` in
[engine/loop/mcp_user_test.go](engine/loop/mcp_user_test.go)). The audit also reported that same
bug three times — finding a defect and producing a usable engineering backlog are different jobs,
and both are shipped: [docs/audit-findings-v1.md](docs/audit-findings-v1.md) is the deduplicated,
status-tracked backlog (13 engine issues, 10 fixed with commits, 3 open with owners).

### Quick start — headless, no UI

```bash
artex init
artex run --goal "Make 'go test ./...' pass in the target repository." -json
```

### Quick start — audit a repository

```bash
# install the flagship example pack, then create a task with pack "repo-audit"
# pointed at any target — six audit dimensions run as parallel intents, every
# finding carries file:line evidence validated against disk. See
# examples/repo-audit/README.md.
```

### Quick start — one command, live campaign

```bash
scripts/demo-campaign.sh    # init → serve → campaign → settle → evidence summary
```

---

## Cost and survivability knobs (config only, no code)

| Knob | Where | Effect |
|---|---|---|
| `ARTEX_BASE_URL` / `ARTEX_API_KEY` / `ARTEX_MODEL` | env or config | LLM endpoint + model |
| `ARTEX_DATA_DIR` | env | relocates `~/.artex` (pack DBs, transcripts, app.db) |
| `ARTEX_SERVER_ADDR` | env | listen address (default loopback) |
| `ARTEX_WORKER_MODEL` | env | route worker-role calls to a cheaper model |
| `ARTEX_MAX_ROUNDS` | env | planner round budget for server campaigns (default 200) |
| `ARTEX_RESUME_ON_BOOT=0` | env | inspect-first recovery instead of auto-resume |
| `roles[].model` | pack.yaml | per-pack worker model (wins over the env) |
| `tuning.budgetTokens` | pack.yaml | task token cap → graceful prove-or-wrap-up settle |
| `tuning.workers` | pack.yaml | pool size (runtime setting overrides per launch) |

Usage rows carry per-role input/output/cache splits; input tokens the provider never reports are
**marked** (`input_tokens_reported:false`) — unknown is never counted as free.

---

## Making a pack for your domain

```bash
artex wizard                                    # deterministic questionnaire → draft pack
artex interview -description "audit repos for X" # agentic onboarding, exemplar-grounded
artex verify -pack my-pack -level 2 -workdir /srv/target
#   acceptance gate: L0 structure → L1 provers build → L2 golden run (PASS iff goal_met)
```

A pack is a versioned bundle: entity vocabulary, node semantics, tools, prompts, **provers**
(the acceptance oracle), guard rules, tuning. Ship it; anyone can run `artex verify` against it.
Guide: [docs/design/01-pack-spec.md](docs/design/01-pack-spec.md) ·
[docs/guides/wizard.md](docs/guides/wizard.md).

Interviews are **interactive from the UI**: the surveyor's clarifying questions appear on the
Packs page as an answerable card while the interview waits — answer, and it continues with your
input. Pack authoring: [docs/design/01-pack-spec.md](docs/design/01-pack-spec.md) ·
[docs/guides/wizard.md](docs/guides/wizard.md).

**Shipped packs:**
[`examples/dev`](examples/dev) — software-dev bugfix campaign (test suite as oracle) ·
[`examples/repo-audit`](examples/repo-audit) — flagship broad-audit campaign (six parallel
dimensions, disk-validated citations).

---

## System architecture

**Agents are ephemeral; the persistent graph is eternal.**

| Layer | What it is | Domain-specific? |
|---|---|---|
| **norma SDK** | Agent harness: loop, tools, permissions, hooks, compaction, transcripts, MCP | No — used as-is |
| **Engine** (`engine/`, `internal/`) | Event-driven planner/worker loop, CAS intent frontier, SQLite store (CGO-free), provers + judge memo, guard/approval gate, usage ledger, chat supervision, MCP clients | No |
| **Domain pack** | Entity vocabulary, node semantics, tools, prompts, **provers** (acceptance), guard rules, tuning | **Yes — this is the pack** |

A run: **goal → planner intents → workers execute tools and record facts → provers verify against
the evidence → every goal `met` → done.** Worker sessions are deterministic per intent, so
pause → human message → resume continues the same conversation, and a process restart resumes the
campaign. Findings wake the planner mid-flight; steer/kill correct course from the console.

Deep dive: [docs/design/02-architecture.md](docs/design/02-architecture.md) ·
[docs/design/00-domainpack.md](docs/design/00-domainpack.md).

---

## Documentation

| Document | Contents |
|---|---|
| [docs/positioning.md](docs/positioning.md) | Where this earns its overhead — measured floor, structural properties, comparisons, the proposed external benchmark |
| [docs/fit-guide.md](docs/fit-guide.md) | Practical decision aid: fit formula, work categories, anti-patterns, checklist |
| [docs/audit-findings-v1.md](docs/audit-findings-v1.md) | The v1.0.0 self-audit backlog: deduplicated, status-tracked findings from the engine auditing its own engine |
| [docs/audits/gin-v1.10.0/](docs/audits/gin-v1.10.0/) | Live external audit of gin v1.10.0 — the campaign report as generated, an adversarial errata, and a second independent audit of the same commit |
| [docs/design/01-pack-spec.md](docs/design/01-pack-spec.md) | Pack layout, `pack.yaml` reference, `mcp.json`, deferred tools & skills |
| [docs/design/03-server-api.md](docs/design/03-server-api.md) | HTTP/SSE API contract (pinned by a route-list test) |
| [SECURITY.md](SECURITY.md) | Privilege model, trust boundaries, hardening guidance |

## Development

```bash
scripts/verify.sh   # the local gate: gofmt, vet, staticcheck, build, tests, UI-staging freshness
scripts/build.sh    # CGO_ENABLED=0 release matrix (windows/linux/darwin) + SHA256SUMS
```

CI runs the same checks on Linux plus `go test -race` and the webui gates (biome, tsc, CJK lint).
See [CONTRIBUTING.md](CONTRIBUTING.md).

## License & disclaimer

The whole repository is licensed under the **GNU Affero General Public License v3.0**
([LICENSE](LICENSE)).

- **Provenance:** the engine is written clean-room against ARTEX's documented semantics; any Go
  file with ARTEX-derived code is listed in [PROVENANCE_GO.md](PROVENANCE_GO.md). The web UI is
  adapted from ARTEX's frontend — every copied file is listed in
  [webui/PROVENANCE.md](webui/PROVENANCE.md).
- **Credits:** [ARTEX](https://github.com/Autumn-27/ARTEX) (Autumn-27) for the architecture this
  project generalizes, and the [norma SDK](https://github.com/Autumn-27/norma) (Apache-2.0) for the
  agent harness.
- **Disclaimer:** this engine runs LLM-driven workers with real tool access (shell, file edits,
  MCP) against the targets you point it at. It does not sandbox execution at the OS level — run it
  against throwaway/authorized targets, bound the server to loopback, use guard rules for
  dangerous calls, and cap spend with `budgetTokens`. See [SECURITY.md](SECURITY.md).
