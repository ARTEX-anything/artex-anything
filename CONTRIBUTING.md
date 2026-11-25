# Contributing

Thanks for looking at ARTEX-anything. Short rules, no bureaucracy:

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
- **webui i18n (forward-looking):** no hardcoded user-facing strings outside `webui/messages/` —
  the UI is bilingual (en/zh) from day one, and CI will grep-lint for violations.

The whole repository is AGPL-3.0; by contributing you agree your contributions are licensed
under it as well. See the README License section for provenance rules (`webui/` copied files
must be recorded in `webui/PROVENANCE.md`).
