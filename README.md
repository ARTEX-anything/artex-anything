# ARTEX-anything

> A generalizable autonomous multi-agent engine: you give it a goal, a planner decomposes it into
> intents, ephemeral workers execute and record facts on a persistent graph, and completion is
> *proven* against evidence — not self-reported.

<!-- Badges: replace the slug with the real repository once published. -->

[![CI](https://github.com/artex-anything/artex-anything/actions/workflows/ci.yml/badge.svg)](https://github.com/artex-anything/artex-anything/actions/workflows/ci.yml)

<!-- Screenshots: TBD — landing with the web UI (webui/), see Status. -->

ARTEX-anything generalizes the architecture of [ARTEX](https://github.com/Autumn-27/ARTEX) — the
Baidu "Agent+" attack-defense challenge champion for LLM multi-agent autonomous pentesting — into a
domain-independent engine. ARTEX demonstrated that agent *architecture*, not model size, drives
capability; this project extracts that architecture from pentesting and makes every
domain-specific piece pluggable via a **declarative domain-pack system**. The first pack is
**software development** (`examples/dev`), where the test suite provides a hard success oracle.

## Quickstart

Prerequisites:

- **Go 1.26+** (the only hard requirement; everything below works with no Node, no cgo, no Docker).
- Optional: **Node.js** — only needed to build the web UI once `webui/` lands.
- An LLM provider credential (see configuration emitted by `artex init`; secrets stay in
  environment variables, never in the config file).

```bash
# 1. Install (binaries will also land in GitHub Releases once published)
go install github.com/artex-anything/artex-anything/cmd/artex@latest

# 2. Seed ~/.artex with the bundled dev pack and a starter config
artex init

# 3. Run the golden example: the engine autonomously fixes the bundled
#    tinyrepo fixture (goal → planner intents → workers → proven completion)
artex run --goal "Make 'go test ./...' pass in the target repository."

# 4. Or drive it from a browser
artex serve   # first visit walks you through a setup password
```

The bundled `examples/dev/testdata/tinyrepo` is a tiny broken Go repository with failing tests;
the golden run terminates with `reason=goal_met` after the engine's edits make the suite pass.
On a real repository, point the pack's workspace at your checkout — see
`docs/guides/wizard.md` for pack authoring.

## Architecture

Three layers, one boundary: **agents are ephemeral, the persistent graph is eternal.**

| Layer | What it is | Domain-specific? |
|---|---|---|
| **norma SDK** | Agent harness: loop, tools, permissions, hooks, compaction, transcripts, MCP (`github.com/Autumn-27/norma`, Apache-2.0) | No — used as-is |
| **Engine** (`engine/`) | Event-driven planner/worker loop, intent frontier, persistent todolist, cold-graph digests, trace memory, evidence store, guard/approval gate, LLM pool, SQLite store (CGO-free) | No — clean-room generalization of ARTEX's documented semantics |
| **Domain pack** (`examples/dev`, `pack/`) | Entity graph vocabulary, node semantics, tools, prompts, judge policy, **prover** (evidence-based completion), enrichment, tuning | **Yes — this is the pack** |

A run proceeds in one loop: **goal → planner intents → workers execute tools and record facts →
autoProve runs the pack's prover against the evidence → all goals met → done.** Termination is
evidence-based (`prove_goal` links a fact to a goal), never a bare LLM assertion.

### The four-phase build, compressed

1. **DomainPack interface** — engine/pack boundary with reserved vocabularies
   ([design + decision record](docs/design/00-domainpack.md)).
2. **Generic engine + dev pack** — the full loop validated end-to-end on the tinyrepo golden task,
   zero pentest vocabulary anywhere ([port map](docs/design/02-architecture.md)).
3. **Setup wizard** — questionnaire → draft pack → validation → human review
   ([author's guide](docs/design/01-pack-spec.md), [wizard guide](docs/guides/wizard.md)).
4. **Agentic onboarding** — describe the domain in one sentence; an LLM surveyor fills the same
   frozen answers schema, a rubric-driven judge prover grades candidate packs, and `verify` runs
   L0 structural → L1 prover-build → L2 a real engine golden run ("review the diff, not the artifact").

| Documentation | Contents |
|---|---|
| [00-domainpack.md](docs/design/00-domainpack.md) | DomainPack interface, decision record, reserved vocabularies |
| [01-pack-spec.md](docs/design/01-pack-spec.md) | Pack directory layout, `pack.yaml` reference, variables & secrets, validation |
| [02-architecture.md](docs/design/02-architecture.md) | ARTEX module → engine module mapping, DB schema strategy |
| [03-server-api.md](docs/design/03-server-api.md) | HTTP/SSE API contract (lands with the server stage) |
| [docs/guides/wizard.md](docs/guides/wizard.md) | Building a pack with the wizard or the interview agent |

## Domain packs

A pack is a declarative bundle that turns the generic engine into a domain expert:

- **Entity graph** — pack-declared node kinds and entity types become SQL schema; the engine
  derives graph tools from the kind vocabulary automatically.
- **Provers** — evidence-based completion checks (built-in YAML templates or a Go `Prover`;
  the dev pack's judge prover grades weighted per-criterion verdicts).
- **Tools** — `mcp`, `cli`, `inprocess`, or `override` of an engine tool; one special slot, the
  *verified mutation tool*, pairs edits with a post-condition check.
- **Prompts, policies & tuning** — planner/worker prose, judge doctrine, and every engine
  constant as pack config (ARTEX's hardcoded values are the defaults).

Start from [`examples/dev`](examples/dev) (software development), the survey exemplars in
[`examples/surveys`](examples/surveys), or generate a new pack by interview — see
[docs/guides/wizard.md](docs/guides/wizard.md).

## Development

```bash
scripts/verify.sh   # the local gate: tracked-binary check, gofmt, vet, build, tests
scripts/build.sh    # CGO_ENABLED=0 release matrix (windows/amd64, linux/amd64+arm64, darwin/arm64)
```

CI ([.github/workflows/ci.yml](.github/workflows/ci.yml)) runs the same checks on Linux plus
`staticcheck` and `go test -race`. The design machine has no C toolchain, so `-race` is CI-only.

See [CONTRIBUTING.md](CONTRIBUTING.md) before opening a PR.

## Status

- [x] DomainPack interface + pack spec + engine port map (design docs)
- [x] Generic engine validated end-to-end on the dev-pack golden task
- [x] Setup wizard + agentic interview onboarding + judge prover + pack verification
- [x] Hardening sweep (goroutine-leak and event-drop fixes, guard evaluator, store hardening,
      bounded diffs, judge JSON extraction)
- [ ] **In progress — this stage:** consolidated `artex` CLI (`init` / `run` / `wizard` /
      `interview` / `verify` / `serve`), config layer, HTTP/SSE server with JWT auth and an
      approval queue, release automation
- [ ] Web UI (`webui/`, Next.js) — a full mirror of ARTEX's frontend, adapted to the generalized
      API, bilingual en/zh; lands after the server contract freezes

## License

The whole repository is licensed under the **GNU Affero General Public License v3.0**
([LICENSE](LICENSE)).

- **Provenance:** the engine (`engine/`, `pack/`, `wizard/`) is written **clean-room against
  ARTEX's documented semantics** — its behavior derives from ARTEX's documented design, not from
  copied Go code. The web UI (`webui/`) is different: its files **are** adapted from ARTEX's
  frontend, and every copied file is listed with its source path in
  [webui/PROVENANCE.md](webui/PROVENANCE.md) (AGPL-compliant, since this repo is AGPL-3.0 too).
- **Credits:** [ARTEX](https://github.com/Autumn-27/ARTEX) (Autumn-27) for the architecture this
  project generalizes, and the [norma SDK](https://github.com/Autumn-27/norma) (Apache-2.0) for
  the agent harness.
