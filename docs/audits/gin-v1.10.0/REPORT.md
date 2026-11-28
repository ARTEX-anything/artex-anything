# Repository Audit Report — gin-gonic/gin

- **Repository:** gin-gonic/gin v1.10.0 (`version.go:8`), git commit `75ccf94d605a05fe24817fc2f166f6f2959d5cea` (2024-05-07)
- **Repo root:** `C:/Users/Coder/AppData/Local/Temp/artex-targets/gin`
- **Audit date:** 2026-11-28
- **Scope:** read-only audit of the framework source at the pinned commit across six dimensions: `dependency-hygiene`, `documentation-accuracy`, `test-coverage`, `error-handling`, `security-patterns`, `dead-code`. Tests and tool runs executed against scratch copies; the audited tree was never mutated.
- **Provenance:** assembled from the six programmatically verified per-dimension deliverables (`.artex/task-4/audit-manifest/<dimension>.json` and `.artex/task-4/sections/<dimension>.md`, verification recorded per facts 565/574/607/611/614/616). Section bodies below are the verified sections included in full; recorded exclusions are respected — documentation-accuracy findings 479 and 485 were excluded as non-reproducible and are not reported as issues.
- **Report assembly:** `.artex/task-4/assembly/build_report.py` (this file was generated, not hand-edited).

## Executive Summary

**Severity totals across all six dimensions: 2 high, 12 medium, 22 low, 14 info — 50 findings.** Two findings were excluded from documentation-accuracy during verification (479, 485 — non-reproducible) and do not appear as issues.

| Dimension | Slug | High | Medium | Low | Info |
|---|---|---|---|---|---|
| Dependency Hygiene | `dependency-hygiene` | 1 | 1 | 2 | 3 |
| Documentation Accuracy | `documentation-accuracy` | 0 | 1 | 3 | 2 |
| Test Coverage (test-coverage) | `test-coverage` | 1 | 2 | 2 | 1 |
| Error Handling | `error-handling` | 0 | 4 | 7 | 2 |
| Security Patterns | `security-patterns` | 0 | 2 | 3 | 3 |
| Dead Code | `dead-code` | 0 | 2 | 5 | 3 |

The dominant themes: every direct dependency, including `golang.org/x/net`, has drifted ~19 months behind a go 1.20 toolchain floor that is itself EOL, leaving symbol-reachable HTTP/2 vulnerabilities unfixable until the floor is raised (dependency-hygiene); runtime and startup errors are routinely demoted behind debug-mode gates, and bind/render errors never reach the default access log (error-handling); secure-by-default gaps — trust-all-proxies ClientIP and near-unredacted panic dumps — come from framework defaults (security-patterns); coverage is excellent where measured but Windows-only breakage, ginS and internal/json are untested (test-coverage); the production code itself is dead-code-clean apart from build-tag fossils tied to the stale go floor (dead-code); documentation has a handful of non-compiling or stale examples (documentation-accuracy).

### Headline findings

**High severity (2)**

1. **[high] (finding 557) 5 symbol-reachable known vulnerabilities in golang.org/x/net v0.25.0 (HTTP/2 DoS/race + html XSS)** — `go.mod:15`. GO-2026-6617/6612/6611/6603 (HTTP/2 server DoS/race, fixed in v0.60.0) and GO-2025-3595 (html input neutralization, fixed in v0.38.0), reachable through gin's HTTP/2 serving path (`gin.go:578`) and validator html usage (`binding/default_validator.go:83`). Fix requires raising the go directive first (see next finding). *(dependency-hygiene)*
2. **[high] (finding 468) TestFileDescriptor fails and panics the test binary on Windows, blocking root-package coverage measurement** — `gin_integration_test.go:287`. The test's "listener.File() errors on Windows" assumption is stale on modern Go; CI has no Windows runner so the breakage is invisible (`.github/workflows/gin.yml:36`). *(test-coverage)*

**Medium severity (12)**

3. **[medium] (finding 558) go 1.20 toolchain floor is EOL and blocks all vulnerability fixes (x/net fix lines require go 1.23+/1.26+)** — `go.mod:3`. *(dependency-hygiene)*
4. **[medium] (finding 534) Default engine trusts all proxies (0.0.0.0/0, ::/0) with ForwardedByClientIP=true, enabling ClientIP spoofing** — `gin.go:210`; the only warning is debug-only (`gin.go:392`). *(security-patterns)*
5. **[medium] (finding 535) Recovery middleware dumps request headers to logs with only Authorization redacted** — `recovery.go:76`; cookies and proxy/token headers are logged verbatim on every panic. *(security-patterns)*
6. **[medium] (finding 501) Bind and render errors are invisible in the default access log (ErrorTypePrivate filter)** — `logger.go:269`; `SetType` replaces rather than ORs flags (`errors.go:45`), so ErrorTypeBind/ErrorTypeRender errors never match the filter. *(error-handling)*
7. **[medium] (finding 502) Operational errors are swallowed behind debug-mode gates (Run*, serveError, multipart parse)** — `debug.go:108`; a server that dies at startup logs nothing in release mode (`gin.go:390`). *(error-handling)*
8. **[medium] (finding 503) Render failures leave responses truncated with the original status; error only lands in c.Errors** — `context.go:960`; combined with finding 501 the failure is never logged. *(error-handling)*
9. **[medium] TOML binding never runs the validator and double-decodes the body** — `binding/toml.go:34`; `binding:"required"` is silently unenforced for TOML bodies. *(error-handling)*
10. **[medium] (finding 576) ErrorTypeRender declared but never applied to any error** — `errors.go:22`; render failures default to ErrorTypePrivate (`context.go:246`), so `Errors.ByType(ErrorTypeRender)` is always empty. *(dead-code)*
11. **[medium] (finding 577) internal/bytesconv/bytesconv_1.19.go can never compile (build constraint contradicts go.mod go 1.20)** — `internal/bytesconv/bytesconv_1.19.go:5`; legacy unsafe code that is excluded from every viable build. *(dead-code)*
12. **[medium] ginS package has zero tests: 0.0% coverage across its entire public API** — `ginS/gins.go:18`; all 29 statement blocks of the delegating wrappers are uncovered. *(test-coverage)*
13. **[medium] internal/json package untested: 4 build-tag-gated JSON implementations with no test files** — `internal/json/json.go:5`. *(test-coverage)*
14. **[medium] (finding 478) Skip logging example uses undefined `engine` variable — middleware never attached** — `docs/doc.md:527`; the snippet cannot compile as written. *(documentation-accuracy)*

**Lower severity.** 22 low and 14 info findings — stale changelog/source anchors, deferred-Close error drops, unredacted query strings in logs, unix socket permissions, stale TODO markers, missing govulncheck/Windows CI, and several by-design API-surface notes — are enumerated with evidence in the dimension sections below.

*Exclusions honored:* documentation-accuracy findings 479 ("Let's Encrypt examples import net/http but never use it") and 485 ("JSONP example calls r.Run() twice") were proven non-reproducible during verification (facts 589/590) and are excluded from all counts and issue lists above.

## Dependency Hygiene

Audited: go.mod / go.sum tidiness, dependency freshness, known vulnerabilities
(symbol-level via govulncheck), duplicated functionality across dependencies,
unnecessary indirect deps, replace/exclude directives, and vendored code.
Repo is gin v1.10.0 (`version.go:8`), git HEAD `75ccf94d` (2024-05-07).
All `go` commands were run against a scratch copy of the repo; the audited
tree itself was never mutated.

### Facts

- **Module shape is clean.** go.mod declares `go 1.20` (`go.mod:3`) with 12
  direct requires (`go.mod:5`-`go.mod:18`) and 17 indirect requires
  (`go.mod:20`-`go.mod:38`); there are no `replace`, `exclude` or `retract`
  directives anywhere in the file (`go.mod:3`).
- **No vendored code, no secondary modules.** Exactly one go.mod exists (repo
  root, `go.mod:1`) and there is no `vendor/` directory; dependency code lives
  only in the module cache.
- **`go mod verify` passes** and all 12 direct requires are genuinely imported
  by the source (`go.mod:5`): sonic → `internal/json/sonic.go:9`, sse →
  `context.go:22`, validator/v10 → `binding/default_validator.go:13`,
  goccy/go-json → `internal/json/go_json.go:9`, json-iterator →
  `internal/json/jsoniter.go:9`, go-isatty → `logger.go:14`, go-toml/v2 →
  `binding/toml.go:12`, testify → tests, ugorji/go/codec →
  `binding/msgpack.go:14`, x/net → `gin.go:20`, protobuf →
  `binding/protobuf.go:12`, yaml.v3 → `binding/yaml.go:12`. No stale or unused
  direct dependencies.
- **go.mod/go.sum are exactly tidy.** `go mod tidy` on the scratch copy
  produced an empty diff for both files (run under local go 1.27.4).
- **5 symbol-reachable known vulnerabilities, all from golang.org/x/net
  v0.25.0** (`go.mod:15`): GO-2026-6617 (HPACK encoder race), GO-2026-6612
  (double flow-control refund), GO-2026-6611 (CPU DoS via window changes),
  GO-2026-6603 (memory exhaustion via trailers) — all fixed in v0.60.0 — and
  GO-2025-3595 (html input neutralization, fixed in v0.38.0). Reachability is
  real: gin's own serving path (`gin.go:578` `RunListener` → `http.Serve` →
  `http2.Server.ServeConn`, plus `response_writer.go:77`-`response_writer.go:123`)
  and validator's html tokenizer use (`binding/default_validator.go:83`).
  gin is a public-facing HTTP server framework, so the HTTP/2 server DoS
  traces apply to every deployment serving h2c/h2.
- **More vulns exist but are not called.** The same scan found 14
  package-level vulnerabilities in imported-but-uncalled packages (13 further
  x/net fixes spanning v0.33.0–v0.62.0, plus x/text v0.15.0 GO-2026-5970) and
  24 module-level ones (x/crypto v0.23.0 ssh suite — pulled only for sha3 by
  validator via `go mod why`) that gin's code does not call.
- **Every direct dependency is outdated** (`go.mod:6`): validator/v10
  10.20.0→10.30.6, sonic 1.11.6→1.15.5, goccy/go-json 0.10.2→0.12.0,
  protobuf 1.34.1→1.36.12, x/net 0.25.0→0.63.0, go-toml/v2 2.2.2→2.4.3,
  testify 1.9.0→1.12.1, ugorji/codec 1.2.12→1.3.2, go-isatty 0.0.20→0.0.24,
  sse 0.1.0→v1.2.1 (new major), plus drifted indirects (x/crypto
  0.23.0→0.59.0, x/text 0.15.0→0.44.0, mimetype 1.4.3→1.4.16) — up to ~19
  months behind (pins date to May 2024).
- **Four interchangeable JSON codecs are pinned simultaneously.**
  `internal/json/json.go:5` (default `encoding/json`), `internal/json/sonic.go:5`
  (tags `sonic && avx && (linux||windows||darwin) && amd64` → bytedance/sonic),
  `internal/json/jsoniter.go:5` (tag `jsoniter` → json-iterator), and
  `internal/json/go_json.go:5` (tag `go_json` → goccy/go-json) export an
  identical API behind mutually exclusive build tags. Only one codec is
  compiled into any given build, yet all three third-party codecs are direct
  requires (`go.mod:6`, `go.mod:9`, `go.mod:10`) whose module zips and
  transitive graphs (sonic alone drags cloudwego/base64x, cloudwego/iasm,
  klauspost/cpuid/v2, twitchyliquid64/golang-asm, golang.org/x/arch) sit in
  every consumer's go.sum. This is a deliberate gin design, recorded as a
  supply-chain-surface observation, not a defect.
- **The x/net fix lines exceed the toolchain floor.** x/net v0.38.0 declares
  `go 1.23.0` and v0.60.0 declares `go 1.26.0` (verified from downloaded .mod
  files), while gin declares `go 1.20` (`go.mod:3`) — the vulnerability fixes
  cannot be adopted without raising the go directive first (Go 1.20 itself is
  past upstream end-of-support).
- **go.sum carries pruned-graph artifacts** (`go.sum:84` and others):
  knz/go-libedit (`go.sum:32`) and nullprogram.com/x/optparse (via
  cloudwego/iasm v0.2.0), rsc.io/pdf (via x/arch), plus the deprecated
  github.com/golang/protobuf v1.5.0 module edge (via protobuf v1.34.1).
  `go mod why` returns "(main module does not need package ...)" for each —
  harmless graph metadata; regeneration under a newer toolchain will drop them.
- **Dependabot is configured but not landing.** Weekly gomod updates are
  declared in `.github/dependabot.yml:7`, yet every pinned version still sits
  at its May-2024 level — consistent with the go 1.20 floor blocking the
  bumps.

### Findings

1. **[high] 5 symbol-reachable known vulnerabilities in golang.org/x/net
   v0.25.0 (HTTP/2 DoS/race + html XSS)** — `go.mod:15`.
   GO-2026-6617, GO-2026-6612, GO-2026-6611, GO-2026-6603 (HTTP/2 server
   crash / flow-control refund / CPU / memory, all fixed v0.60.0) and
   GO-2025-3595 (html neutralization, fixed v0.38.0), reachable through
   `gin.go:578`, `response_writer.go:77`-`response_writer.go:123` and
   `binding/default_validator.go:83`. Recommendation: raise the go directive
   and bump golang.org/x/net to >= v0.63.0 (minimum v0.60.0 clears the HTTP/2
   advisories; v0.38.0 clears GO-2025-3595); add a govulncheck gate to CI.

2. **[medium] go 1.20 toolchain floor is EOL and blocks all vulnerability
   fixes** — `go.mod:3`. The x/net fix modules require go 1.23.0 (v0.38.0) /
   go 1.26.0 (v0.60.0), and the CI matrix tests Go 1.18–1.22
   (`.github/workflows/gin.yml:37`), so dependabot's fix PRs would fail the
   declared floor/matrix. Recommendation: raise the go directive to a
   supported toolchain (at least 1.23.0; 1.26+ to adopt the full fix line),
   update the CI matrix to match, and document the new minimum Go version.

3. **[low] All 12 direct dependencies outdated (~19 months of drift)** —
   `go.mod:6`. No known CVE is reachable in the validator/sonic/protobuf pins
   themselves; this is hygiene/upgrade-risk, not an active incident.
   Recommendation: staged bump after the go-directive raise, starting with the
   golang.org/x line; use the existing test matrix (default/nomsgpack/sonic/
   go_json tags) to catch behavioral drift.

4. **[low] Four interchangeable JSON codecs pinned simultaneously; only one
   is ever compiled per build** — `internal/json/json.go:5`. Design
   observation on supply-chain surface (see facts). Recommendation: keep if
   build-tag selection is a compatibility contract; otherwise document it and
   track the three optional codecs for staleness/security individually, since
   each is one build flag away from production code.

5. **[info] CI has no dependency-vulnerability scanning** —
   `.github/workflows/gin.yml:72`. Lint + test matrix and weekly CodeQL
   static analysis exist (`.github/workflows/codeql.yml:15`), but no
   govulncheck step, so the reachable x/net advisories were never surfaced by
   the project's own automation. Recommendation: add a `govulncheck ./...`
   step (symbol-level, stays quiet on unreachable advisories) and/or a
   scheduled job.

6. **[info] go.sum carries pruned-graph artifacts unnecessary for any
   build** — `go.sum:84`. knz/go-libedit (`go.sum:32`),
   nullprogram.com/x/optparse, rsc.io/pdf, and the deprecated
   github.com/golang/protobuf v1.5.0 edge are confirmed unneeded by
   `go mod why`. Zero runtime effect. Recommendation: regenerate go.sum after
   the go bump to drop the stale lines.

7. **[info] Dependabot weekly gomod automation configured but demonstrably
   not landing** — `.github/dependabot.yml:7`. Recommendation: investigate why
   PRs stall (likely the go-directive/matrix conflict) and, after raising the
   floor, let the weekly automation drain the backlog in small batches.

### Positive observations

- No `replace`/`exclude`/`retract` directives (`go.mod:3`), no vendored code,
  single module at root (`go.mod:1`).
- `go mod verify` passes and the module files are exactly `go mod tidy`-clean
  (`go.mod:5`).
- Every direct require is actually imported — no dependency is declared but
  unused (`go.mod:5`).
- Dependabot is configured for weekly gomod + github-actions updates
  (`.github/dependabot.yml:7`) — the plumbing for freshness exists even
  though its output is not landing.


### Manifest fidelity appendix (`dependency-hygiene`) — verbatim from `.artex/task-4/audit-manifest/dependency-hygiene.json`

Findings, exactly as verified (severity — title — citation):

- **[high]** 5 symbol-reachable known vulnerabilities in golang.org/x/net v0.25.0 (HTTP/2 DoS/race + html XSS) — `go.mod:15`
- **[medium]** go 1.20 toolchain floor is EOL and blocks all vulnerability fixes (x/net fix lines require go 1.23+/1.26+) — `go.mod:3`
- **[low]** All 12 direct dependencies outdated (~19 months of drift since May 2024) — `go.mod:6`
- **[low]** Four interchangeable JSON codecs pinned simultaneously; only one is ever compiled per build — `internal/json/json.go:5`
- **[info]** CI has no dependency-vulnerability scanning (no govulncheck step) — `.github/workflows/gin.yml:72`
- **[info]** go.sum carries pruned-graph artifacts unnecessary for any build (knz/go-libedit, nullprogram.com/x/optparse, rsc.io/pdf, golang/protobuf edge) — `go.sum:84`
- **[info]** Dependabot weekly gomod automation configured but demonstrably not landing — `.github/dependabot.yml:7`

Fact claims, exactly as verified:

- Target is gin v1.10.0 (git HEAD 75ccf94d, 2024-05-07) whose go.mod declares go 1.20 with 12 direct deps and 17 indirect deps, and contains no replace/exclude/retract directives (go.mod:3, go.mod:5-18, go.mod:20-38). (`go.mod:3`)
- No vendored code and no secondary modules: the repo has a single go.mod at the root and no vendor/ directory (go.mod:1). (`go.mod:1`)
- go mod verify passes and all 12 direct requires in go.mod:5-18 are genuinely imported by the source - no stale or unused direct dependencies (go.mod:5). (`go.mod:5`)
- go mod tidy diff is empty on a scratch copy of the repo: go.mod and go.sum are exactly tidy under the local go 1.27.4 toolchain (go.mod:5). (`go.mod:5`)
- 5 symbol-reachable known vulnerabilities stem from golang.org/x/net v0.25.0: four HTTP/2 server DoS/race advisories (GO-2026-6617/6612/6611/6603, fixed in v0.60.0) and one html input-neutralization advisory (GO-2025-3595, fixed in v0.38.0), reachable via gin's HTTP/2 serving path (gin.go:578) and validator's html usage (binding/default_validator.go:83) (go.mod:15). (`go.mod:15`)
- Beyond the 5 reachable vulns, the same scan found 14 package-level vulnerabilities in imported-but-uncalled packages (13 further x/net fixes spanning v0.33.0-v0.62.0, plus x/text v0.15.0 GO-2026-5970) and 24 module-level ones (x/crypto v0.23.0 ssh suite, pulled only for sha3 by validator) that gin's code does not call (go.mod:15). (`go.mod:15`)
- Every one of the 12 direct dependencies has newer releases available - core deps such as validator/v10 (10.20.0->10.30.6), sonic (1.11.6->1.15.5), goccy/go-json (0.10.2->0.12.0), protobuf (1.34.1->1.36.12) and x/net (0.25.0->0.63.0) have drifted up to 19 months behind (go.mod:6). (`go.mod:6`)
- Four interchangeable JSON codecs are maintained simultaneously behind mutually exclusive build tags (default encoding/json, bytedance/sonic, json-iterator, goccy/go-json) - only one is compiled into any given build, yet all four libraries are pinned as direct requires (internal/json/json.go:5). (`internal/json/json.go:5`)
- The x/net fix lines exceed gin's toolchain floor: x/net v0.38.0 declares go 1.23.0 and v0.60.0 declares go 1.26.0, while gin's go.mod declares go 1.20 - so the vulnerability fixes cannot be adopted without raising the go directive first (go.mod:3). (`go.mod:3`)
- CI tests a Go 1.18-1.22 matrix with the JSON build-tag variants (.github/workflows/gin.yml:37) but has no govulncheck or dependency-vulnerability step anywhere (.github/workflows/gin.yml:72), so the 5 reachable x/net vulnerabilities were never surfaced by the project's own automation. (`.github/workflows/gin.yml:37`)
- go.sum and the module graph carry pruned-graph artifacts that no build needs: knz/go-libedit and nullprogram.com/x/optparse (via cloudwego/iasm v0.2.0), rsc.io/pdf (via x/arch), and the deprecated github.com/golang/protobuf v1.5.0 (via protobuf v1.34.1) - 'go mod why' confirms the main module does not need any of these packages (go.sum:84). (`go.sum:84`)
- Dependabot is configured for weekly gomod updates (.github/dependabot.yml:7) but every pinned version still sits at its May-2024 level, so the automation exists while its output demonstrably does not land. (`.github/dependabot.yml:7`)

## Documentation Accuracy

Scope: documentation-accuracy audit of the gin-gonic/gin tree at
`C:\Users\Coder\AppData\Local\Temp\artex-targets\gin` (v1.10.0). The audit
itself and its citation verification were completed under intent #515; this
section assembles the verified results after applying the recorded
corrections (facts 589/590/591/595/596): two non-reproducible findings were
excluded, one finding's rationale was corrected, and drifted line numbers
were fixed and re-verified against the tree.

### Facts

- The audited repository is gin-gonic/gin v1.10.0 — `const Version = "v1.10.0"` at
  version.go:8; documentation lives in README.md and a single docs/doc.md (docs/
  contains only doc.md). Fact 442.
- Line-count verification (fact 595): the tree's README.md:178 is the last line
  of a 178-line file, and docs/doc.md:2333 is the last line of a 2333-line
  file — i.e. README.md is 178 lines and docs/doc.md is 2333 lines.
- Core API cross-check passed: all major documented APIs (Context bind/render/
  cookie/static methods, Engine Run/RunTLS/SetTrustedProxies/TrustedPlatform
  constants, DebugPrintRouteFunc, CustomRecovery, build tags, gin.H, ginS) exist
  and match the documentation; the default-port and MustBind behavior claims are
  correct. Fact 486.
- The README port claim matches the code: README.md:71 (`r.Run() // listen and
  serve on 0.0.0.0:8080`) versus the `":8080"` default returned at utils.go:148.
- Documentation defects in doc examples: the Skip-logging snippet uses an
  undefined `engine` variable (docs/doc.md:527) and the graceful-shutdown
  snippet calls `errors.Is` without importing `"errors"` (docs/doc.md:1816);
  CHANGELOG.md's top entry is `## Gin v1.9.1` (CHANGELOG.md:3) although
  version.go:8 declares v1.10.0. Fact 455.
- Line-drift corrections applied to earlier records: README.md is 178 lines (not
  179), docs/doc.md is 2333 lines (not 2334), and ShouldBindYAML/ShouldBindTOML
  sit at context.go:726 and context.go:731 respectively. Fact 588.

### Findings

1. **Skip logging example uses undefined `engine` variable — middleware never
   attached** (medium) — docs/doc.md:527.
   docs/doc.md:516 declares `router := gin.New()`, but docs/doc.md:527 calls
   `engine.Use(gin.LoggerWithConfig(loggerConfig))`; `engine` is never defined,
   so as written the LoggerWithConfig middleware is never attached and the
   snippet cannot compile. Recommendation: replace `engine.Use(...)` with
   `router.Use(...)`.
2. **Graceful shutdown example uses errors.Is without importing "errors"**
   (low) — docs/doc.md:1816.
   The call at docs/doc.md:1816 uses `errors.Is(err, http.ErrServerClosed)`,
   but the import block at docs/doc.md:1789–1799 lists context, log, net/http,
   os, os/signal, syscall, time and gin — no `"errors"`. Recommendation: add
   `"errors"` to the example's imports.
3. **Stale source anchor: binding.go#L88 no longer holds ShouldBind dispatch**
   (low) — docs/doc.md:845.
   docs/doc.md:845 cites
   `https://github.com/gin-gonic/gin/blob/master/binding/binding.go#L88`, but in
   v1.10.0 the dispatch function is `func Default(method, contentType string)
   Binding` at binding/binding.go:92. Recommendation: update the permalink to
   the current line/commit.
4. **Must/Should-bind method lists omit MsgPack and ProtoBuf** (info) —
   docs/doc.md:594.
   The method lists at docs/doc.md:603 (Bind family) and docs/doc.md:606
   (ShouldBind family) omit the ProtoBuf/MsgPack variants, although
   binding.ProtoBuf and binding.MsgPack singletons exist at
   binding/binding.go:82 and binding/binding.go:83. Rationale corrected per
   fact 591: v1.10.0's Context has no BindProtoBuf/BindMsgPack methods (the
   Bind family spans context.go:640–677 with no such members); the omission in
   the docs/doc.md:603/606 lists itself stands. Recommendation: add MsgPack and
   ProtoBuf to both method lists.
5. **CHANGELOG.md has no v1.10.0 section although tree is tagged v1.10.0**
   (info) — CHANGELOG.md:3.
   The most recent changelog entry is `## Gin v1.9.1` at CHANGELOG.md:3 while
   version.go:8 declares `const Version = "v1.10.0"`; the v1.10.0 release notes
   are absent. Recommendation: add a Gin v1.10.0 section to CHANGELOG.md.
6. **SecureJSON prose shows prefix "while(1)," but code prefix is "while(1);"**
   (low) — docs/doc.md:1130.
   The prose at docs/doc.md:1130 spells the default prefix `"while(1),"`
   (comma) and docs/doc.md:1137 shows the setter comment, but the engine
   default is `secureJSONPrefix: "while(1);"` at gin.go:209, matching the
   sample output at docs/doc.md:1142. Recommendation: fix the prose to
   `"while(1);"`.

### Corrections and exclusions applied (audit-record corrections)

- Excluded finding 479 ("Let's Encrypt examples import net/http but never use
  it") as non-reproducible: the import IS used via `http.StatusOK` at
  docs/doc.md:1631 and docs/doc.md:1657, so both autotls examples compile as
  written. Fact 589.
- Excluded finding 485 ("JSONP example calls r.Run() twice") as
  non-reproducible: the example contains a single `r.Run(":8080")` at
  docs/doc.md:1170; there is no duplicate. Fact 590.
- Corrected finding 482's rationale (finding retained with its citation at
  docs/doc.md:594): Context in v1.10.0 has no BindProtoBuf/BindMsgPack
  methods; only the binding.ProtoBuf/binding.MsgPack singletons exist at
  binding/binding.go:82-83. The docs/doc.md:603/606 list omission stands.
  Fact 591.

### Verification

Every citation in this section was re-verified programmatically against the
tree before writing (step 2): 28/28 file:line citations resolve within their
files' bounds with content matching the claims (README.md=178 lines,
docs/doc.md=2333 lines; exit code 0), and the manifest fragment
`.artex/task-4/audit-manifest/documentation-accuracy.json` was checked to
parse as valid JSON with dimension slug `documentation-accuracy` and every
citation appearing literally in this section (exit code 0).


### Manifest fidelity appendix (`documentation-accuracy`) — verbatim from `.artex/task-4/audit-manifest/documentation-accuracy.json`

Findings, exactly as verified (severity — title — citation):

- **[medium]** Skip logging example uses undefined `engine` variable — middleware never attached — `docs/doc.md:527`
- **[low]** Graceful shutdown example uses errors.Is without importing "errors" — `docs/doc.md:1816`
- **[low]** Stale source anchor: binding.go#L88 no longer holds ShouldBind dispatch — `docs/doc.md:845`
- **[info]** Must/Should-bind method lists omit MsgPack and ProtoBuf — `docs/doc.md:594`
- **[info]** CHANGELOG.md has no v1.10.0 section although tree is tagged v1.10.0 — `CHANGELOG.md:3`
- **[low]** SecureJSON prose shows prefix "while(1)," but code prefix is "while(1);" — `docs/doc.md:1130`

Fact claims, exactly as verified:

- Audited repo is gin-gonic/gin v1.10.0; docs live in README.md and a single docs/doc.md; docs/ contains only doc.md. (`version.go:8`)
- Several doc examples do not compile as written: Skip-logging snippet uses undefined 'engine' (docs/doc.md:527), graceful-shutdown snippet uses errors.Is without importing "errors" (docs/doc.md:1816); CHANGELOG.md top entry is v1.9.1 (CHANGELOG.md:3) while version.go:8 declares v1.10.0. (`docs/doc.md:527`)
- Core API cross-check of README.md and docs/doc.md against v1.10.0 code: all major documented APIs (Context bind/render/cookie/static methods, Engine Run/RunTLS/SetTrustedProxies/TrustedPlatform consts, DebugPrintRouteFunc, CustomRecovery, build tags, gin.H, ginS) exist and match documentation claims; port-default (:8080) and MustBind behavior claims verified correct. (`README.md:71`)
- Line-drift correction: README.md is 178 lines (not 179) and docs/doc.md is 2333 lines (not 2334); ShouldBindYAML/ShouldBindTOML sit at context.go:726 and context.go:731 (not 725-733 area cites). (`context.go:726`)
- Correction superseding finding 479: the net/http import in both Let's Encrypt autotls examples IS used (http.StatusOK at docs/doc.md:1631 and docs/doc.md:1657), so the examples compile; finding 479 is non-reproducible and excluded from the manifest. (`docs/doc.md:1631`)
- Correction superseding finding 485: the JSONP example (docs/doc.md) contains a single r.Run(":8080") call at docs/doc.md:1170; there is no duplicate r.Run() — finding 485 is non-reproducible and excluded from the manifest. (`docs/doc.md:1170`)
- Correction of finding 482's rationale: v1.10.0 Context has NO BindProtoBuf/BindMsgPack methods; only the binding.ProtoBuf and binding.MsgPack BindingBody singletons exist at binding/binding.go:82-83. The omissions at docs/doc.md:603/606 (method lists lack ProtoBuf/MsgPack variants) remain true; Bind family spans context.go:640-677. (`binding/binding.go:82`)
- Line-count verification: README.md is 178 lines and docs/doc.md is 2333 lines in the audited tree. (`README.md:178`)
- README port-claim verification: README.md:71 'r.Run() // listen and serve on 0.0.0.0:8080' matches resolveAddress default return ":8080" at utils.go:148. (`utils.go:148`)

Recorded corrections:

- Finding 482: Rationale corrected per fact 591: Context in v1.10.0 has no BindProtoBuf/BindMsgPack methods; only binding.ProtoBuf/binding.MsgPack singletons at binding/binding.go:82-83. The doc.md:603/606 list omission itself stands.

Recorded exclusions (non-reproducible; NOT counted as issues in this report):

- Finding 479 excluded. Reason: Non-reproducible (fact 589): net/http IS used via http.StatusOK at docs/doc.md:1631 and docs/doc.md:1657; examples compile as written.
- Finding 485 excluded. Reason: Non-reproducible (fact 590): only one r.Run(":8080") exists in the JSONP example, at docs/doc.md:1170.

## Test Coverage

**Measured coverage** (`go test -cover ./...`, go1.27.4 windows/amd64, `TestFileDescriptor` skipped in the root package — see the first finding below):

| Package | Coverage | Test files |
|---|---|---|
| `github.com/gin-gonic/gin` (root) | **99.1%** | 21 `_test.go` files |
| `github.com/gin-gonic/gin/binding` | **100.0%** | 11 |
| `github.com/gin-gonic/gin/render` | **100.0%** | 3 |
| `github.com/gin-gonic/gin/internal/bytesconv` | **100.0%** | 1 |
| `github.com/gin-gonic/gin/ginS` | **0.0%** | none |
| `github.com/gin-gonic/gin/internal/json` | no test files | none |

Coverage inventory counted 37 `_test.go` files in the repository. `examples/` contains no Go code. The raw test log and coverprofiles are preserved at `.artex/task-4/i439/go-test-cover.txt`, `.artex/task-4/i439/cover-all.out`, and `.artex/task-4/i439/uncovered.txt`.

### Findings

1. **[HIGH] TestFileDescriptor fails and panics the test binary on Windows, blocking root-package coverage measurement** — `gin_integration_test.go:287`. The test asserts `listener.File()` returns an error on Windows ("not supported by windows", `gin_integration_test.go:285-287`), but on go1.27.4/windows it succeeds, so the assertion fails; the goroutine spawned at `gin_integration_test.go:296` then calls `assert.NoError` after the test completed, producing `panic: Fail in goroutine after TestFileDescriptor has completed` and killing the whole root-package test binary — **no coverage number is emitted for the largest package**. The Windows assumption is stale: the same file's `TestBadTrustedCIDRsForRunFd` (`gin_integration_test.go:118-119`) asserts `listener.File()` returns *no* error with no platform guard, and passed in the same environment. CI (`.github/workflows/gin.yml:36`) runs only `ubuntu-latest` and `macos-latest` (`.github/workflows/gin.yml:32-46`), so this breakage is invisible to CI. Inferred (weak evidence): `net.TCPListener.File()` gained Windows support in a recent Go release; the exact version is unconfirmed.

2. **[MEDIUM] ginS package has zero tests: 0.0% coverage across its entire public API** — `ginS/gins.go:18`. All 29 statement blocks of the package's delegating wrappers (`ginS/gins.go:19-160`) are uncovered; the singleton `engine()` (`ginS/gins.go:18-23`) has never executed in tests.

3. **[MEDIUM] internal/json package untested: 4 build-tag-gated JSON implementations with no test files** — `internal/json/json.go:5`. Four build-tag-gated JSON implementations (`internal/json/go_json.go:5`, `internal/json/json.go:5`, `internal/json/jsoniter.go:5`, `internal/json/sonic.go:5`) have no test files under any tag combination.

4. **[LOW] make test covers only gin, binding, render — ginS, internal/bytesconv, internal/json coverage never measured/uploaded** — `Makefile:7`. `TESTFOLDER := $(shell $(GO) list ./... | grep -E 'gin$$|binding$$|render$$' | grep -v examples)` (`Makefile:7`) excludes `ginS`, `internal/bytesconv`, and `internal/json`, so their coverage is never uploaded to codecov (bytesconv's 100% is only visible via direct `go test`).

5. **[LOW] Error/edge branches untested in context.go, debug.go, gin.go, recovery.go, utils.go** — `context.go:908`. The 9 uncovered blocks outside ginS are all error/edge paths: `GetRawData` nil-body branch (`context.go:907-909`; the success-only test is `context_test.go:2285`); `SaveUploadedFile` `os.MkdirAll` failure (`context.go:617-619`, only file-open and `os.Create` failures are tested at `context_test.go:126` and `context_test.go:146`); `ShouldBindBodyWith` `io.ReadAll` failure (`context.go:767-771`); `initFormCache` non-`ErrNotMultipart` debugPrint (`context.go:543-547`); `FormFile` error return (`context.go:595-598`); custom `DebugPrintFunc` hook (`debug.go:59`, `debug_test.go:35-47` never sets it); old-Go-version warning (`debug.go:80-83`); `stack()` unreadable-source continue (`recovery.go:126-127`); `serveError` write failure (`gin.go:683-686`); `H.MarshalXML` `EncodeToken` error (`utils.go:62-64`). `gin.go:562-564` (`RunFd` success path) is uncovered here only because `TestFileDescriptor` was skipped on Windows; it is exercised on Linux/macOS.

6. **[INFO] codecov 99% project target is met despite ginS at 0% and root at 99.1% — the threshold masks the untested package** — `codecov.yml:7`. Project target 99% (threshold 99%) and patch target 99% (`codecov.yml:4-13`) are met despite `ginS` at 0.0%: the aggregate hides a fully untested package.

### Notes
- `binding`, `render`, and `internal/bytesconv` are fully covered (100.0% each) — no missing branches in the coverprofile.
- Panic-recovery behavior itself is well tested (`recovery_test.go:19-215`: panic-clean, panic-in-handler, panic-with-abort, broken-pipe, custom-recovery variants); the only gap is the `stack()` unreadable-source branch at `recovery.go:126-127`.

### Verified fact claims (verbatim from audit-manifest/test-coverage.json)
- Repo contains 37 _test.go files across 5 tested packages (root gin 21, binding 11, render 3, internal/bytesconv 1); packages with no test files: ginS, internal/json.
- go test -cover ./... fails on Windows: TestFileDescriptor asserts listener.File() errors on Windows but it succeeds on go1.27.4; the goroutine then panics 'Fail in goroutine after TestFileDescriptor has completed', killing the root test binary and suppressing root coverage.
- Measured coverage (TestFileDescriptor skipped): root gin 99.1%, binding 100.0%, render 100.0%, internal/bytesconv 100.0%, ginS 0.0%, internal/json [no test files].
- 38 uncovered statement blocks: 29 are the whole of ginS/gins.go (lines 19-160); the rest are error/edge branches at context.go:545,597,618,770,908; debug.go:59,80; gin.go:562,685; recovery.go:127; utils.go:63.
- TestBadTrustedCIDRsForRunFd (gin_integration_test.go:118-119) asserts listener.File() returns no error on Windows with no platform guard, contradicting TestFileDescriptor:285-287; both ran in the same environment (one passed, one failed).
- CI matrix (.github/workflows/gin.yml:36) runs only ubuntu-latest and macos-latest — no Windows runner — so the Windows-only test breakage is invisible in CI; codecov numbers are Linux/macOS-based.
- Untested error paths: GetRawData nil-body branch (context.go:907-909); SaveUploadedFile os.MkdirAll failure (context.go:617-619); ShouldBindBodyWith io.ReadAll failure (context.go:767-771); initFormCache non-ErrNotMultipart debugPrint (context.go:543-547); FormFile error return (context.go:595-598). Test evidence: TestContextGetRawData (context_test.go:2285-2294) covers only the success path.
- Untested edge branches elsewhere: debugPrint custom DebugPrintFunc hook (debug.go:58-61); debugPrintWARNINGDefault min-Go-version warning (debug.go:79-83); stack() continue-on-unreadable-source (recovery.go:126-127); H.MarshalXML EncodeToken error (utils.go:62-64); serveError write-error debugPrint (gin.go:683-686).
- codecov.yml sets project target 99% (threshold 99%) and patch target 99%; root package at 99.1% plus ginS at 0.0% still passes — the untested package is masked by the aggregate.
- Makefile TESTFOLDER regex only covers gin/binding/render for `make test` and the codecov upload; ginS, internal/bytesconv, internal/json coverage data never uploaded (bytesconv's 100% only visible via direct go test).
- internal/json has 4 build-tag-gated implementations (internal/json/go_json.go, internal/json/json.go, internal/json/jsoniter.go, internal/json/sonic.go) with no tests for any tag combination.
- Inferred: net.TCPListener.File() gained Windows support in a recent Go release; the test's Windows assumption is stale (exact Go version unconfirmed; weak evidence: observed go1.27.4 behavior + current pkg.go.dev/net docs).


### Manifest fidelity appendix (`test-coverage`) — verbatim from `.artex/task-4/audit-manifest/test-coverage.json`

Findings, exactly as verified (severity — title — citation):

- **[high]** TestFileDescriptor fails and panics the test binary on Windows, blocking root-package coverage measurement — `gin_integration_test.go:287`
- **[medium]** ginS package has zero tests: 0.0% coverage across its entire public API — `ginS/gins.go:18`
- **[medium]** internal/json package untested: 4 build-tag-gated JSON implementations with no test files — `internal/json/json.go:5`
- **[low]** make test covers only gin, binding, render — ginS, internal/bytesconv, internal/json coverage never measured/uploaded — `Makefile:7`
- **[low]** Error/edge branches untested in context.go, debug.go, gin.go, recovery.go, utils.go — `context.go:908`
- **[info]** codecov 99% project target is met despite ginS at 0% and root at 99.1% — the threshold masks the untested package — `codecov.yml:7`

Fact claims, exactly as verified:

- Repo contains 37 _test.go files across 5 tested packages (root gin 21, binding 11, render 3, internal/bytesconv 1); packages with no test files: ginS, internal/json. (`ginS/gins.go:18`)
- go test -cover ./... fails on Windows: TestFileDescriptor asserts listener.File() errors on Windows but it succeeds on go1.27.4; the goroutine then panics 'Fail in goroutine after TestFileDescriptor has completed', killing the root test binary and suppressing root coverage. (`gin_integration_test.go:287`)
- Measured coverage (TestFileDescriptor skipped): root gin 99.1%, binding 100.0%, render 100.0%, internal/bytesconv 100.0%, ginS 0.0%, internal/json [no test files]. (`Makefile:7`)
- 38 uncovered statement blocks: 29 are the whole of ginS/gins.go (lines 19-160); the rest are error/edge branches at context.go:545,597,618,770,908; debug.go:59,80; gin.go:562,685; recovery.go:127; utils.go:63. (`context.go:908`)
- TestBadTrustedCIDRsForRunFd (gin_integration_test.go:118-119) asserts listener.File() returns no error on Windows with no platform guard, contradicting TestFileDescriptor:285-287; both ran in the same environment (one passed, one failed). (`gin_integration_test.go:118`)
- CI matrix (.github/workflows/gin.yml:36) runs only ubuntu-latest and macos-latest — no Windows runner — so the Windows-only test breakage is invisible in CI; codecov numbers are Linux/macOS-based. (`.github/workflows/gin.yml:36`)
- Untested error paths: GetRawData nil-body branch (context.go:907-909); SaveUploadedFile os.MkdirAll failure (context.go:617-619); ShouldBindBodyWith io.ReadAll failure (context.go:767-771); initFormCache non-ErrNotMultipart debugPrint (context.go:543-547); FormFile error return (context.go:595-598). Test evidence: TestContextGetRawData (context_test.go:2285-2294) covers only the success path. (`context_test.go:2285`)
- Untested edge branches elsewhere: debugPrint custom DebugPrintFunc hook (debug.go:58-61); debugPrintWARNINGDefault min-Go-version warning (debug.go:79-83); stack() continue-on-unreadable-source (recovery.go:126-127); H.MarshalXML EncodeToken error (utils.go:62-64); serveError write-error debugPrint (gin.go:683-686). (`debug.go:59`)
- codecov.yml sets project target 99% (threshold 99%) and patch target 99%; root package at 99.1% plus ginS at 0.0% still passes — the untested package is masked by the aggregate. (`codecov.yml:7`)
- Makefile TESTFOLDER regex only covers gin/binding/render for `make test` and the codecov upload; ginS, internal/bytesconv, internal/json coverage data never uploaded (bytesconv's 100% only visible via direct go test). (`Makefile:7`)
- internal/json has 4 build-tag-gated implementations (internal/json/go_json.go, internal/json/json.go, internal/json/jsoniter.go, internal/json/sonic.go) with no tests for any tag combination. (`internal/json/json.go:5`)
- Inferred: net.TCPListener.File() gained Windows support in a recent Go release; the test's Windows assumption is stale (exact Go version unconfirmed; weak evidence: observed go1.27.4 behavior + current pkg.go.dev/net docs). (`gin_integration_test.go:285`)

## Error Handling

Dimension scope: error handling across the core code (`gin.go`, `context.go`,
`routergroup.go`, `logger.go`, `recovery.go`, `binding/`, `internal/`) —
ignored errors, unchecked returns, swallowed errors in deferred calls, and
misleading error messages. All citations are repo-relative `path:line`.

### Findings

1. **[medium] TOML binding never runs the validator and double-decodes the body** — `binding/toml.go:34`.
   `decodeToml` calls `decoder.Decode(obj)` twice and returns the second call's result (`binding/toml.go:29-35`), and never calls `validate(obj)`. Every other binding validates after decoding (`binding/json.go:55`, `binding/yaml.go:34`, `binding/xml.go:32`, `binding/msgpack.go:36`, `binding/form.go:32`). Consequence: `binding:"required"` and other validator tags are silently unenforced for TOML request bodies. A probe against go-toml v2.2.2 (the version pinned in `go.mod`, output kept at `.artex/task-4/i438/tomlprobe-output.txt`) showed the second `Decode` returns `nil` for empty, single-document and trailing-comment bodies, so the double decode adds no EOF semantics in practice but can mask the first call's error. Recommendation: decode once and then `validate(obj)`; add a test that `binding:"required"` violations fail `ShouldBindTOML`.

2. **[medium] Bind and render errors are invisible in the default access log (ErrorTypePrivate filter)** — `logger.go:269`.
   The default logger records only `c.Errors.ByType(ErrorTypePrivate).String()` (`logger.go:269`). Bind failures are tagged `SetType(ErrorTypeBind)` (`context.go:679`, `context.go:690`) and render failures `ErrorTypeRender`; because `SetType` replaces rather than ORs the flags (`errors.go:45-48`), those errors are not `ErrorTypePrivate` and never appear in the access-log `ErrorMessage` column — see also `logger.go:184`. Recommendation: log `ByType(ErrorTypeAny)` or document the exclusion.

3. **[medium] Operational errors are swallowed behind debug-mode gates (Run*, serveError, multipart parse)** — `debug.go:108`.
   `debugPrintError` only prints `if err != nil && IsDebugging()` (`debug.go:107-111`); all five `Run*`/`RunListener` entry points defer to it (`gin.go:390`, `gin.go:511`, `gin.go:527`, `gin.go:550`, `gin.go:571`), so a server that dies at startup (port in use, bad socket path) logs nothing under `GIN_MODE=release`. `serveError` logs a failed write of the default 404/405 body only via `debugPrint` (`gin.go:683-686`), and `initFormCache` demotes client multipart parse failures to `debugPrint` and proceeds with empty form data (`context.go:543-546`). Recommendation: log `Run*` failures unconditionally; consider attaching multipart parse errors to `c.Errors`.

4. **[medium] Render failures leave responses truncated with the original status; error only lands in c.Errors** — `context.go:960`.
   `c.Render` writes the status first (`context.go:952`) and on `r.Render(c.Writer)` error only appends to `c.Errors` and aborts (`context.go:960-963`). Renderers stream into the `ResponseWriter` (e.g. `render/json.go:56-75`), so once body bytes are out the client keeps a truncated/invalid payload under the original (often 200) status; combined with finding 2, the failure is not even logged. Recommendation: surface render errors in the default logger; document the limitation.

5. **[low] ErrorLogger middleware writes all errors (including private ones) into the response body** — `logger.go:184`.
   `ErrorLoggerT` dumps `c.Errors.ByType(typ)` as JSON into the response body and `ErrorLogger()` defaults to `ErrorTypeAny` (`logger.go:174-187`). Since errors default to `ErrorTypePrivate` (`context.go:246`), mounting `ErrorLogger()` serializes internal error strings straight to clients. Recommendation: default to `ErrorTypePublic` or document the leak.

6. **[low] Deferred Close/Remove errors ignored (RunUnix socket cleanup, SaveUploadedFile, static handler)** — `gin.go:539`.
   `RunUnix` defers `os.Remove(file)` and `listener.Close()` with discarded errors (`gin.go:538-539`); `RunFd` defers `listener.Close()` (`gin.go:562`). `SaveUploadedFile` defers `out.Close()` after `io.Copy` and returns only the copy error, so a flush/close failure (e.g. disk full surfacing at close) is dropped and success is reported (`context.go:625-628`). `createStaticHandler` ignores `f.Close()` (`routergroup.go:235`). Recommendation: capture the deferred `Close` error in `SaveUploadedFile`.

7. **[low] Cookie() ignores url.QueryUnescape error although doc promises an unescaped value** — `context.go:946`.
   The doc comment says the cookie "is unescaped" (`context.go:938`) but `val, _ := url.QueryUnescape(cookie.Value)` discards the error and returns the still-escaped value on malformed `%`-sequences. Recommendation: return the unescape error or document the fallback.

8. **[low] Recovery middleware ignores DumpRequest error and stack() silently drops unreadable source files** — `recovery.go:74`.
   `httpRequest, _ := httputil.DumpRequest(...)` discards the error and logs an empty dump (`recovery.go:74`); `stack()` silently `continue`s when `os.ReadFile` of a source file fails (`recovery.go:125-128`), so panic traces lose source lines with no signal. Note: the `err.(error)` at `recovery.go:95` was checked and is safe — `brokenPipe` is only set under a successful `err.(*net.OpError)` assertion (`recovery.go:62`). Recommendation: log these failures at a low level.

9. **[low] XML/YAML bindings lack the nil-body guard JSON has, producing opaque EOF errors** — `binding/xml.go:21`.
   `xmlBinding.Bind` (`binding/xml.go:20-22`) and `yamlBinding.Bind` (`binding/yaml.go:21-23`) pass `req.Body` unguarded, unlike `jsonBinding.Bind` which returns a clear `errors.New("invalid request")` for nil body (`binding/json.go:34-36`). Body-less POSTs get a bare `EOF` from XML/YAML but "invalid request" from JSON — inconsistent 400 messages for the same client mistake. Recommendation: add the same guard.

10. **[low] Static file handler discards fs.Open error cause and answers a bare 404** — `routergroup.go:229`.
    `createStaticHandler` turns `fs.Open` failure into `c.Writer.WriteHeader(404)` plus the `noRoute` handler swap with no error recorded (`routergroup.go:227-234`); operators cannot distinguish permission problems from missing files. Recommendation: record the error via `c.Error(err)` or a log line.

11. **[low] Form binding silently ignores unknown tag options and mistyped 'default' option** — `binding/form_mapping.go:159`.
    In `tryToSetValue` only the `default` option is recognized (`binding/form_mapping.go:156-163`); a mistyped `defualt=` is silently dropped, the default never applies, and the field binds its zero value with no diagnostic. Combined with `setByForm` returning `(false, nil)` for absent keys (`binding/form_mapping.go:186-188`), a tag typo produces zero-value binding with no error anywhere. `setTimeField` similarly ignores the `time_utc` bool parse error (`binding/form_mapping.go:349`). Recommendation: error or debug-print on unrecognized options.

12. **[info] Route/engine configuration errors surface as panics rather than returned errors** — `routergroup.go:105`.
    `Handle` panics on an invalid method (`routergroup.go:104-106`), static handlers panic on params in the path (`routergroup.go:183`, `routergroup.go:205`), `addRoute` asserts path/method/handlers (`gin.go:337-339`), `LoadHTMLGlob`/`LoadHTMLFiles` use `template.Must` (`gin.go:260`, `gin.go:279`), `SetMode` panics on unknown mode (`mode.go:74`), and `Context.Error` panics on nil (`context.go:237-239`). All are startup/programming-time misuse, so panicking is defensible, but no error-returning alternatives exist for programmatic registration.

13. **[info] ClientIP()/RemoteIP() silently return empty string on IP parse failures** — `context.go:843`.
    `RemoteIP` discards the `net.SplitHostPort` error and returns `""` (`context.go:840-846`); `ClientIP` parses the result with `net.ParseIP` and returns `""` on nil (`context.go:822-825`, specifically the check at `context.go:823`). Documented as best-effort, but a misconfigured `RemoteAddr` (custom transports, unix sockets) yields an empty ClientIP in logs/billing with zero signal.

### Facts

- `gin.go:260` and `gin.go:279` — LoadHTMLGlob/LoadHTMLFiles wrap template parsing in template.Must, panicking on parse errors instead of returning them; LoadHTMLFiles also uses template.Must (same panic-on-parse-error pattern).
- `gin.go:684` — serveError logs a failed Write of the default 404/405 body via debugPrint only, a no-op unless GIN_MODE=debug (finding 3).
- `gin.go:539` / `gin.go:562` — RunUnix defers os.Remove(file) and listener.Close() ignoring their errors; RunFd defers listener.Close() ignoring its error (finding 6).
- `debug.go:108` / `gin.go:390` et al. — All Run*/RunListener entry points route error logging through debugPrintError, which only prints when IsDebugging() is true, so startup failures are silent in release mode; debugPrintError prints only when err != nil && IsDebugging(), gating all Run* startup error logging behind debug mode (finding 3).
- `context.go:545` — initFormCache demotes ParseMultipartForm errors to debugPrint and proceeds with empty form data (finding 3).
- `context.go:625` — SaveUploadedFile defers out.Close() ignoring the error after a successful io.Copy (finding 6).
- `context.go:946` — Cookie() ignores url.QueryUnescape error and may return the still-escaped value despite doc promising an unescaped value (finding 7).
- `context.go:237` — Context.Error panics on nil err by design (finding 12).
- `routergroup.go:105` — RouterGroup.Handle panics on invalid HTTP method instead of returning an error (finding 12); staticFileHandler panics when relativePath contains ':' or '*' (`routergroup.go:183`); StaticFS panics when relativePath contains ':' or '*' (`routergroup.go:205`); SetMode panics on unknown mode value (`mode.go:74`).
- `context.go:823` / `context.go:843` — ClientIP returns empty string when net.ParseIP fails on the RemoteIP result, discarding the error; RemoteIP discards the net.SplitHostPort error and returns empty string (finding 13).
- `context.go:690` — MustBindWith/BindUri return the raw error after AbortWithError so it is recorded via c.Errors too.
- `context.go:960` — Context.Render reports render failures only via c.Errors + Abort after status (and possibly partial body) writes; no status change (finding 4).
- `errors.go:45` / `errors.go:89` — SetType replaces the whole Type field rather than OR-ing flags, so combining error types silently drops the earlier flag; IsType uses bitwise AND while SetType replaces, making flag combination impossible despite 'flags' naming (finding 2).
- `logger.go:269` — Default access logger records only ErrorTypePrivate errors, so ErrorTypeBind/ErrorTypeRender failures never appear in access logs (finding 2).
- `logger.go:184` — ErrorLoggerT writes all matched errors (default ErrorTypeAny, including private) into the HTTP response body (finding 5).
- `logger.go:279` — Logger writes via fmt.Fprint(out, ...) ignoring the sink write error; a failing sink silently loses all request logs.
- `recovery.go:74` — Recovery middleware ignores httputil.DumpRequest error when logging the panic context (finding 8).
- `recovery.go:95` — Verified safe: err.(error) at recovery.go:95 cannot fail because brokenPipe is only set under a successful err.(*net.OpError) assertion (cross-checked at `recovery.go:62`).
- `recovery.go:125` — stack() silently continues (drops source lines) when os.ReadFile of a source file fails (finding 8).
- `routergroup.go:229` — createStaticHandler discards the fs.Open error and answers a bare 404 (noRoute swap); f.Close() error also ignored (finding 10).
- `binding/toml.go:34` — TOML binding calls decoder.Decode twice and never calls validate(obj); validation silently skipped and first-call error can be masked (finding 1).
- `binding/toml.go:31` — probe evidence anchor: Probe with go-toml v2.2.2: second Decode returns nil for empty/single-doc/trailing-comment bodies, so no EOF surfaces in practice (output at .artex/task-4/i438/tomlprobe-output.txt).
- `binding/xml.go:21` / `binding/yaml.go:23` — xmlBinding.Bind lacks the nil req.Body guard that jsonBinding.Bind has; yamlBinding.Bind lacks the nil req.Body guard that jsonBinding.Bind has (finding 9).
- `binding/json.go:34` — jsonBinding.Bind returns clear 'invalid request' error for nil request/body (reference for the XML/YAML inconsistency).
- `binding/msgpack.go:33` — msgpack decodes into &obj (pointer-to-interface), inconsistent with sibling bindings decoding into obj.
- `binding/protobuf.go:38` — protobuf binding returns nil unconditionally; validate(obj) is commented out so validator tags are unenforced (commented call at `binding/protobuf.go:40`; same class as finding 1).
- `binding/form_mapping.go:159` — Form tag options other than 'default' are silently ignored; a mistyped default= disables the default with no diagnostic (finding 11).
- `binding/form_mapping.go:186` — setByForm returns (false,nil) for absent keys without default, so tag typos bind zero values with no error (finding 11).
- `binding/form_mapping.go:349` — time_utc tag parse error ignored via isUTC, _ := strconv.ParseBool(...) (acceptable for optional tag, noted for completeness).
- `binding/form_mapping.go:271` — errUnknownType returned bare without field/type context.
- `internal/json/json.go:11` (and siblings `go_json.go`, `sonic.go`, `jsoniter.go`, plus `internal/bytesconv/*.go`) — internal/json and internal/bytesconv are thin build-tag wrappers; no error handling of their own, nothing to flag.
- `ginS/gins.go:137` — ginS wrappers delegate and correctly propagate Run* returned errors (`Run` itself is at line 137, with `RunTLS`/`RunUnix`/`RunFd` siblings).

### Summary

The dominant patterns are (a) genuine runtime errors demoted to debug-mode-only
logging (`debugPrint`/`debugPrintError`), invisible in release deployments;
(b) validation silently skipped in the TOML and protobuf bindings; and (c)
configuration misuse uniformly reported by panics, which is consistent and
startup-time, hence informational. No crash-level defects were found in the
panic-recovery path; the initially suspected unsafe `err.(error)` assertion in
`recovery.go:95` was disproven on re-read.


### Manifest fidelity appendix (`error-handling`) — verbatim from `.artex/task-4/audit-manifest/error-handling.json`

Findings, exactly as verified (severity — title — citation):

- **[medium]** TOML binding never runs the validator and double-decodes the body — `binding/toml.go:34`
- **[medium]** Bind and render errors are invisible in the default access log (ErrorTypePrivate filter) — `logger.go:269`
- **[medium]** Operational errors are swallowed behind debug-mode gates (Run*, serveError, multipart parse) — `debug.go:108`
- **[medium]** Render failures leave responses truncated with the original status; error only lands in c.Errors — `context.go:960`
- **[low]** ErrorLogger middleware writes all errors (including private ones) into the response body — `logger.go:184`
- **[low]** Deferred Close/Remove errors ignored (RunUnix socket cleanup, SaveUploadedFile, static handler) — `gin.go:539`
- **[low]** Cookie() ignores url.QueryUnescape error although doc promises an unescaped value — `context.go:946`
- **[low]** Recovery middleware ignores DumpRequest error and stack() silently drops unreadable source files — `recovery.go:74`
- **[low]** XML/YAML bindings lack the nil-body guard JSON has, producing opaque EOF errors — `binding/xml.go:21`
- **[low]** Static file handler discards fs.Open error cause and answers a bare 404 — `routergroup.go:229`
- **[low]** Form binding silently ignores unknown tag options and mistyped 'default' option — `binding/form_mapping.go:159`
- **[info]** Route/engine configuration errors surface as panics rather than returned errors — `routergroup.go:105`
- **[info]** ClientIP()/RemoteIP() silently return empty string on IP parse failures — `context.go:843`

Fact claims, exactly as verified:

- LoadHTMLGlob/LoadHTMLFiles wrap template parsing in template.Must, panicking on parse errors instead of returning them (`gin.go:260`)
- LoadHTMLFiles also uses template.Must (same panic-on-parse-error pattern) (`gin.go:279`)
- serveError logs a failed Write of the default 404/405 body via debugPrint only, a no-op unless GIN_MODE=debug (`gin.go:684`)
- RunUnix defers os.Remove(file) and listener.Close() ignoring their errors (`gin.go:539`)
- RunFd defers listener.Close() ignoring its error (`gin.go:562`)
- All Run*/RunListener entry points route error logging through debugPrintError, which only prints when IsDebugging() is true, so startup failures are silent in release mode (`gin.go:390`)
- initFormCache demotes ParseMultipartForm errors to debugPrint and proceeds with empty form data (`context.go:545`)
- SaveUploadedFile defers out.Close() ignoring the error after a successful io.Copy (`context.go:625`)
- Cookie() ignores url.QueryUnescape error and may return the still-escaped value despite doc promising an unescaped value (`context.go:946`)
- Context.Error panics on nil err by design (`context.go:237`)
- ClientIP returns empty string when net.ParseIP fails on the RemoteIP result, discarding the error (`context.go:823`)
- RemoteIP discards the net.SplitHostPort error and returns empty string (`context.go:843`)
- MustBindWith/BindUri return the raw error after AbortWithError so it is recorded via c.Errors too (`context.go:690`)
- Context.Render reports render failures only via c.Errors + Abort after status (and possibly partial body) writes; no status change (`context.go:960`)
- SetType replaces the whole Type field rather than OR-ing flags, so combining error types silently drops the earlier flag (`errors.go:45`)
- IsType uses bitwise AND while SetType replaces, making flag combination impossible despite 'flags' naming (`errors.go:89`)
- Default access logger records only ErrorTypePrivate errors, so ErrorTypeBind/ErrorTypeRender failures never appear in access logs (`logger.go:269`)
- ErrorLoggerT writes all matched errors (default ErrorTypeAny, including private) into the HTTP response body (`logger.go:184`)
- Logger writes via fmt.Fprint(out, ...) ignoring the sink write error (`logger.go:279`)
- debugPrintError prints only when err != nil && IsDebugging(), gating all Run* startup error logging behind debug mode (`debug.go:108`)
- Recovery middleware ignores httputil.DumpRequest error when logging the panic context (`recovery.go:74`)
- stack() silently continues (drops source lines) when os.ReadFile of a source file fails (`recovery.go:125`)
- Verified safe: err.(error) at recovery.go:95 cannot fail because brokenPipe is only set under a successful err.(*net.OpError) assertion (`recovery.go:95`)
- createStaticHandler discards the fs.Open error and answers a bare 404 (noRoute swap); f.Close() error also ignored (`routergroup.go:229`)
- RouterGroup.Handle panics on invalid HTTP method instead of returning an error (`routergroup.go:105`)
- staticFileHandler panics when relativePath contains ':' or '*' (`routergroup.go:183`)
- StaticFS panics when relativePath contains ':' or '*' (`routergroup.go:205`)
- SetMode panics on unknown mode value (`mode.go:74`)
- TOML binding calls decoder.Decode twice and never calls validate(obj); validation silently skipped and first-call error can be masked (`binding/toml.go:34`)
- Probe with go-toml v2.2.2: second Decode returns nil for empty/single-doc/trailing-comment bodies, so no EOF surfaces in practice (output at .artex/task-4/i438/tomlprobe-output.txt) (`binding/toml.go:31`)
- xmlBinding.Bind lacks the nil req.Body guard that jsonBinding.Bind has (`binding/xml.go:21`)
- yamlBinding.Bind lacks the nil req.Body guard that jsonBinding.Bind has (`binding/yaml.go:23`)
- jsonBinding.Bind returns clear 'invalid request' error for nil request/body (reference for the XML/YAML inconsistency) (`binding/json.go:34`)
- msgpack decodes into &obj (pointer-to-interface), inconsistent with sibling bindings decoding into obj (`binding/msgpack.go:33`)
- protobuf binding returns nil unconditionally; validate(obj) is commented out so validator tags are unenforced (`binding/protobuf.go:38`)
- Form tag options other than 'default' are silently ignored; a mistyped default= disables the default with no diagnostic (`binding/form_mapping.go:159`)
- setByForm returns (false,nil) for absent keys without default, so tag typos bind zero values with no error (`binding/form_mapping.go:186`)
- time_utc tag parse error ignored via isUTC, _ := strconv.ParseBool(...) (acceptable for optional tag, noted for completeness) (`binding/form_mapping.go:349`)
- errUnknownType returned bare without field/type context (`binding/form_mapping.go:271`)
- internal/json and internal/bytesconv are thin build-tag wrappers; no error handling of their own, nothing to flag (`internal/json/json.go:11`)
- ginS wrappers delegate and correctly propagate Run* returned errors (`ginS/gins.go:137`)

## Security Patterns

Audited: default-trust configuration (TrustedProxies / ClientIP), static file
serving (Static/StaticFS/StaticFile/StaticFileFS, fs.Dir), redirect handling
(trailing-slash / fixed-path / render.Redirect), TLS options, header injection
surfaces, debug logging leakage, unix socket permissions, and filepath handling.
Repo: gin v1.10.0 (version.go:8).

### Findings

- **[medium] Default engine trusts all proxies, enabling ClientIP spoofing** —
  gin.go:210 sets `trustedProxies: []string{"0.0.0.0/0", "::/0"}` and gin.go:200
  sets `ForwardedByClientIP: true` by default; `defaultTrustedCIDRs`
  (gin.go:33-42) trusts every IPv4/IPv6 address. With `RemoteIPHeaders` defaulting
  to `X-Forwarded-For`/`X-Real-IP` (gin.go:201), `validateHeader`
  (gin.go:471-490, decisive branch at gin.go:485) treats every request as coming
  from a trusted proxy and returns the attacker-controlled leftmost XFF entry,
  so `Context.ClientIP()` (context.go:802) is spoofable by default. The only
  mitigation is the debug-only warning in `Run*` (gin.go:392-395), which is a
  no-op in release mode (debug.go:53-56). Recommendation: default trustedProxies
  to empty/loopback and require explicit `SetTrustedProxies`, or validate the
  extracted IP with `net.ParseIP` before use.

- **[medium] Recovery middleware dumps request headers to logs with only
  Authorization redacted** — recovery.go:74-82 dumps the full request via
  `httputil.DumpRequest`; the redaction loop (recovery.go:76-81) masks only the
  `Authorization` header. Cookies (`Cookie`, `Set-Cookie`), `Proxy-Authorization`
  and custom token headers are logged verbatim on every panic, and in debug mode
  the full stack trace plus headers are printed (recovery.go:86-87).
  Recommendation: redact a full sensitive-header set or dump only method/path.

- **[low] Default logger writes raw query string (tokens/passwords) to access
  logs** — logger.go:273-277 appends `"?" + raw` to the logged path and the
  formatter (logger.go:152-160) prints it; credentials passed as query
  parameters persist in access logs by default. Recommendation: document
  prominently and/or provide a query-scrubbing option in `LoggerConfig`.

- **[low] RunUnix never tightens unix socket permissions** — gin.go:534
  `net.Listen("unix", file)` inherits umask-derived perms (typically 0755
  world-readable/traversable); no `os.Chmod` follows (gin.go:525-543), so any
  local user can talk to the API socket when it is placed in a shared directory.
  Recommendation: chmod the socket (e.g. 0660) after listen or document the
  umask caveat.

- **[low] v1.10.0 `Context.File` lacks CVE-2023-29401 mitigations** —
  context.go:1074-1076 passes `filepath` straight to `http.ServeFile` with no
  Windows-backslash / percent-encoded-slash normalization. That matches the
  pre-fix code of CVE-2023-29401 / GHSA-qppj-fm5r-hxr3, which upstream fixed in
  v1.9.1 (this repo pins v1.10.0, version.go:8, i.e. the "v1.9.0-line" File
  body). The exported `StaticFile` path (routergroup.go:166-170) inherits this.
  Practical impact is limited because the argument is developer-supplied, hence
  low severity. Recommendation: apply the upstream normalization fix or upgrade.

- **[info] X-Forwarded-Prefix is sanitized before use in redirects (no header
  injection found)** — gin.go:695-699: `path.Clean`, then `regSafePrefix`
  (gin.go:44) strips every char outside `[A-Za-z0-9/-]` and
  `regRemoveRepeatedChar` (gin.go:45) collapses repeats before the prefix is
  concatenated into the redirect path. CRLF/whitespace injection via this header
  is not possible.

- **[info] Internal redirect codes and Location construction are safe** —
  gin.go:720-732: 301 for GET / 307 otherwise; Location is built from
  `req.URL.String()` and delegated to `http.Redirect`, which sanitizes
  header-unsafe bytes; `redirectFixedPath` (gin.go:708-718) only redirects to
  paths found in the route tree.

- **[info] `Context.Redirect` performs no destination validation** —
  context.go:1047-1053 → render/redirect.go:20-26: any 3xx (or 201) code with
  the caller-supplied `Location` string goes to `http.Redirect` untouched
  (render/redirect.go:24). Open-redirect protection is entirely the caller's
  responsibility; `http.Redirect` still neutralizes CRLF and resolves relative
  references. Recommendation: document caller obligations; consider an
  allowlist helper for user-controlled locations.

- **[info] `RedirectFixedPath` case-insensitive fallback (off by default)** —
  gin.go:198 defaults it to false; when enabled, gin.go:642 and gin.go:712
  (`findCaseInsensitivePath`) can redirect `/Admin` → `/admin`, bypassing
  ACL middleware that relies on case-sensitive path checks. Recommendation:
  keep default off; warn in docs.

### Facts (positive/negative observations with evidence)

- StaticFS path traversal safety relies entirely on stdlib `http.Dir` /
  `http.FileServer`; gin's `createStaticHandler` adds no path sanitization of
  the user-controlled `filepath` param — routergroup.go:225-237 (`fs.Open(file)`
  precheck then `fileServer.ServeHTTP`) — routergroup.go:227.
- Directory listing is disabled by default: `gin.Static` uses `Dir(root, false)`
  (routergroup.go:198); `neuteredReaddirFile.Readdir` returns nil (fs.go:42-45)
  and the `onlyFilesFS` branch pre-writes 404 (routergroup.go:221-223).
- `StaticFile`/`StaticFileFS` (routergroup.go:166-170, routergroup.go:175) bypass the onlyFilesFS
  pre-404 and the `fs.Open` precheck, serving via `c.File`/`c.FileFromFS`
  (context.go:1074, context.go:1079); routes are fixed at registration time.
- Engine defaults trust all proxies: gin.go:210, gin.go:200, gin.go:33-42.
- The trusted-proxies warning is debug-only (gin.go:392-395; debug.go:53-56).
- `ClientIP` returns the `TrustedPlatform` header verbatim, unvalidated
  (context.go:804-808; header read at context.go:806), so a mis-set `TrustedPlatform` (e.g.
  `PlatformCloudflare`) lets any direct client spoof its IP.
- `validateHeader` walks XFF right-to-left stopping at the first untrusted IP
  (gin.go:476-488); with default trust-all CIDRs the leftmost entry wins.
- `X-Forwarded-Prefix` is sanitized (gin.go:695-699; regexes at gin.go:44-45).
- Internal redirects delegate Location safety to `http.Redirect` (gin.go:730).
- `render.Redirect` accepts any 3xx/201 with caller-supplied Location
  (render/redirect.go:21-24).
- No TLS options or skip-verify style flags exist in library code; grep for
  `InsecureSkipVerify|SkipVerify|TLSClientConfig|ListenAndServeTLS` hits only
  gin.go:507, gin.go:518 (`RunTLS` wrapper, no custom `tls.Config`), ginS/gins.go:142-146,
  and test files (gin_test.go:175-176, gin_integration_test.go:36-37).
- `RunUnix` never chmods the socket (gin.go:534-539; socket removed on exit at
  gin.go:539).
- `debugPrint` writes route tables, listen addresses, redirect targets and
  template names to `DefaultWriter` (os.Stdout, mode.go:41-42) only in debug
  mode (debug.go:63, debug.go:66; route printing debug.go:29-39).
- Recovery dumps full request headers, redacting only `Authorization`
  (recovery.go:74-90).
- Default logger includes the raw query string in logs (logger.go:273-277,
  `?`+raw append at logger.go:274).
- `FileAttachment` escapes quotes/backslashes (context.go:1089-1093,
  context.go:1097-1104, header set at context.go:1099), mitigating
  Content-Disposition header injection.
- `Context.File` = direct `http.ServeFile` (context.go:1074-1076, call at
  context.go:1075); repo version
  v1.10.0 (version.go:8) lacks the CVE-2023-29401 normalization.
- `RedirectFixedPath` defaults false (gin.go:198); case-insensitive lookup at
  gin.go:712.


### Manifest fidelity appendix (`security-patterns`) — verbatim from `.artex/task-4/audit-manifest/security-patterns.json`

Findings, exactly as verified (severity — title — citation):

- **[medium]** Default engine trusts all proxies (0.0.0.0/0, ::/0) with ForwardedByClientIP=true, enabling ClientIP spoofing — `gin.go:210`
- **[medium]** Recovery middleware dumps request headers to logs with only Authorization redacted — `recovery.go:76`
- **[low]** Default logger writes raw query string (tokens/passwords) to access logs — `logger.go:273`
- **[low]** RunUnix never tightens unix socket permissions — `gin.go:534`
- **[low]** v1.10.0 Context.File lacks CVE-2023-29401 mitigations (Windows path confusion in file serving) — `context.go:1074`
- **[info]** X-Forwarded-Prefix in trailing-slash redirects is regex-sanitized; no header injection — `gin.go:695`
- **[info]** Context.Redirect performs no destination validation; open-redirect safety delegated to caller/http.Redirect — `render/redirect.go:24`
- **[info]** RedirectFixedPath case-insensitive fallback can bypass case-sensitive route-based ACLs (off by default) — `gin.go:712`

Fact claims, exactly as verified:

- StaticFS path traversal safety relies entirely on stdlib http.Dir / http.FileServer; gin adds no custom path sanitization in createStaticHandler. (`routergroup.go:227`)
- Directory listing is disabled by default: gin.Static uses Dir(root, false) whose neuteredReaddirFile.Readdir returns nil, and the onlyFilesFS branch pre-writes 404 before FileServer runs. (`fs.go:42`)
- StaticFileFS/StaticFile skip the onlyFilesFS pre-404 and the fs.Open existence precheck used by StaticFS, serving directly via c.File / c.FileFromFS. (`routergroup.go:175`)
- Engine defaults trust ALL proxies: ForwardedByClientIP=true with trustedProxies 0.0.0.0/0 and ::/0, so any remote client is a trusted proxy for X-Forwarded-For/X-Real-IP. (`gin.go:210`)
- The 'don't trust all proxies' warning is emitted via debugPrint, which is a no-op outside debug mode, and only at Run* time. (`gin.go:392`)
- ClientIP returns the TrustedPlatform header (e.g. CF-Connecting-IP) verbatim without validating it is an IP or checking remote trust. (`context.go:806`)
- validateHeader walks X-Forwarded-For right-to-left stopping at the first untrusted IP; with the default trust-all CIDRs every entry is trusted and the client-controllable leftmost entry is returned. (`gin.go:485`)
- X-Forwarded-Prefix used in trailing-slash redirects is sanitized: path.Clean, then regex strips all chars outside [A-Za-z0-9/-] and collapses repeated slashes. (`gin.go:695`)
- Internal redirects use 301 for GET / 307 for other methods and delegate Location construction to http.Redirect, which sanitizes header-unsafe bytes and relative targets. (`gin.go:730`)
- Context.Redirect/render.Redirect perform no destination validation: any 3xx (or 201) code with any caller-provided Location string is passed straight to http.Redirect. (`render/redirect.go:24`)
- No TLS-related options or skip-verify style flags exist anywhere in the library code; InsecureSkipVerify appears only in test clients. (`gin.go:518`)
- RunUnix creates the unix socket with default umask-derived permissions and never tightens them (no os.Chmod), leaving it typically world-readable/writable per umask. (`gin.go:534`)
- debugPrint writes to DefaultWriter (os.Stdout by default) and leaks route tables, listen addresses, redirect paths and template names, but only when gin mode is debug (default). (`debug.go:66`)
- Recovery middleware dumps the full request (including all headers) into the error log on panic, redacting only the Authorization header. (`recovery.go:76`)
- The default Logger logs the full URL path including the raw query string, so tokens/passwords supplied via query parameters end up in access logs. (`logger.go:274`)
- FileAttachment escapes quotes/backslashes for ASCII filenames and URL-escapes non-ASCII ones, mitigating response header (CRLF) injection in Content-Disposition. (`context.go:1099`)
- Repo is gin v1.10.0 whose Context.File delegates directly to http.ServeFile with no Windows-backslash/%2f handling - matches the pre-fix state of CVE-2023-29401 (GHSA-qppj-fm5r-hxr3, fixed in v1.9.1). (`context.go:1075`)
- RedirectFixedPath (disabled by default) performs a case-insensitive route lookup before redirecting, which can let attackers reach case-protected routes that path-based ACLs expect to block. (`gin.go:712`)

## Dead Code

Audited repository: `github.com/gin-gonic/gin` @ `75ccf94d605a05fe24817fc2f166f6f2959d5cea` (v1.10.0).
Method: staticcheck U1000 (default build + `go_json`/`jsoniter`/`nomsgpack` tag configs), `deadcode -test ./...` (RTA), scripted usage counts of all 69 unexported production functions and all 613 exported declarations, manual review of every TODO/FIXME marker and commented-statement candidate.

### Summary

The production code is remarkably clean: staticcheck U1000 and the RTA reachability analysis agree that there is **no dead unexported function, method, type or constant in any production package**. All confirmed dead code is either (a) test scaffolding, (b) legacy build-tag-gated variants that can no longer compile under the module's Go version, or (c) exported API surface kept intentionally for external users. The most substantive finding is a semantic-drift case: `ErrorTypeRender` is declared but never applied, so render errors are silently typed `ErrorTypePrivate` instead.

### Findings

### 1. ErrorTypeRender declared but never applied to any error (medium)
- **errors.go:22** — `ErrorTypeRender ErrorType = 1 << 62` is documented as "used when Context.Render() fails", but no gin code path ever sets it. `Context.Render` (context.go:951) pushes render failures via `_ = c.Error(err)` (context.go:962), and `Context.Error` (context.go:236) defaults the type to `ErrorTypePrivate` (context.go:246). The only `SetType` calls in production use `ErrorTypeBind` (context.go:679, context.go:690).
- Consequence: a user filtering `c.Errors.ByType(ErrorTypeRender)` always gets an empty list; the documented contract is dead. Externally observable behavior, not just hygiene.
- **Recommendation:** either set `.SetType(ErrorTypeRender)` in `Context.Render` when `r.Render` fails, or deprecate/remove the constant. Note tests only mask it via `ErrorTypeAny` (errors_test.go:74), so adding the tag will not break existing tests.
- Severity rationale: misleading public semantics; the constant is exported and documented as live.

### 2. internal/bytesconv/bytesconv_1.19.go can never compile (build constraint contradicts go.mod go 1.20) (medium)
- **internal/bytesconv/bytesconv_1.19.go:5** — `//go:build !go1.20`, while go.mod (go.mod:3) declares `go 1.20`. Under Go ≥ 1.21 toolchains (which enforce the directive), the module cannot be built with a pre-1.20 toolchain at all, so this file is excluded from every viable build; only bytesconv_1.20.go (internal/bytesconv/bytesconv_1.20.go:5) is ever compiled. Since Go 1.19 toolchains merely *warn*, there is a residual edge case, hence "medium" not "high" confidence of removability.
- The file contains the legacy `unsafe.Pointer` struct-cast implementations of `StringToBytes` (internal/bytesconv/bytesconv_1.19.go:14) and `BytesToString` (internal/bytesconv/bytesconv_1.19.go:24) — exactly the kind of unsafe code that rots silently when never compiled.
- **Recommendation:** delete bytesconv_1.19.go and the `StringToBytes`/`BytesToString` comments pointing at the 1.19 variant; bump `ginSupportMinGoVer` alongside (see finding 4).

### 3. Unused field `data` in test struct, explicitly excluded from linters in CI config (low)
- **binding/binding_test.go:54** — `data *multipart.FileHeader` in `FooBarFileFailStruct` is unused (staticcheck U1000; confirmed the only U1000 hit under default, `go_json`, `jsoniter` and `nomsgpack` tag configs).
- The golangci config deliberately excludes this class of finding: `.golangci.yml:42` (`text: "`data` is unused"`, excluding `unused`/`structcheck`). The field exists intentionally to prove unexported fields are skipped by binding — a regression test by existence, not by assertion.
- **Recommendation:** acceptable to keep, but a test that asserts `binding` ignores unexported fields explicitly would let both the field-exception and the lint exclusion be removed.

### 4. ginSupportMinGoVer=18 guards an unreachable version-check branch; warning text stale (low)
- **debug.go:15** — `const ginSupportMinGoVer = 18`; **debug.go:79** prints "[WARNING] Now Gin requires Go 1.18+" when the running toolchain's minor version is below 18. With go.mod requiring `go 1.20` (go.mod:3), the comparison `v < 18` is unreachable in any build.
- Same stale-message class: the warning text itself ("requires Go 1.18+") understates the real floor (1.20).
- **Recommendation:** raise the constant to 20 (or drop the check) and update the message.

### 5. context_1.18_test.go is dead in practice (!go1.19 vs go.mod go 1.20) (low)
- **context_1.18_test.go:5** — `//go:build !go1.19` test file (`TestContextFormFileFailed18`, context_1.18_test.go:19) can only be built by Go 1.18 toolchains, which the `go 1.20` directive excludes from any supported configuration. Its `go1.19` twin (context_1.19_test.go:5,19) is the live variant.
- **Recommendation:** delete the 1.18 variant; it duplicates the 1.19 test verbatim modulo the name.

### 6. ErrorTypeNu: unused exported constant with copy-pasted doc comment (low)
- **errors.go:30** — `ErrorTypeNu = 2` has zero references in the repo (grep: only its declaration). Its doc comment "ErrorTypeNu indicates any other error." is a verbatim duplicate of `ErrorTypeAny`'s comment (errors.go:27-28); the name is itself truncated/unclear ("Nu" presumably from `nuHandlers` naming elsewhere).
- Also untyped (`ErrorType` vs the typed siblings), so it can't even be used where an `ErrorType` is expected without a conversion.
- **Recommendation:** remove `ErrorTypeNu`, or give it the intended meaning and a distinct doc comment. Removing it is API-affecting (exported), so deprecate first if external usage is a concern.

### 7. Commented-out code blocks: binding/protobuf.go:40 and disabled test gin_integration_test.go:389-402 (info)
- **binding/protobuf.go:40** — `// return validate(obj)` after `return nil` (binding/protobuf.go:39). The preceding comment (binding/protobuf.go:37-38) documents *why* validation is skipped for generated proto structs, so the commented call is a deliberate, documented decision — but it still shadows `validate`, which the surrounding package uses everywhere else.
- **gin_integration_test.go:389** — whole commented-out test `TestWithHttptestWithSpecifiedPort` (gin_integration_test.go:389-402), binds a fixed port `:8033` via `httptest.Server`. Dead test code; delete or revive under a port-skip guard.

### 8. Stale TODO markers: 4 of 6 reference tests/code that now exist or no longer exist (low)
All TODO/FIXME/XXX/HACK/BUG markers in the repo live in `_test.go` files (6 total):
- **context_test.go:37** — "Unit tests TODO" claims `Context.File` and `Context.Negotiate` lack tests; both are now tested (`c.File` at context_test.go:1000 in `TestContextRenderFile`, context_test.go:995; `c.Negotiate` six times at context_test.go:1185-1263).
- **debug_test.go:22** — lists `debugRoute`, a function that no longer exists anywhere in the repo, and `debugPrint` which *is* tested (debug_test.go:35, TestDebugPrint).
- **response_writer_test.go:15** — lists `Hijack`/`CloseNotify`/`Flush` as untested; all three are exercised (response_writer_test.go:114, response_writer_test.go:120, response_writer_test.go:123).
- **render/render_test.go:24** — "TODO unit tests / test errors" yet the file contains numerous error-path tests (e.g. lines 48, 70, 107, 204, 234).
Still-valid markers (keep): the bare `// TODO` at context_test.go:1130 (pool-reuse leak check — open, matches the note at context_test.go:41) and "TODO unit tests" at render/render_msgpack_test.go:18 (the file has only the single happy-path `TestRenderMsgPack`).
- **Recommendation:** delete the four stale markers to keep the remaining signal trustworthy.

### 9. ginS package: 25 exported wrappers unreachable in-tree with zero test coverage (API surface) (info — API surface, not defects)
`deadcode -test ./...` reports all of ginS/gins.go's functions unreachable from any in-tree call graph, because the package has no tests and no in-tree callers (first entries at ginS/gins.go:18 `engine`, ginS/gins.go:26 `LoadHTMLGlob`, ..., ginS/gins.go:137 `Run`, ginS/gins.go:144, ginS/gins.go:151, ginS/gins.go:158). This is a package-level singleton facade for external users; every wrapper is a one-line delegation to `gin.Engine`. Consequence worth noting: the ginS package currently has **zero test coverage** — a `gins.go` regression (e.g. a typo in a wrapper) would not be caught by CI. Recorded as API surface per dimension scope; the coverage gap is the actionable part.

### 10. Exported APIs unused in-tree: Version, BindWith, CreateTestContext/Only (API surface) (info — API surface, not defects)
From the 613-declaration usage scan, exported identifiers with zero in-tree references (excluding their own declarations):
- **version.go:8** — `Version` ("v1.10.0") is never referenced in-tree; it is the standard embeddable version constant.
- **deprecated.go:17** — `Context.BindWith` (Deprecated) is referenced only by its own deprecation test (deprecated_test.go:28); by design.
- **errors.go:22 / errors.go:30** — `ErrorTypeRender` and `ErrorTypeNu`, covered by findings 1 and 6 (listed here because they are also plain API surface).
- **test_helpers.go:10 / test_helpers.go:19** — `CreateTestContext`/`CreateTestContextOnly` are exercised only by the repo's own tests; they are public test utilities, by design.
No undocumented "orphaned" exported API was found beyond the above.

### Verified-clean areas (negative results, per scope)

- **Unexported functions/methods:** all 69 production-file unexported functions have at least one non-declaration reference (scripted word-count scan, `.artex/task-4/deadcode_usage_scan.ps1`); staticcheck U1000 reports no function-level findings; `deadcode -test` reports none outside ginS. Whole-file negative results include utils.go:1 (the package's production identifiers) and debug.go:1 (the debug/mode machinery). Includes subtle cases checked by hand: `escapeQuotes` (context.go:1091, used context.go:1134), `parseIP` (gin.go:494, used gin.go:473), `countSections` (tree.go:102, used by `Engine.addRoute`), `bufApp` (path.go:127), `shiftNRuneBytes` (tree.go:697), `MapFormWithTag` (binding/form_mapping.go:38, used by tests + public API), `validate` (binding/binding.go:117 and nomsgpack twin binding/binding_nomsgpack.go:111, called from 12 binding implementations).
- **Unexported struct fields:** staticcheck U1000 (which covers unused struct fields) reports only the `data` test field (finding 3) under every tag configuration tested; no production struct has an unused unexported field. `internalEngine` (ginS/gins.go:16) is used by every wrapper.
- **Unexported constants:** `abortIndex` (context.go:51), `defaultMemory` (binding/form.go:12), `defaultMultipartMemory` (gin.go:24), `noWritten`/`defaultStatus` (response_writer.go:15-16), `stackBufSize` (path.go:22, tree.go:677), `debugCode`/`releaseCode`/`testCode` (mode.go:28-30), logger color constants (logger.go:30-32) — all referenced.
- **Unreachable branches:** reviewed `Engine.Run*` guards (gin.go:513, isUnsafeTrustedProxies), `ClientIP` trusted-platform/AppEngine fallbacks (context.go:804-817), `tree.go` case-insensitive walk (tree.go:795-820), `bodyAllowedForStatus` switch (context.go:872) — all reachable from public entry points or external state; no dead branches found. The only "structurally unreachable" branch is the Go-version guard in finding 4.
- **Commented-out statements:** all other regex hits (50+) are doc-comment examples (context.go:168, context.go:398-438, errors.go:128-131, routergroup.go:165-196, auth.go:65, auth.go:113, ginS/gins.go:112), not disabled code.
- **Test scaffolding false positives:** `somefunction` (utils_test.go:92) is deliberately used by `TestFunctionName` (utils_test.go:89); `hook`/`Read` (binding/binding_test.go:1339-1343) used at binding/binding_test.go:1351; `handlerTest1/2` (gin_test.go:698-699) used in route tests; `isWindows` (gin_integration_test.go:561) used by the Skip guard in the same file.
- **`context_appengine.go`** (context_appengine.go:5, `//go:build appengine`): not compiled in the default configuration but its `init()` sets `defaultPlatform` (gin.go:31) which is read at gin.go:202 — live under its tag, not dead.


### Manifest fidelity appendix (`dead-code`) — verbatim from `.artex/task-4/audit-manifest/dead-code.json`

Findings, exactly as verified (severity — title — citation):

- **[medium]** ErrorTypeRender declared but never applied to any error — `errors.go:22`
- **[medium]** internal/bytesconv/bytesconv_1.19.go can never compile (build constraint contradicts go.mod go 1.20) — `internal/bytesconv/bytesconv_1.19.go:5`
- **[low]** Unused field `data` in test struct, explicitly excluded from linters in CI config — `binding/binding_test.go:54`
- **[low]** ginSupportMinGoVer=18 guards an unreachable version-check branch; warning text stale — `debug.go:15`
- **[low]** context_1.18_test.go is dead in practice (!go1.19 vs go.mod go 1.20) — `context_1.18_test.go:5`
- **[low]** ErrorTypeNu: unused exported constant with copy-pasted doc comment — `errors.go:30`
- **[info]** Commented-out code blocks: binding/protobuf.go:40 and disabled test gin_integration_test.go:389-402 — `binding/protobuf.go:40`
- **[low]** Stale TODO markers: 4 of 6 reference tests/code that now exist or no longer exist — `context_test.go:37`
- **[info]** ginS package: 25 exported wrappers unreachable in-tree with zero test coverage (API surface) — `ginS/gins.go:18`
- **[info]** Exported APIs unused in-tree: Version, BindWith, CreateTestContext/Only (API surface) — `version.go:8`

Fact claims, exactly as verified:

- staticcheck U1000 reports exactly one unused identifier in-tree: field `data` in binding/binding_test.go:54; identical result under go_json, jsoniter and nomsgpack tag configs. (`binding/binding_test.go:54`)
- All 69 unexported production functions have at least one non-declaration reference in-tree (scripted usage scan + staticcheck U1000 + deadcode RTA agree); no dead unexported functions. (`utils.go:1`)
- deadcode -test ./... reports 25 exported ginS/gins.go wrapper functions unreachable in-tree (no tests, no in-tree callers): API surface with zero test coverage. (`ginS/gins.go:18`)
- ErrorTypeNu (errors.go:30) has zero references in-tree and a doc comment copy-pasted from ErrorTypeAny (errors.go:27-28). (`errors.go:30`)
- ErrorTypeRender (errors.go:22) is never applied: Context.Render pushes errors via _ = c.Error(err) which defaults to ErrorTypePrivate (context.go:246); SetType used only with ErrorTypeBind (context.go:679, 690). (`errors.go:22`)
- internal/bytesconv/bytesconv_1.19.go (!go1.20, line 5) can never compile because go.mod (line 3) declares go 1.20 (enforced by Go >= 1.21 toolchains); only bytesconv_1.20.go is ever built. (`internal/bytesconv/bytesconv_1.19.go:5`)
- context_1.18_test.go (!go1.19, line 5) is dead in practice: only Go 1.18 toolchains can build it, excluded by the go 1.20 module directive; live twin is context_1.19_test.go. (`context_1.18_test.go:5`)
- ginSupportMinGoVer = 18 (debug.go:15) guards a version-warning branch (debug.go:79) that can no longer fire under go 1.20+; warning text understates the real floor. (`debug.go:15`)
- Two genuine commented-out code blocks: binding/protobuf.go:40 (// return validate(obj), documented decision at :37-38) and gin_integration_test.go:389-402 (disabled test TestWithHttptestWithSpecifiedPort); all other commented-statement regex hits are doc examples. (`binding/protobuf.go:40`)
- All 6 TODO markers live in test files, zero in production code; 4 are stale: context_test.go:37 (File/Negotiate now tested at :995/:1185-1263), debug_test.go:22 (debugRoute no longer exists; debugPrint tested at :35), response_writer_test.go:15 (Hijack/CloseNotify/Flush tested at :114/:120/:123), render/render_test.go:24 (error tests exist). (`context_test.go:37`)
- Exported APIs unused in-tree (API surface, not defects): Version (version.go:8), BindWith (deprecated.go:17, only its own deprecation test), CreateTestContext/CreateTestContextOnly (test_helpers.go:10/:19, test utilities). (`version.go:8`)
- Verified-clean negative results: no unused unexported struct fields/consts in production (U1000 across 4 tag configs); no unreachable branches in gin.go/tree.go/context.go hot paths; context_appengine.go (appengine tag) is live under its tag. (`debug.go:1`)
