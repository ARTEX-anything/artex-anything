# Wizard guide: from questionnaire to reviewed domain pack

The setup wizard turns a short questionnaire into a **draft domain pack**, validates the draft with `pack.ValidatePack`, and hands it to you for review. Nothing runs autonomously until a human has read the generated pack.

- **Phase 3 (this guide)**: the *static* wizard — a deterministic questionnaire (interactive prompts or an answers file) → deterministic templating → validation → human review. No LLM is involved in generation.
- **Phase 4 (not built yet)**: the *agentic* interview — an agent asks the questions and fills in the **same `wizard.Answers` schema**, then adds a golden-task smoke test that runs the generated pack against its own provers before presenting the diff for review. Because the schema is frozen in Phase 3, an answers file written today keeps working in Phase 4.

The answers schema is the contract `wizard/answers.go` (`apiVersion: artex-anything.dev/survey/v1alpha1`). It is deliberately YAML-serializable so a wizard session can be saved, reviewed as a diff, edited by hand, and replayed.

## CLI usage

```bash
# Interactive: answer the questionnaire prompt by prompt.
go run ./cmd/wizard

# Non-interactive: replay (or hand-edit) an answers file.
go run ./cmd/wizard -answers examples/surveys/content-marketing.yaml -out my-pack
```

Flags:

| Flag | Meaning |
|---|---|
| `-answers` | path to an answers YAML file (see `examples/surveys/` for complete examples) |
| `-out` | output directory for the generated draft pack |
| `-yes` | accept validation warnings and write the pack without the interactive confirm |

Generation is deterministic: the same answers always produce the same pack. The draft is validated (`pack.ValidatePack`) before it is written; anything the validator flags is reported, not silently written.

Try the shipped demo answers:

```bash
go run ./cmd/wizard -answers examples/surveys/content-marketing.yaml -out /tmp/demo-pack
```

## The review checklist — and why each item matters

The wizard output is a *draft*. Before first run, walk this list:

1. **dedupKey realism** — the `dedupKey` of each entity becomes the identity rule (and, downstream, the uniqueness constraint) of the ground-truth graph. Ask: "in the real domain, do two records with the same values of these fields really mean the same thing?" `campaign: [platform, campaign_id]` does; `audience_segment` does not — that is why fuzzy entities declare `softIdentity: true` instead (advisory dedup, no hard identity). A wrong dedupKey silently merges or duplicates the blackboard and every coverage metric on top of it.
2. **Prover exit-code contract** — for `proverKind: command`, `passWhen: exitZero` means the command's *exit code* is the acceptance verdict; stdout is evidence, not truth. The command must therefore be a real oracle that fails loudly (`make check`), not something that exits 0 when it cannot run. If the goal is judgment-shaped ("the analysis is good enough to act on") there is no exit code — use `proverKind: judge` and expect to edit the generated rubric stub (item: guard/rubric below). A prover that can be satisfied vacuously makes `goal_met` meaningless.
3. **Tool safety** — every tool is exposed to autonomous workers with bypass permissions. The command list defines what the engine *can* do unattended. Two rules from the demo answers: never wire an external-effect action (publishing, deploying, sending) as a tool — the pack stops at the last safe step (draft, not publish); and prefer read-shaped commands (`analytics-cli report`) over mutating ones.
4. **Guard coverage** — `denyPatterns` are hard refusals, `askPatterns` pause for a human. They match on tool input (substring or regex). Cover the destructive primitives of *your* domain (`rm -rf`, `DROP TABLE`, force-pushes), and put anything that leaves the machine (network fetches — `curl`, `wget`) on `ask`, not deny: the point is a human decision, not a silent block. Deny patterns are a safety net, not a sandbox; the tool list (item 3) is the real boundary.
5. **Language match** — `domain.language` controls the language of the generated prompt doctrine (`en` or `zh`); generated doctrine content comes from role templates, not free-form user text. Keep it matching the language your operators will review prompts in — a doctrine nobody on the team can read is an unaudited doctrine.

## What a generated pack contains

The draft is a standard pack bundle (layout reference: `docs/design/01-pack-spec.md`):

```
my-pack/
├── pack.yaml          # manifest: identity, domain entities, roles, tools, provers,
│                      # guard rules, tuning, variables — all from your answers
├── prompts/
│   ├── planner.md     # generated doctrine (language per domain.language) — EDIT-ME
│   └── worker.md      # generated doctrine — EDIT-ME
└── policies/
    └── <prover>-rubric.md   # only for proverKind: judge — a stub, EDIT-ME
```

Everything in it traces to an answers field; nothing is invented. `values.yaml`, `skills/`, `mcp.json` are *not* generated — add them by hand if the domain needs them.

## What to edit by hand after generation

- **Rubric (judge provers)** — `policies/*-rubric.md` is a stub. Write the actual acceptance criteria; the judge prover scores agent output against it verbatim. An unedited stub makes `goal_met` a rubber stamp. (Phase 4 adds a prover smoke test that would catch this; in Phase 3 it is on you.)
- **Prompt doctrine tuning** — `prompts/planner.md` / `prompts/worker.md` carry domain doctrine (how to explore *this* domain, what evidence looks like, what never to do). The generated text is a competent baseline from the role templates; sharpen it with the specifics only you know (naming conventions, report formats, landmines).
- **Guard patterns** — the generated deny/ask lists are exactly your answers. Re-read them against the final tool list: patterns that made sense in the abstract may miss the concrete commands you wired (and vice versa).
- **`requires.engine`, `version`, `license`** — identity fields the wizard fills conservatively; confirm them.

Then run the pack through validation again if you touched `pack.yaml`, and only then take it to `go run ./cmd/golden -goal "..."` for a first supervised run.

## Phase boundary

| Capability | Phase |
|---|---|
| Questionnaire (interactive + answers file), deterministic generation, `ValidatePack`, human review | **3 — done** |
| Agentic interview producing the same `wizard.Answers` | 4 |
| Golden-task smoke test against the pack's own provers before review | 4 |
| Prover rubric co-drafting | 4 |
