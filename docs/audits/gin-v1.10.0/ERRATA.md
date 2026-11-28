# ERRATA — independent verification of REPORT.md (gin-gonic/gin v1.10.0 audit)

This file is **not** part of the campaign output. REPORT.md is the engine's
generated deliverable and was left byte-identical to what the campaign
settled on (`done` / `goal_met`, acceptance prover `audit-check` PASS).
What follows is the result of an independent verification pass (separate
agent session, no shared context with the audit run) that tried to break
the report, plus the corrections it implies. Corrections are listed
against the report's own findings so both documents can be read together.

## Verdict summary

- Every `file:line` citation across all six dimensions resolves to content
  matching its claim; nothing was invented wholesale.
- All severity/manifest arithmetic reconciles except the count drifts below.
- Both HIGH findings verified: the x/net finding (pinned versions, go-directive
  conflict, import chains — confirmed from module metadata) and the
  TestFileDescriptor finding (**reproduced live on go1.27.4 / windows-amd64**,
  including the test-binary-killing goroutine panic).
- 2 substantively wrong claims, 1 piece of fabricated corroborating evidence,
  and several count errors. Details below.

## Corrections

1. **Security finding 5 (CVE-2023-29401) — RETRACT the CVE framing.**
   The report attributes GHSA-qppj-fm5r-hxr3 to gin; that advisory actually
   belongs to apple/swift-nio-http2 (CVE-2023-44487, Rapid Reset). The real
   CVE-2023-29401 is gin's `Context.FileAttachment` header injection
   (GHSA-2c4m-59x9-fr2g / GO-2023-1737), and this v1.10.0 tree **already
   contains the fix** (`escapeQuotes`, `context.go:1089-1101`) — which the
   report's own Facts list correctly credits two paragraphs below the
   finding that claims it is missing. Only the bare observation that
   `Context.File` does no path normalization survives.

2. **Error-handling finding 2 (render half) — WRONG, and internally
   contradictory.** `ErrorTypeRender` is never assigned anywhere (confirmed
   independently by the error-handling and dead-code analyses). Render
   errors default to `ErrorTypePrivate` and do appear in the access log.
   The report's dead-code section states this correctly; its error-handling
   section assumes the opposite. The wrong assumption propagates into
   finding 4's "not even logged" clause and the executive-summary sentence
   at report line 23. The bind half of finding 2 is airtight and stands.

3. **Test-coverage finding 1 — drop one corroborating sentence.** The claim
   that `TestBadTrustedCIDRsForRunFd` "asserts `listener.File()` returns *no*
   error with no platform guard, and passed in the same environment" is
   fabricated corroboration: that test sits inside a `/* legacy tests */`
   comment block (`gin_integration_test.go:85-153`) and never compiles, so
   it cannot have run in any environment. The HIGH finding itself
   (TestFileDescriptor fails on Windows; orphaned goroutine panics the test
   binary; no CI Windows runner) is genuine and reproduced.

4. **Count errors.**
   - Test-file inventory is **38** `_test.go` files, not 37 (`binding` is 13,
     not 11 — two benchmark files missed).
   - ginS has **27** uncovered statement blocks, not 29 (root is 11, not 9;
     the 38 total is still correct).

5. **Security dimension body/manifest mismatch.** The security section body
   contains 9 findings vs. 8 in its manifest and the executive-summary
   table, so the global "50 findings / 14 info" total is short one info
   finding.

## What this says about the acceptance checker

The deterministic `audit-check` prover validated structure, citation
existence, and manifest arithmetic — and correctly REJECTED the assembly's
first attempt (fragment `repo_root` disagreement), forcing a repair before
settle. But it cannot catch semantic defects: claims about the outside
world (CVE attribution), cross-section contradictions (error-handling vs
dead-code on `ErrorTypeRender`), corroborating prose not backed by a
recorded fact (the fabricated test run), and body-vs-manifest count drift.
These are concrete requirements for audit-pack v1.1: evidence-as-fact-ID,
a cross-section consistency pass, manifest-vs-body count reconciliation,
and a doctrine rule for external identifiers.
