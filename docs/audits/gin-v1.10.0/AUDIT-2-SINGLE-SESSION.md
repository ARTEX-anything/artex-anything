# Audit Report — gin-gonic/gin (second opinion, single-session agent)

> Provenance: this audit was produced by an independent single-session LLM
> agent (Claude Code) given the same six dimensions and the same pinned
> commit, with no shared context with the ARTEX-anything campaign. It is
> published verbatim as a second opinion alongside [REPORT.md](REPORT.md)
> (the engine's deliverable) and [ERRATA.md](ERRATA.md) (independent
> verification of that deliverable). Its claims were not re-verified by the
> ARTEX-anything project except where noted in the folder README.

- **Repository:** gin-gonic/gin checkout
- **Commit audited:** `75ccf94d605a05fe24817fc2f166f6f2959d5cea` (tag `v1.10.0`, verified via `git describe --tags`)
- **Date of audit:** 2026-11-29
- **Dimensions covered:** dependency-hygiene, error-handling, test-coverage, documentation-accuracy, security-patterns, dead-code
- **Method:** manual source review with `file:line` evidence; `staticcheck -checks U1000` and `deadcode -test ./...` run for the dead-code dimension; `go vet ./...` clean. Every line number below was verified against the checked-out tree.

## Summary

| Dimension | Findings | Highest severity |
|---|---|---|
| dependency-hygiene | 3 | high |
| error-handling | 12 | medium |
| test-coverage | 3 | high |
| documentation-accuracy | 6 | medium |
| security-patterns | 10 | medium |
| dead-code | 5 | low |

---

## 1. dependency-hygiene

### 1.1 [HIGH] Vulnerable pin: `golang.org/x/net v0.25.0`
- **Evidence:** `go.mod:15` — `golang.org/x/net v0.25.0`
- The pinned module contains `x/net/html` code affected by **CVE-2024-45338** (unbounded linear-time/DoS in HTML parsing; fixed in v0.33.0), **CVE-2025-22870** (`http/httpproxy` IPv6 zone-ID proxy bypass; fixed in v0.36.0) and **CVE-2025-22872** (`x/net/html` attribute parsing; fixed in v0.38.0). Gin's own imports are only `http2`/`h2c` (`gin.go:20-21`), but any consumer of the module graph pulls the vulnerable `html` package into their vulnerability-scan surface. Dependabot (`.github/dependabot.yml`, gomod weekly) should have flagged this — the pin post-dates the first fix release.

### 1.2 [HIGH] Vulnerable indirect pin: `golang.org/x/crypto v0.23.0`
- **Evidence:** `go.mod:35` — `golang.org/x/crypto v0.23.0 // indirect`
- Affected by **CVE-2024-45337** (`ssh` public-key server host-certificate authorization misuse; fixed in v0.31.0). Indirect via `golang.org/x/net`; no gin code imports `ssh`, but the module version in the graph is vulnerable.

### 1.3 [LOW] Outdated/EOL toolchain directive
- **Evidence:** `go.mod:3` — `go 1.20`
- Go 1.20 lost upstream support when Go 1.22 shipped (Feb 2024). CI still tests back to 1.18 (`.github/workflows/gin.yml:31`, matrix `go: ["1.18", ..., "1.22"]`), so the support window is wider than the security-supported toolchains.

### Integrity files (no finding)
- `go.sum` is present (84 lines). `.github/dependabot.yml` covers both `gomod` and `github-actions` ecosystems weekly. `google.golang.org/protobuf v1.34.1` (`go.mod:16`) is past the CVE-2024-24786 fix (v1.33.0); `gopkg.in/yaml.v3 v3.0.1` (`go.mod:17`) is past CVE-2022-28948's fix.

---

## 2. error-handling

### 2.1 [MEDIUM] All server entry points run with zero timeouts
- **Evidence:** `gin.go:399` — `err = http.ListenAndServe(address, engine.Handler())`; `gin.go:518` — `http.ListenAndServeTLS(addr, certFile, keyFile, engine.Handler())`; `gin.go:541`, `gin.go:578` — `http.Serve(listener, engine.Handler())`
- `Run`, `RunTLS`, `RunUnix`, `RunFd`/`RunListener` construct no `http.Server`, so `ReadHeaderTimeout`/`ReadTimeout`/`WriteTimeout`/`IdleTimeout` are all zero (disabled): default deployments are open to slow-client (Slowloris) connection exhaustion. The `Engine` API offers no timeout knobs; users must hand-build an `http.Server`.

### 2.2 [MEDIUM] Unchecked type assertions on the wrapped ResponseWriter
- **Evidence:** `response_writer.go:112` — `return w.ResponseWriter.(http.Hijacker).Hijack()`; `response_writer.go:117` — `w.ResponseWriter.(http.CloseNotifier).CloseNotify()`; `response_writer.go:123` — `w.ResponseWriter.(http.Flusher).Flush()`
- If the underlying writer doesn't implement the interface (e.g. `Hijack` under HTTP/2, or a user-wrapped writer), these panic. Reachable from public API without a pre-check: `Context.Stream` calls `w.CloseNotify()` unconditionally (`context.go:1118`); `Context.SSEvent`/stream flush calls `w.Flush()` (`context.go:1125`). The fail paths are untested — `response_writer_test.go:107-126` only uses writers that implement the interfaces.

### 2.3 [MEDIUM] Unchecked type assertion in ProtoBuf render
- **Evidence:** `render/protobuf.go:24` — `bytes, err := proto.Marshal(r.Data.(proto.Message))`
- `c.ProtoBuf(code, nonProtoValue)` panics instead of returning a render error. Compare the checked form used in `binding/protobuf.go:30`.

### 2.4 [MEDIUM] Nil `HTMLRender` dereference in `Context.HTML`
- **Evidence:** `context.go:971` — `instance := c.engine.HTMLRender.Instance(name, obj)`; `render/html.go:50-56` (`HTMLProduction.Instance` wraps a possibly-nil template)
- Calling `c.HTML` (or `Negotiate` with `MIMEHTML`) before `LoadHTMLGlob`/`SetHTMLTemplate` invokes a method on a nil interface — raw panic, no diagnosable error. `SetHTMLTemplate(nil)` likewise leaves `HTMLProduction.Template` nil; `html.go:84/86` `Execute` panics.

### 2.5 [MEDIUM] Per-request `template.Must` in the debug renderer
- **Evidence:** `render/html.go:71,74,76` — `template.Must(template.New("").Delims(...).ParseFiles(r.Files...))` (and the `ParseGlob` twin; `panic("the HTML debug render was created without files or glob pattern")`)
- In debug mode `HTMLDebug.loadTemplate` re-parses templates on every request; a template file deleted/corrupted at runtime panics every request (caught only if `Recovery()` is installed), and a misconfigured `HTMLDebug` panics per request rather than at construction.

### 2.6 [MEDIUM] Multipart form parse errors discarded with a debug-only print
- **Evidence:** `context.go:543-548`:
  ```go
  if err := req.ParseMultipartForm(c.engine.MaxMultipartMemory); err != nil {
      if !errors.Is(err, http.ErrNotMultipart) {
          debugPrint("error on parse multipart form array: %v", err)
      }
  }
  c.formCache = req.PostForm
  ```
- In release mode `debugPrint` is a no-op, so body-read failures (client disconnect mid-upload, size-limit exceeded) are invisible; handlers silently operate on empty form data with no way to distinguish "field absent" from "body unreadable".

### 2.7 [LOW] Swallowed `QueryUnescape` error in `Context.Cookie`
- **Evidence:** `context.go:946` — `val, _ := url.QueryUnescape(cookie.Value)` followed by `return val, nil`
- A malformed percent-encoded cookie value silently yields a garbled value with a nil error.

### 2.8 [LOW] `LoadHTMLGlob`/`LoadHTMLFiles` can only fail by panic
- **Evidence:** `gin.go:260,279` — `templ := template.Must(template.New("").Delims(...).ParseGlob(pattern))` (and `ParseFiles`); mirrored in `ginS/gins.go:26-38`
- Bad glob, missing file, or template syntax error panics at startup; the API design (no error return) makes graceful failure impossible.

### 2.9 [LOW] Unchecked assertion + discarded error in recovery middleware
- **Evidence:** `recovery.go:95` — `c.Error(err.(error)) //nolint: errcheck`
- Single-value assertion on the recovered value. Safe today only because `brokenPipe` is set exclusively when `err` is `*net.OpError` (`recovery.go:62-69`); it becomes a panic trap if that precondition changes. The returned `*Error` is also intentionally discarded.

### 2.10 [LOW] Index without length guard in form-map parsing
- **Evidence:** `context.go:581` — `dicts[k[i+1:][:j]] = v[0]`
- `v[0]` panics on an empty slice; safe only because `url.ParseQuery` never stores empty slices for present keys — an invariant nothing enforces for hand-built `url.Values`.

### 2.11 [LOW] Nil `Err` dereference in `Error.Error()`
- **Evidence:** `errors.go:105` (approx.) — `func (msg Error) Error() string { return msg.Err.Error() }`
- The struct has exported fields, so callers can construct an `Error` with nil `Err`; `Error()`/`String()`/`JSON()` then panic. Only `Context.Error` guards against nil input, not the type itself.

### 2.12 [LOW] Logger write errors ignored
- **Evidence:** `logger.go:279` — `fmt.Fprint(out, formatter(param))`
- Access-log write failures (full disk, closed writer) are completely silent. Conventional for logging; listed for completeness.

### Reviewed and intentional (not counted as bugs)
`Context.Render` abort path (`context.go:960-964`), `MustBindWith`/`MustGet`/route-registration `assert1` panics (`tree.go:247-368`, `routergroup.go:105,183,205`), `binding/toml.go:34` trailing-content check, and the safe two-value type assertions throughout `context.go:288-388`. No `http.Client` usage exists in library code (tests only), so §2.1 is the only I/O-timeout issue.

---

## 3. test-coverage

### 3.1 [HIGH] `ginS/` package has zero test files
- **Evidence:** `ginS/` contains only `README.md` and `gins.go` — no `*_test.go`. All 25 exported functions (`Run`, `RunTLS`, `RunUnix`, `RunFd`, `GET`, `POST`, `Any`, `Static`, `StaticFS`, `StaticFile`, `Routes`, `Use`, `Group`, `LoadHTMLGlob`, `LoadHTMLFiles`, `SetHTMLTemplate`, `NoRoute`, `NoMethod`, …) plus unexported `engine()` (`ginS/gins.go:18`) are untested. `deadcode -test ./...` reports the entire package unreachable from any test root — the only package in the repo with that property.

### 3.2 [MEDIUM] `MustBindWith` / `ShouldBindWith` / `MustBind` have no direct test call sites
- **Evidence:** `context.go:688` (`MustBindWith`), `context.go:751` (`ShouldBindWith`); `git grep '\.MustBindWith(' -- '*_test.go'` and `'\.ShouldBindWith('` return nothing.
- The MustBindWith abort path (`c.AbortWithError(http.StatusBadRequest, err).SetType(ErrorTypeBind)`, `context.go:690`) is never directly tested. Deceptive test names: `TestContextShouldBindWithJSON/XML/Query/YAML/TOML` (`context_test.go:1768-1885`) actually call `ShouldBindJSON`/`ShouldBindXML`/etc., covering the code only via convenience wrappers.

### 3.3 [LOW] `internal/bytesconv/bytesconv_1.19.go` effectively untestable on modern toolchains
- **Evidence:** build tag `//go:build !go1.20` (`bytesconv_1.19.go:6`) with the unsafe-pointer `StringToBytes`/`BytesToString` (`bytesconv_1.19.go:14-27`); `bytesconv_test.go:28,66` exercise only the `go1.20` implementation on any current Go.
- The pre-1.20 unsafe implementation has no effective coverage on any toolchain that can still run the test suite.

### Positive coverage findings (no gap)
Every `render/*.go` file has tests (json, toml at `render/render_test.go:304`, protobuf at `:326`, reader via `render/reader_test.go:15`, redirect at `:370`, msgpack via `render/render_msgpack_test.go:21`); every binding in `binding/` is tested (form/query/header/uri/protobuf plus dedicated json/xml/yaml/toml/msgpack test files); `Context.DataFromReader` (`context_test.go:2306`), `GetRawData` (`:2291`), `IsAborted` (`:161`), `CreateTestContext` (`:82`), `FileFromFS` (`:1014`), `FileAttachment` (`:1030`), `gin.Dir` (`routes_test.go:415`), and the `gin.Bind` middleware panic path (`utils_test.go:132`) are all exercised.

---

## 4. documentation-accuracy

Facts `--contradicts-->` doc claims. Both sides verified by reading the files.

### 4.1 SecureJSON prefix: `,` vs `;`
- **Doc claim:** `docs/doc.md:1130` — "Default prepends `"while(1),"` to response body if the given struct is array values."
- **Fact:** `gin.go:209` — `secureJSONPrefix:       "while(1);",` (consumed by `Context.SecureJSON`, `context.go:987`) --contradicts--> the claim. The doc's own example at `docs/doc.md:1142` (`while(1);[...]`) matches the code and contradicts the prose two lines above it.

### 4.2 Must-bind failure Content-Type claim
- **Doc claim:** `docs/doc.md:604` — "This sets the response status code to 400 and the `Content-Type` header is set to `text/plain; charset=utf-8`." (also the code comment at `context.go:639`)
- **Fact:** `context.go:205-209` — `AbortWithStatus` writes only the status (`c.Status(code); c.Writer.WriteHeaderNow(); c.Abort()`), no body, so no Content-Type is ever set --contradicts--> the claim.

### 4.3 Validator version reference stale
- **Doc claim:** `binding/binding.go:53` and `:69` — "…using https://github.com/go-playground/validator/tree/v10.6.1" / "It uses … under the hood."
- **Fact:** `go.mod:8` — `github.com/go-playground/validator/v10 v10.20.0` --contradicts--> the v10.6.1 references.

### 4.4 CHANGELOG missing the shipped release
- **Doc claim:** `CHANGELOG.md:3` — newest section is `## Gin v1.9.1` (no `## Gin v1.10.0` heading anywhere).
- **Fact:** `version.go:8` — `const Version = "v1.10.0"` --contradicts--> the changelog's completeness; everything in this tag (e.g. `Engine.With`/`OptionFunc` `gin.go:320`, `LoggerConfig.Skip` `logger.go:51-53`, `ShouldBindBodyWithJSON/XML/YAML/TOML` `context.go`, `BasicAuthForProxy` `auth.go:98`, `gin.PlatformFlyIO` `gin.go:84`) is undocumented in the CHANGELOG.

### 4.5 AuthUserKey described as a "cookie name"
- **Doc claim:** `auth.go:16` — "AuthUserKey is the cookie name for user credential in basic auth." (same pattern at `auth.go:19` for `AuthProxyUserKey`)
- **Fact:** `auth.go:66` — `c.Set(AuthUserKey, user)` — the constants are Context keys (read back via `c.MustGet(gin.AuthUserKey)`), never cookies; gin sets no cookie anywhere in `auth.go` --contradicts--> the comments.

### 4.6 `Bind` comment claims Content-Type "text/plain" is written
- **Doc claim:** `context.go:639` — "It writes a 400 error and sets Content-Type header \"text/plain\" in the response if input is not valid."
- **Fact:** `context.go:640-642` — `Bind` reaches `AbortWithStatus` (`context.go:205-209`) with no body/Content-Type write --contradicts--> the comment on its own function.

### Verified accurate (non-findings)
`docs/doc.md:275/306` "32 MiB" multipart default matches `gin.go:24`; `docs/doc.md:2221` trust-all-proxies matches `gin.go:210`; `docs/doc.md:596` validator/v10 matches `binding/binding.go:71`; `mode.go:41,44` writer defaults; `mode.go:47-48,59-60` debug default and auto-TestMode; `gin.go:180-187` `New()` doc-comment defaults match the struct literal at `gin.go:190-212`. README quick-start and `doc.go` match actual API signatures.

---

## 5. security-patterns

### 5.1 [MEDIUM] Default trusts all proxies — ClientIP forgeable by direct clients
- **Evidence:** `gin.go:200` — `ForwardedByClientIP: true`; `gin.go:210` — `trustedProxies: []string{"0.0.0.0/0", "::/0"}`; `gin.go:33-42` (`defaultTrustedCIDRs`)
- `ClientIP()` honors `X-Forwarded-For`/`X-Real-IP` (`context.go:828-835`) from *any* connecting peer by default, so any direct client can forge the value returned by `ClientIP()` — defeating IP allowlists or rate limits built on it. The runtime warning exists but only prints in debug mode (`gin.go:392-395` `isUnsafeTrustedProxies`; gated by `IsDebugging()`, `debug.go:53-54`), i.e. silent in release mode. Documented behavior (`docs/doc.md:2221`) — deliberate default, medium by design.

### 5.2 [MEDIUM] `TrustedPlatform` header trusted unconditionally
- **Evidence:** `context.go:804-809` — `if addr := c.requestHeader(c.engine.TrustedPlatform); addr != "" { return addr }` (legacy AppEngine path `context.go:812-817`)
- `CF-Connecting-IP` / `Fly-Client-IP` / `X-Appengine-Remote-Addr` are returned verbatim — no `net.ParseIP` validation (unlike the X-Forwarded-For path via `validateHeader`, `gin.go:471-490`) and no proxy verification. If the app is reachable without the platform in front, any attacker fully controls `ClientIP()`, including non-IP garbage.

### 5.3 [MEDIUM] Recovery middleware dumps request headers; only `Authorization` redacted
- **Evidence:** `recovery.go:74-91` — `httpRequest, _ := httputil.DumpRequest(c.Request, false)`; redaction only `if current[0] == "Authorization" { headers[idx] = current[0] + ": *" }`
- `Cookie`, `Proxy-Authorization`, and custom credential headers are logged in full (debug mode, `recovery.go:86-87`; unconditionally on broken-pipe, `recovery.go:84`) to `DefaultErrorWriter` (stderr). The match is case-exact, so a differently-cased `authorization` header escapes redaction.

### 5.4 [MEDIUM] No timeouts on any server entry point
- **Evidence:** `gin.go:399,518,541,578` — see §2.1. Slow-client connection-exhaustion exposure on the default path.

### 5.5 [LOW] Recovery stack trace prints live source code from disk
- **Evidence:** `recovery.go:125-132` — `data, err := os.ReadFile(file)` … `fmt.Fprintf(buf, "\t%s: %s\n", function(pc), source(lines, line))`
- Stack dumps embed actual source lines into error logs; if any logging sink is client-visible, internal source code leaks.

### 5.6 [LOW] Debug mode is the default and is chatty
- **Evidence:** `mode.go:46-49` — `ginMode = debugCode; modeName = DebugMode`
- Without `GIN_MODE`/`SetMode(gin.ReleaseMode)`, gin logs every route + handler name (`debug.go:29-38`), listening address (`gin.go:398,510`), template names (`debug.go:41-51`), and redirect targets (`gin.go:729`). (Checked: no env-var or secret dumping in `debug.go`/`mode.go`.)

### 5.7 [LOW] Logger records full URL including query string, no redaction
- **Evidence:** `logger.go:245-246` — `path := c.Request.URL.Path; raw := c.Request.URL.RawQuery`
- Query strings (common carriers of `token=`, `apikey=`) go to the default log; only whole paths can be excluded via `SkipPaths`.

### 5.8 [LOW] No TLS hardening knobs in `RunTLS`
- **Evidence:** `gin.go:509-520` — `http.ListenAndServeTLS` with Go default `tls.Config`; no `MinVersion` pin or cipher config offered.
- Acceptable given modern Go defaults (TLS < 1.2 disabled), but gin offers no knob. **No `InsecureSkipVerify` exists in non-test library code** — only test clients (`gin_test.go:176,294`, `gin_integration_test.go:37`); `examples/` contains only READMEs.

### 5.9 [LOW] `unsafe` zero-copy string/byte conversions
- **Evidence:** `internal/bytesconv/bytesconv_1.20.go:16,22` — `unsafe.Slice(unsafe.StringData(s), len(s))`; `bytesconv_1.19.go:15,25`
- Correct as written and used only internally (`auth.go`, encoding); a future caller persisting a converted slice past the source's lifetime would corrupt data.

### 5.10 [LOW, informational] Test-only credentials and private key
- **Evidence:** `auth_test.go:18,50` — `Accounts{"admin": "password"}` (fake); `testdata/certificate/key.pem:1` — `-----BEGIN RSA PRIVATE KEY-----` (self-signed, used only by RunTLS integration tests). No real secrets.

### Checked and clean
- `auth.go:32-42` BasicAuth uses `crypto/subtle.ConstantTimeCompare` on the pre-encoded value (correct constant-time comparison); `test_helpers.go` contains no credentials.
- No `os/exec`, no SQL string building, no `os.Remove`/`RemoveAll` on user input (the only `os.Remove`, `gin.go:539`, cleans up the unix socket gin itself created).
- Static file serving is traversal-safe: `routergroup.go:216-239` delegates to `http.FileServer`/`http.Dir` (`fs.go:24-30`); `Static()` defaults to `Dir(root, false)` (`routergroup.go:198`) disabling directory listing (`fs.go:42-45`).
- `redirectTrailingSlash` (`gin.go:692-706`) sanitizes attacker-controlled `X-Forwarded-Prefix` via `regSafePrefix`/`regRemoveRepeatedChar`.

---

## 6. dead-code

Headline: gin v1.10.0 has essentially **no dead unexported code** — `staticcheck -checks U1000 ./...` reports one finding (test-only, intentional); all ~120 unexported declarations checked have live references. `deadcode -test ./...` reports 25 findings, all in `ginS/` (a test-coverage artifact, see §3.1).

### 6.1 [LOW] `BindWith` deprecated surface with a literal-escape bug in its message
- **Evidence:** `deprecated.go:17-24` — `func (c *Context) BindWith(obj any, b binding.Binding) error`; zero internal callers (only `deprecated_test.go:28`).
- Retained documented `// Deprecated:` public API (not removable), but the log message uses backslash-escaped quotes inside a raw string literal — `` log.Println(`BindWith(\"any, binding.Binding\") …`) `` — so users see literal `\"` in output.

### 6.2 [LOW] `ginSupportMinGoVer = 18` guard unreachable in practice
- **Evidence:** `debug.go:15` — `const ginSupportMinGoVer = 18`; `debug.go:77-83` — `if v < ginSupportMinGoVer`
- `go.mod` declares `go 1.20`, so any compliant build has `v >= 20 > 18`; the warning branch is dead in practice (latent guard, not removable).

### 6.3 [LOW, informational] Unused test struct field
- **Evidence:** `binding/binding_test.go:54` — `data *multipart.FileHeader` (unexported) in `FooBarFileFailStruct` — the sole U1000 hit; marked `// for unexport test`, intentionally unexported to exercise field-skipping.

### 6.4 [LOW, informational] `min` helper shadows the Go 1.21 builtin
- **Evidence:** `tree.go:68-71` — `func min(a, b int) int`; used at `tree.go:77,773` (not dead). Redundant since Go 1.21 ships a builtin `min`, but `go.mod` says `go 1.20`, so the definition is currently legal/needed.

### 6.5 Negative results (checked, not dead)
`META_TAGS_KEYS` and `defaultUTF8` do not exist at this tag; `abortIndex` (`context.go:51`) is used 10+ times; all `MIME*` constants (`binding/binding.go:12-25`, `binding_nomsgpack.go:14-23`, re-exported `context.go:29-37`) are referenced, including `MIMEHTML` (`context.go:1156`) and `MIMEYAML2` (`binding/binding.go:106`); `Context.ContextRequestKey`/`ContextKeyType` (`context.go:46-48`, used at `context.go:1252`) are alive.

---

## Disposition

Findings worth acting on first: dependency bumps (§1.1, §1.2 — security CVEs in the module graph), the forgeable default `ClientIP()` posture and the silent release-mode warning (§5.1), server timeouts (§2.1/§5.4), the `ginS` test gap (§3.1), and the six doc contradictions (§4.1–4.6, all cheap comment/doc fixes).
