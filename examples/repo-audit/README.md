# repo-audit — an evidence-linked repository audit pack

The second shipped example pack (alongside
[examples/dev](../dev), the software-development exemplar). Where dev
showcases a *write* campaign (fix, build, test), repo-audit showcases the
engine's breadth shape: **N independent audit dimensions as parallel worker
intents**, every observation anchored to **file:line evidence**, and a
**fully deterministic acceptance gate** — the origin goal proves through a
command prover that runs a checker script, never an LLM judge.

Clone this pack and adapt the dimension list, doctrine, and checker to run
your own audit campaign (dependency audit, licensing audit, migration
readiness — any axis that decomposes into independent read-mostly passes
over a repository).

## What it audits

One campaign covers six dimensions (each one worker intent, dispatched in
parallel batches of up to 4 — see the planner doctrine):

| Dimension | Looks for |
|---|---|
| `dependency-hygiene` | outdated/vulnerable pinned dependencies, missing integrity files |
| `error-handling` | swallowed errors, missing guards, no timeouts on I/O |
| `test-coverage` | untested execution paths, missing per-package tests |
| `documentation-accuracy` | README/docs claims contradicted by the code (facts `--contradicts-->` the doc claim) |
| `security-patterns` | hardcoded secrets, unsafe TLS, dangerous calls |
| `dead-code` | unreferenced symbols, unused constants, unreachable branches |

Dimensions are data, not code: rescope the list by editing the planner
doctrine and the goal criteria — the acceptance checker verifies *whatever
dimensions the manifest declares*, not a hardcoded six.

## Campaign shape

1. The **planner** dispatches the dimension intents in parallel batches
   (independent deliverables: one manifest fragment + one report section
   per dimension), then — only after they settle — one **assembly intent**
   that renders the final report.
2. Each **worker** audits read-only, records graph **facts** (evidence +
   confidence) and **findings** (title, severity, file, line), and writes:
   - `{{ARTIFACTS_DIR}}/audit-manifest/<dimension>.json` — the structured
     fragment (facts, findings, `repo_root`, `report_path`);
   - `{{ARTIFACTS_DIR}}/sections/<dimension>.md` — the report section, with
     every fact/finding cited literally as `path:line`.
3. The assembly worker concatenates the sections into the deliverable —
   **`REPORT.md` at the repository root** by default — plus a short header.
4. The planner calls `prove_goal`; `goalTemplate.autoProve: true` runs the
   `audit-check` command prover, and the verdict becomes a fact. The run
   settles `goal_met` only when the checker exits 0.

## The acceptance prover (`testdata/auditcheck`)

`provers: audit-check` is a `command` prover (`passWhen: exitZero`) running:

```
go run github.com/artex-anything/artex-anything/examples/repo-audit/testdata/auditcheck
```

The checker receives no arguments — it reads the environment (`ARTIFACTS_DIR`,
the same directory the worker prompts render) and the worker-written
manifest fragments, then verifies, deterministically:

- exactly one manifest fragment per declared dimension, each carrying
  `repo_root` (and optional `report_path`, default `REPORT.md`);
- the report file exists and contains a `##` section per dimension
  (heading matching is punctuation/case-insensitive, so
  `## Security Patterns` matches `security-patterns`);
- every dimension has at least one fact, and every fact and finding cites
  `file:line` where the file **exists under `repo_root`** and the line is
  **within the file** (evidence is checked against disk, not taken on
  trust);
- each citation string appears in that dimension's report section;
- every finding severity is one of `info|low|medium|high|critical`.

Any violation prints one `FAIL:` line (the tail becomes the planner-visible
verdict summary) and exits 1 — the goal stays open and the planner
dispatches a repair intent scoped to the named problem.

## Running a campaign

Against the shipped fixture (a deliberately flawed Go module with 2–3
planted issues per dimension — see the KNOWN ISSUE comments in
`testdata/tinyrepo/`):

```sh
artex run -pack examples/repo-audit \
  -goal "Audit this repository: REPORT.md at the repo root must cover all \
six dimensions and every finding must carry file:line evidence."
```

(`-workdir` defaults to `<pack>/testdata/tinyrepo`.) Against any target
repository:

```sh
artex run -pack examples/repo-audit -workdir <target-repo> -goal "..."
```

Workers need read access to the target and a Go toolchain on PATH (for
`repo_packages` / `go list` inventory and the prover's `go run`). The guard
rules deny history mutation and network fetches; writes outside
`REPORT.md` and the artifacts dir require approval.

## Agentic generation

This pack is now also the few-shot exemplar for audit-style *generation*:
`artex interview -description "audit this repo for X, Y, Z"` (and the static
wizard via `examples/surveys/repo-audit.yaml`) ground the generated survey on
this pack's shape — the six entity types with their dedup keys, the
deterministic `audit-check` command prover, the read-only inventory tool,
and the deny-only read-mostly guard. The survey distillation generates this
pack's SHAPE, not a byte-identical copy: not everything the shipped pack
declares (extra relations, finding states, metrics, role phases, guard tool
breadth, the `plannerWakePolicy`) is expressible in the survey schema — the
deltas are documented in the exemplar's header comments, and cloned packs
repoint the prover command at their own checker.

One limitation to know about: `artex verify`'s review diff compares a
generated pack against the dev exemplar by default (single hardcoded
exemplar selection), so an interview-generated audit pack should be diffed
manually — or reviewed via its `REVIEW.md` — rather than expected to match
dev.

## Acceptance gate status

- **L0 structural + L1 provers build: PASS** —
  `go run ./cmd/artex verify -pack examples/repo-audit -exemplar - -level 1`.
- **L2 (golden run) is the live gate** and needs a live LLM provider, so it
  is not exercised by a plain checkout: run
  `artex verify -pack examples/repo-audit -level 2 -workdir examples/repo-audit/testdata/tinyrepo`
  with `ARTEX_API_KEY` (or your provider config) set. PASS means a real
  campaign against the fixture settled `goal_met` with the checker verdict
  on the graph.

Note the L2 invocation runs from a checkout of this repository: the prover
command references the checker by its module path, so the process running
`artex` must be inside a module that provides
`github.com/artex-anything/artex-anything` (this checkout). Cloned packs
should point the `audit-check` prover command at their own checker location.

## Known limitations

- **`go run` for the checker** means acceptance requires a Go toolchain on
  the machine running `artex` (the engine itself is Go, so this is the
  same guarantee the dev pack's `go build`/`go test` provers make).
- The checker validates **structure and citation resolvability**, not
  correctness of the claims: "line 12 is bad" is verified to *exist* and to
  be *cited*, not to be a real issue. Human triage of the findings (the
  `triaged`/`wontfix`/`fixed` finding states) is where judgment enters.
- Concurrent workers write disjoint fragment files by design; the assembly
  step is the single writer of `REPORT.md`. Don't dispatch two assembly
  intents.
- Non-Go target repositories work (the checker reads plain files), but the
  `repo_packages` inventory tool degrades to a `go list` error — workers
  fall back to the built-in Grep/Glob/LS tools.
