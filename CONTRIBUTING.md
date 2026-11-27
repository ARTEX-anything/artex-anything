# Contributing

Thanks for looking at ARTEX-anything. This is a multi-agent **campaign
orchestration engine**, not a general-purpose agent harness — its value is a
small set of structural claims (bounded planner context at breadth,
verification-gated termination, restart survivability, evidence-graph
deliverables; see [docs/positioning.md](docs/positioning.md) for the full
analysis and [docs/fit-guide.md](docs/fit-guide.md) for what this engine is
and is not for). Contributions that strengthen those claims matter most:

- **Engine claims + tests** — a change to the planner context budget, the
  prover gate, or boot reconciliation should keep (or add) the test that pins
  the claim. If a claim in `docs/positioning.md` is code-backed, the pointer
  names the test; keep both honest.
- **Domain packs with acceptance gates** — a new pack should pass
  `artex verify` (L0/L1 at minimum, L2 with a real workdir when the pack
  claims a runnable oracle). A pack whose prover can be satisfied vacuously
  makes `goal_met` meaningless; write provers that fail loudly.
- **Benchmarks** — measured cost/latency numbers per task shape (the engine
  journals token usage per run; see `GET /api/tasks/:id/usage`). Claims about
  cost profile should come with a reproducible measurement, not an estimate.

Short rules, no bureaucracy:

- **No DCO or sign-off required.**
- **Every bug fix carries a regression test** that fails without the fix and passes with it.
  The test suite is the project's contract (`scripts/verify.sh`, CI with `-race` on Linux).
- **No unwrapped panics** in library or engine code — return errors; panic only for true
  programmer-error invariants, and never across an API boundary.
- **Run `scripts/verify.sh` before pushing.** It is the same gate as CI (minus `-race`, which
  is CI-only because it needs cgo).
- **Commit style:** short imperative subject, optional body explaining why. Existing examples:
  `CP2: hardening sweep complete (A1-A4)`, `feat(engine): ...` — conventional-ish prefixes
  (`feat:`, `fix:`, `docs:`, `ci:`) are welcome; consistency with the log matters more than
  the exact prefix.
- **Scope discipline:** keep PRs focused; design changes start as a short note in
  `docs/design/` before code.
- **webui i18n:** no hardcoded user-facing strings outside `webui/messages/` —
  the UI is bilingual (en/zh) from day one, and CI grep-lints for violations.

The whole repository is AGPL-3.0; by contributing you agree your contributions are licensed
under it as well. See the README License section for provenance rules (`webui/` copied files
must be recorded in `webui/PROVENANCE.md`).
