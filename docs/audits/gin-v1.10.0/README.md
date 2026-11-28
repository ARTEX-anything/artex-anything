# Live audit: gin-gonic/gin v1.10.0

Artifacts from a real ARTEX-anything campaign (v1.0.0 engine, `repo-audit`
pack), published as shipped — the report is byte-identical to what the
campaign's acceptance checker passed, and the errata documents what an
independent adversarial review found in it.

**Target:** gin-gonic/gin at `75ccf94d605a05fe24817fc2f166f6f2959d5cea`
(tag `v1.10.0`), read-only. **Campaign:** 6 audit dimensions as parallel
worker intents → assembly → deterministic `audit-check` prover → settled
`done` / `goal_met`. **Output:** 50 findings (2 high, 12 medium, 22 low,
14 info), every one with a file:line citation validated against disk.

## The artifacts

| File | What it is |
|---|---|
| [REPORT.md](REPORT.md) | The campaign's deliverable, as generated (never hand-edited). Executive summary + six dimension sections with evidence-linked findings and verified fact claims. |
| [ERRATA.md](ERRATA.md) | Independent adversarial verification (separate agent session, no shared context): what held, what didn't, and the corrections — including one retracted CVE attribution and one retracted fabricated corroboration sentence. |
| [FINDINGS-EXPORT.md](FINDINGS-EXPORT.md) | Machine-reconciled finding ledger exported from the campaign's SQLite graph (dedup, severities, evidence links). |
| [AUDIT-2-SINGLE-SESSION.md](AUDIT-2-SINGLE-SESSION.md) | A second, independent audit of the same commit — a single-session agent given the same six dimensions, published verbatim as a second opinion. |

## What the two audits show

The engine campaign and the single-session audit agreed on a core of
~11 findings (the x/net pin, trust-all-proxies default, recovery header
logging, the SecureJSON doc contradiction, the stale CHANGELOG, and more) —
two methods converging on the same file:line lines.

Each also found real defects the other missed:

- **Only the campaign found the Windows test-binary panic**
  (`TestFileDescriptor`): its test-coverage dimension mandates *executing*
  the suite, which surfaced a goroutine panic that kills gin's root
  package test binary on Windows — still live upstream and invisible in
  gin's CI (ubuntu/macos only). Reproduced on go1.27.4 and filed upstream.
- **Only the campaign flagged the TOML binding defect** (validation tags
  silently unenforced). The single-session audit's "reviewed and
  intentional" section dismissed it; gin's maintainers later fixed the
  same function (upstream PR #4193).
- **Only the single-session audit found the zero-timeouts exposure**
  (Slowloris on all `Run*` entry points) and several unchecked type
  assertions (`Hijacker`, `Flusher`, ProtoBuf render, nil `HTMLRender`) —
  real panic paths the campaign's dimensions did not surface, each
  verified against source before this folder was published.

The honest conclusion is the method lesson, not a ranking: audits diverge,
"reviewed and intentional" is where a reviewer's own judgment can bury a
real bug, and a deliverable whose claims are machine-checkable (citations
validated by a deterministic prover, verdicts linked to facts) is one that
*can* be adversarially verified at all — which is what the errata
demonstrates, including publishing what the engine got wrong.

## Upstream status

- `TestFileDescriptor` Windows panic — filed upstream (see the
  gin-gonic/gin issue tracker).
- TOML binding validation gap — already fixed upstream post-v1.10.x
  (PR #4193, "prevent duplicate decoding and add validation in
  decodeToml").
- The four 2026 HTTP/2 advisories noted for the x/net pin are fixed in
  x/net v0.60.0; gin master carries the bump (release line lagged at the
  time of audit — reported privately per gin's security policy).

## Reproducing

```bash
artex init
artex serve            # create a task with pack "repo-audit", workdir = any repo
# or: scripts/demo-campaign.sh
```

The campaign that produced this folder ran with the engine's default
worker pool against a local clone; total metered cost was ~607k output
tokens (input unreported by the provider and marked as such in the usage
ledger).
