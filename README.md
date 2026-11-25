# ARTEX-anything

A domain-adaptable autonomous agent system, generalized from [ARTEX](https://github.com/Autumn-27/ARTEX) — the Baidu "Agent+" attack-defense challenge champion (LLM multi-agent autonomous pentesting). ARTEX demonstrated that agent *architecture* — not model size — drives capability. This project extracts that architecture from pentesting and makes every domain-specific piece pluggable.

## The thesis

ARTEX's power comes from a layered architecture where **agents are ephemeral and the blackboard is eternal**:

| Layer | What it is | Domain-specific? |
|---|---|---|
| **norma SDK** | Agent harness: loop, tools, permissions, hooks, compaction, transcripts, MCP | No — used as-is (`github.com/Autumn-27/norma`) |
| **Engine** | Event-driven planner/worker loop, intent frontier, persistent todolist, cold-graph digests, trace memory, evidence store, approval gate, LLM pool | No — ported from ARTEX with parameters lifted to interfaces |
| **Domain pack** | Entity graph, node semantics, tools, prompts, skills, judge policy, **prover**, enrichment jobs, tuning | **Yes — this is the pack** |

## Status: Phase 2 — generic engine, validated end-to-end

- [x] Research: ARTEX variability surface, norma v0.4.3 API, pack-format precedents, dev-domain requirements (Nov 2026)
- [x] `docs/design/00-domainpack.md` — DomainPack interface + decision record
- [x] `docs/design/01-pack-spec.md` — pack.yaml author's guide
- [x] `docs/design/02-architecture.md` — engine port map (+ implemented-layout section)
- [x] `schema/pack.schema.json` — validation schema
- [x] `pack/` — Go types + Prover interface (tested: `pack/validate_test.go`)
- [x] `examples/dev/` — first domain pack (software development)
- [x] **Phase 2: generic engine + hand-built dev pack, validated end-to-end.** The golden task runs the full loop (goal → planner intents → worker facts → autoProve) and terminates with `reason=goal_met` on a real repository — zero pentest vocabulary anywhere. Engine loop (`engine/loop`), graph tools (`engine/graphtools`), provers (`engine/provers`), and the SQLite store (`engine/store/sqlite`, CGO-free) are implemented and tested: ~70 tests green via `scripts/verify.sh` (the quality gate mirrored by GitHub Actions CI, including a CI-only `-race` run). Run it: `go run ./cmd/golden -goal "..."` (see `cmd/golden/main.go`). Where the code lives: `docs/design/02-architecture.md` → "Implemented layout (Phase 2)".
- [x] **Phase 3: static setup wizard (questionnaire → draft pack → ValidatePack → human review)** — done-if-green: the answers contract (`wizard/answers.go`), demo answers (`examples/surveys/`), user guide (`docs/guides/wizard.md`), and the `cmd/wizard` generator are landing together; when green, try it: `go run ./cmd/wizard -answers examples/surveys/content-marketing.yaml -out /tmp/demo-pack` (see `docs/guides/wizard.md`).
- [x] **Phase 4: agentic onboarding — verified end-to-end.** `cmd/interview` (LLM surveyor fills the frozen `Answers` schema; question policy generated from `wizard.Questions()` so prompt and CLI cannot drift; exemplar-grounded; non-interactive mode defaults from exemplars), the rubric-driven **judge prover** (`engine/provers/judge.go` — weighted per-criterion verdicts, strict-JSON contract, input-trust boundary, inconclusive-never-pass), and `cmd/verify-pack` (L0 structural → L1 provers build → L2 a real engine golden run; diff-vs-exemplar presentation: "review the diff, not the artifact"). Live demo: one-sentence description → generated `go-bugfix` pack → L2 `goal_met`, engine fixed the target repo.

## Documentation

| Doc | Contents |
|---|---|
| [DomainPack design](docs/design/00-domainpack.md) | Interfaces, decision record (each choice tied to evidence), reserved vocabularies |
| [Pack spec](docs/design/01-pack-spec.md) | Directory layout, pack.yaml reference, variables & secrets, validation |
| [Architecture & port map](docs/design/02-architecture.md) | ARTEX module → engine module mapping, DB schema strategy, phases |

## Why software development is the first pack

It is the only non-security domain with a **hard, free success oracle** (the test suite). That exercises the full loop including `prove_goal`, coverage, and the prover interface — and the hand-validated dev pack becomes the few-shot exemplar for the Phase-4 setup agent (see the sequencing decision in `docs/design/00-domainpack.md`).

## License

Resolved (2026-11-26; see `docs/design/00-domainpack.md` §7): norma is Apache-2.0. ARTEX itself is AGPL-3.0; the engine is written **clean-room against ARTEX's documented semantics** (the port map describes behavior, not copied code), so AGPL obligations do not attach to ARTEX-anything. If engine code is ever copied verbatim from ARTEX, revisit.
