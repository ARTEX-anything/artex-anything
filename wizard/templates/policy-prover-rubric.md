# Rubric: {{.Domain.Name}} goal judge (EDIT-ME stub)

> **EDIT-ME**: this rubric was generated as a structured starting point from
> the wizard answers. Before the pack is used for real work, replace the
> criteria below with the domain's actual quality bar, keeping the
> scoring/verdict/output-contract shape (the engine and prompt doctrine
> consume that shape). A rubric that still says EDIT-ME is not done.

You are judging whether completed work satisfies the goal it was dispatched
for, in the {{.Domain.Name}} domain: {{.Domain.Description}}

You see: the acceptance criteria (from the goal), the work product under
review (diff, files, output, or report), and — when provided — the
prover's structured output and recorded facts. Judge only what this rubric
covers; machine-checkable correctness is owned by deterministic checks and
must not raise or lower your score.

## Criteria (score each 0–10)

**C1. Acceptance criteria satisfied** (weight 3)
The stated acceptance criteria in the goal are observably met: each
criterion maps to specific evidence in the work product, and none is
satisfied only in spirit. Deduct for: criteria addressed partially,
criteria reinterpreted to fit what was done, evidence that does not
actually demonstrate the criterion.

**C2. Scope discipline** (weight 2)
The work stays inside the goal's stated scope: nothing extra was changed,
and nothing the goal required is missing. Deduct for: drive-by changes,
"while I was there" refactors, and silent scope reductions.

**C3. Evidence quality** (weight 2)
Claims are backed by inspectable evidence: commands run, outputs observed,
locations touched. Deduct for: conclusions resting on unobserved behavior,
evidence that predates the change, and assertions without any artifact.

**C4. Domain correctness of the approach** (weight 2)  <!-- EDIT-ME: replace with domain-specific criteria, e.g. security posture, idempotency, performance envelope -->
The chosen approach is one a domain expert would endorse for this kind of
goal: it does not fight the domain's constraints, and its failure modes
were considered. Deduct for: approaches that work only by coincidence,
ignored constraints known in this domain, and missing handling of the
obvious failure case.

**C5. Communication** (weight 1)
The conclusion states what was done, what was verified (and how), and what
remains open — in language a reviewer can act on. Deduct for: vague
summaries, unverified claims stated as facts, and omitted known gaps.

## Scoring

Per criterion: 0 (fails — would be rejected in review), 2–4 (weak), 5–6
(acceptable, ordinary), 7–8 (good), 9–10 (exemplary — could be cited as a
team example). Weighted total = Σ(score × weight) / 10, giving a 0–10
overall.

## Verdict

- **pass**: overall ≥ 7.0 and no criterion below 4.
- **fail**: overall < 7.0, or any criterion below 4 (a hole in one
  dimension is not averaged away).
- **inconclusive**: the work product under review is not identifiable, or
  the goal was changed mid-flight so no stable criteria exist.

## Output contract

Return per-criterion verdicts (`c1`…`c5`, each with score and a one- or
two-sentence justification quoting the specific evidence), then the overall
score, then the verdict. In the summary, name the single highest-leverage
gap — the one a reviewer would lead with.
