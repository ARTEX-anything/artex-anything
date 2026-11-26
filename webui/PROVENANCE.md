# webui provenance manifest

Every file in `webui/` that was **copied from ARTEX's frontend** must be listed in this manifest.
`webui/` is adapted from the web UI of [Autumn-27/ARTEX](https://github.com/Autumn-27/ARTEX)
(pentest UI), which is itself licensed **AGPL-3.0**. This repository is also AGPL-3.0, so the
copy-and-adapt is license-compliant; this manifest exists to make the provenance explicit and
auditable, per good AGPL practice and to keep ARTEX's attribution intact.

Rules for Stage C agents (and anyone adapting `webui/` further):

- One row per copied file (or per copied directory whose files are unmodified — then note that).
- `Source path` is the path inside ARTEX's `web/` directory at the commit you copied from
  (record the ARTEX commit hash once, in the row or in a footer line, when you start).
- `Adaptation notes` must say what changed — files listed with "verbatim" count as copies;
  genuinely new files (written for this project, not derived from ARTEX) do **not** go here.
- Engine-side code (`engine/`, `pack/`, `wizard/`) is *not* listed here: it is clean-room, see
  the README License section.

Source: <https://github.com/Autumn-27/ARTEX> — `web/` directory, license: AGPL-3.0.
ARTEX commit copied at: `5c0dbd4bec940f3c0faf20705a56d879b57d3dfe` (Stage C1, webui foundation).

| Source path (ARTEX `web/`) | Local path (`webui/`) | Adaptation notes |
|---|---|---|
| `src/components/ui/` (61 files: accordion…tooltip) | `src/components/ui/` (same 61 files) | verbatim batch copy — unmodified shadcn primitives (per-file rows deliberately collapsed into this one; C2/C3 copy more as needed) |
| `src/app/globals.css` | `src/app/globals.css` | verbatim (oklch theme = our design system; preset/font plumbing kept so defaults apply) |
| `src/styles/presets/` (brutalist.css, soft-pop.css, tangerine.css) | `src/styles/presets/` (same 3 files) | verbatim batch copy (imported by globals.css) |
| `postcss.config.mjs` | `postcss.config.mjs` | verbatim |
| `tsconfig.json` | `tsconfig.json` | verbatim |
| `biome.json` | `biome.json` | verbatim config (excludes `src/components/ui` from linting, as upstream) |
| `components.json` | `components.json` | verbatim |
| `next.config.mjs` | `next.config.mjs` | rewritten: static export is the *default* (output/trailingSlash/images unoptimized), `/api` rewrite gated on NODE_ENV=development; reactCompiler and theme presets dropped; next-intl plugin added |
| `src/lib/utils.ts` | `src/lib/utils.ts` | verbatim (cn helper, radix-overlay + clipboard helpers) |
| `src/lib/status.ts` | `src/lib/status.ts` | verbatim (tone classes + status meta) |
| `src/lib/cookie.client.ts` | `src/lib/cookie.client.ts` | verbatim |
| `src/lib/local-storage.client.ts` | `src/lib/local-storage.client.ts` | verbatim |
| `src/lib/sort-preference.ts` | `src/lib/sort-preference.ts` | verbatim (required by `ui/sortable-head.tsx`) |
| `src/lib/auth.ts` | `src/lib/auth.ts` | adapted: same token key/cookie mirror; trimmed to our CurrentUser shape; mock token via runtime mock flag |
| `src/lib/api.ts` | `src/lib/api.ts` | ported `http<T>` wrapper (401 handling, Bearer fallback) + `sseUrl()` verbatim in spirit, rewritten `api` object against the CP3 contract (docs/design/03-server-api.md) — ARTEX endpoints removed |
| `src/lib/types.ts` | `src/lib/types.ts` | rewritten: CP3 DTOs only (Event/Task/Approval/PackInfo/Job/UsageTotals/GraphNode/GraphEdge), snake_case as the server serializes them |
| `src/lib/activity-merge.ts` | `src/lib/activity-merge.ts` | ported from ARTEX: `seq` → `id` (CP3 activity ids), same dedup-by-id sort semantics |
| `src/lib/activity-merge.test.mjs` | `src/lib/activity-merge.test.mjs` | ported/adapted to `id`; node:test runner (no vitest) |
| `src/lib/mock/enabled.ts` | `src/lib/mock/enabled.ts` | adapted: runtime `?mock=1` URL flag in addition to `NEXT_PUBLIC_MOCK` |
| `src/lib/mock/handler.ts` | `src/lib/mock/handler.ts` | rewritten (lighter msw-free port of the pattern): CP3 routes only + in-process SSE emitter (`mockStreamSubscribe`) incl. `__overflow__` sentinel |
| `src/lib/mock/data.ts` | `src/lib/mock/data.ts` | new (this project) — CP3-shaped fixtures; listed here only to note it is NOT derived from ARTEX's mock data |
| `src/hooks/use-mobile.ts` | `src/hooks/use-mobile.ts` | verbatim (required by `ui/sidebar.tsx`) |
| `src/hooks/use-activity-stream.ts` | `src/hooks/use-activity-stream.ts` | new for CP3 — backlog GET + SSE merge hook; patterns (cursor snapshot, seq/id dedup, SSE in dev bypasses the Next proxy) derived from ARTEX's sessions-tab client |
| `src/components/markdown.tsx` | `src/components/markdown.tsx` | verbatim except lint fixes (unused import, class order) |
| `src/components/status-badge.tsx` | `src/components/status-badge.tsx` | verbatim |
| `src/components/transcript.tsx` | `src/components/transcript.tsx` | adapted: CP3 Event DTO (kinds round/intent/tool_use/tool_result/usage/result/sweep/hint/error/approval/user; workers planner/main/work-N/engine), per-worker lanes kept, tool pairing by tool name (CP3 rows carry no tool_use_id), detail fetching via `?detail=1` bulk cache (no per-row endpoint in CP3), approval card display-only, labels via next-intl |
| `src/components/exploration-graph.tsx` | `src/components/exploration-graph.tsx` | adapted: CP3 graph DTO (`{from,rel,to}` edges, `kind` field, object-or-string payload), layout/digest-collapse ported verbatim, pack-extra kinds/rels get generic meta/color, labels via next-intl |
| `src/app/layout.tsx` | `src/app/layout.tsx` | adapted skeleton: Geist fonts + next-themes + next-intl provider (ARTEX's 18-font preferences registry and ThemeBootScript intentionally not ported) |
| `src/app/(main)/layout.tsx` | `src/app/(main)/layout.tsx` | new shell skeleton (placeholder sidebar list) — patterned on ARTEX's `(main)` group, deliberately simplified |
| `src/app/(main)/dashboard/page.tsx` | `src/app/(main)/dashboard/page.tsx` | new placeholder page (health + tasks + live transcript) proving the end-to-end chain |
| `src/app/(auth)/layout.tsx` | `src/app/(auth)/layout.tsx` | verbatim (passthrough auth-group layout) — Stage C2 |
| `src/app/(auth)/login/page.tsx` | `src/app/(auth)/login/page.tsx` | adapted: same split-panel layout + check-before-render flow; single-password auth (no username field), ARTEX's pentest terms-of-use dialog and logo image dropped, redirect target `/dashboard`; labels via next-intl (`auth`) — Stage C2 |
| `src/app/(auth)/setup/page.tsx` | `src/app/(auth)/setup/page.tsx` | adapted: first-run password+confirm → `/auth/init`; kept ARTEX's "unavailable ⇒ hide the form" safety property; redirect target `/dashboard`; labels via next-intl (`auth`) — Stage C2 |
| `src/app/(main)/layout.tsx` | `src/app/(main)/layout.tsx` | rewritten (was C1's placeholder): client-side auth gate ported from ARTEX's proxy-free pattern (no token → `/login`, uninitialized → `/setup`) + AppSidebar + MainContent; ARTEX's sidebar preference store/cookie variants not ported — Stage C2 |
| `src/app/(main)/_components/nav-items.ts` | `src/app/(main)/_components/nav-items.ts` | adapted from `navigation/sidebar/sidebar-items.ts`: our nav (function/system groups), ids+urls+icons only (titles via the `nav` i18n namespace instead of ARTEX's hardcoded Chinese), badge type trimmed to `"soon"` — Stage C2 |
| `src/app/(main)/_components/nav-main.tsx` | `src/app/(main)/_components/nav-main.tsx` | adapted: group labels + active highlight + tooltip + "soon" badge kept; ARTEX's dropdown/collapsible submenu variants and intercept-pending badge (no endpoint) removed; pathname trailingSlash normalization for static export — Stage C2 |
| `src/app/(main)/_components/app-sidebar.tsx` | `src/app/(main)/_components/app-sidebar.tsx` | adapted: brand header (text mark, no logo asset) + grouped NavMain; preferences store and footer user block removed (account control lives in MainContent) — Stage C2 |
| `src/app/(main)/_components/main-content.tsx` | `src/app/(main)/_components/main-content.tsx` | adapted: header with sidebar trigger + version from GET /api/version + theme switcher + account control; ARTEX's search dialog/layout controls/update badge (no CP3 endpoints) removed; version source switched from /health to /version (CP3 exposes model/base_url there) — Stage C2 |
| `src/app/(main)/_components/theme-switcher.tsx` | `src/app/(main)/_components/theme-switcher.tsx` | ported: same light→dark→system cycle button, driven by next-themes `useTheme` instead of ARTEX's preferences store; added mounted guard for SSR-safe icon; labels via next-intl — Stage C2 |
| `src/app/(main)/_components/nav-user.tsx` | `src/app/(main)/_components/nav-user.tsx` | adapted: logout + change-password menu; compact header dropdown instead of ARTEX's large sidebar-footer block (single-operator auth, no avatar/email); initials helper inlined (our `lib/utils` has no getInitials) — Stage C2 |
| `src/app/(main)/_components/change-password-dialog.tsx` | `src/app/(main)/_components/change-password-dialog.tsx` | adapted: POST `/api/auth/password` via the CP3 api client; added 8-char minimum + confirm checks (server-enforced in ARTEX too); labels via next-intl — Stage C2 |
| `src/app/(main)/system/llm/page.tsx` | `src/app/(main)/system/llm/page.tsx` | adapted from ARTEX's profile-pool page (header/divide-y card markup): CP3 exposes the LLM config read-only via GET /api/version, so the CRUD pool UI is replaced by a read-only view + note; "Test connection" stub left as a comment (no endpoint) — Stage C2 |
| `src/app/(main)/system/logs/page.tsx` | `src/app/(main)/system/logs/page.tsx` | adapted: CP3 has no `/api/logs/stream|history`, so ARTEX's SSE tail (ring replay/filter/pause/level dots) is documented in a comment for the observability stage; page is a placeholder polling GET /api/health for liveness — Stage C2 |
| `src/app/(main)/system/settings/page.tsx` | `src/app/(main)/system/settings/page.tsx` | adapted from ARTEX's settings page (header/card/info-row markup): ARTEX's `/api/settings` form replaced by a read-only health+version report and related-page links (no settings endpoints in CP3) — Stage C2 |
| `src/app/(main)/system/mcp/page.tsx` | `src/app/(main)/system/mcp/page.tsx` | stub: page-header + shared "coming in a later release" empty-state (ARTEX pattern); the MCP CRUD sheet was not ported (no endpoints) — Stage C2 |
| `src/app/(main)/system/agents/page.tsx` | `src/app/(main)/system/agents/page.tsx` | stub (same pattern as mcp): agents/roles registry viewer not in CP3 — Stage C2 |
| `src/app/(main)/system/skills/page.tsx` | `src/app/(main)/system/skills/page.tsx` | stub (same pattern as mcp): skill registry not in CP3 — Stage C2 |
| `src/app/(main)/system/tools/page.tsx` | `src/app/(main)/system/tools/page.tsx` | stub (same pattern as mcp): tool registry not in CP3 — Stage C2 |
| `src/app/(main)/dashboard/page.tsx` | `src/app/(main)/function/dashboard/page.tsx` | adapted from ARTEX's dashboard (stat tiles + usage chart + recent-tasks table + activity feed): CP3 has no time-series usage endpoint, so the daily token trend became a stacked per-task totals bar (real GET /api/usage data); activity feed is the newest task's live SSE stream via useActivityStream; approval/asset/traffic panels cut to CP3's approvals-pending; Chinese literals → `dashboard` namespace — Stage C3 |
| `src/app/(main)/function/tasks/page.tsx` | `src/app/(main)/function/tasks/page.tsx` | adapted from ARTEX's tasks page (list + create sheet + per-row lifecycle), cut to the CP3 task model: ARTEX categories/archive/pin/bulk-move dropped; create = pack select + goal + description + workdir (POST /api/tasks, 409 at-cap → toast); cancel/delete per row — Stage C3 |
| `src/app/(main)/function/tasks/detail/page.tsx` | `src/app/(main)/function/tasks/detail/page.tsx` | adapted from ARTEX's tabbed detail page (sticky header + Tabs + query-param id under Suspense): 10 ARTEX tabs cut to CP3's 6 (overview/activity/graph/findings/entities/approvals); LLM-profile-chain/pause/archive controls dropped (no CP3 endpoints); full-bleed shell collapse not ported ((main) layout is C2's) — Stage C3 |
| `src/app/(main)/function/tasks/detail/_tabs/graph-tab.tsx` + `_tabs/graph-data.ts` | same paths | graph-tab adapted verbatim in structure (signature-skip polling, last-good-data-on-error); interval 5s while running / 20s settled; retargeted at GET /tasks/:id/graph `{from,rel,to}` — Stage C3 |
| `src/app/(main)/function/chat/page.tsx` | `src/app/(main)/function/chat/page.tsx` | adapted from ARTEX's chat page structure (selector → live transcript → composer, Enter sends) to CP3's single-task model: conversation list/agents/profiles/attachments/side-questions dropped; the stream is the shared useActivityStream with the `worker:"main"` slice, send is POST /api/chat — Stage C3 |
| `src/app/(main)/function/findings/page.tsx` | `src/app/(main)/function/findings/page.tsx` | adapted from ARTEX's findings page/table patterns (sortable title/state/updated columns, expandable payload row): CP3 findings are graph nodes (kind=finding) with pack-defined JSON payloads rendered generically; ARTEX editing/status/retest/delete actions dropped (no CP3 finding-mutation API) — Stage C3 |
| `src/app/(main)/function/approvals/page.tsx` | `src/app/(main)/function/approvals/page.tsx` | adapted from ARTEX's approval-records styling (card per approval, collapsible full-input JSON, task locator link): queue = GET /api/approvals/pending polled 5s, decide = POST /api/approvals/:id/decide with optional reason — Stage C3 |
| `src/app/(main)/packs/page.tsx` | `src/app/(main)/packs/page.tsx` | adapted from ARTEX's pack-management patterns (table + launch panels + terminal-style log block): CP3 pack list GET /api/packs?validate=1; wizard/interview/verify job launchers per the CP3 jobs contract, 2s job polling — Stage C3 |
| `src/app/(main)/function/llm-records/page.tsx` | `src/app/(main)/function/llm-records/page.tsx` | adapted from ARTEX's llm-records concept (usage ledger view): CP3 has no raw per-call record endpoint, so the page renders honest aggregates only — global totals, per-task table (GET /api/usage), by-worker/by-model splits (GET /api/tasks/:id/usage) — Stage C3 |
| `src/app/(main)/function/tasks/detail/_tabs/overview-tab.tsx` | same path | adapted from ARTEX's overview tab (task card + window/metrics tiles): graphtools overview payload rendered honestly (generic KV), result/usage blocks from the CP3 DTOs — Stage C3 |
| `src/app/(main)/function/tasks/detail/_tabs/findings-tab.tsx`, `entities-tab.tsx`, `approvals-tab.tsx` | same paths | derived from the same ARTEX tabs' patterns (findings table, entity grouping, intercept-approval cards) cut to the CP3 surface — Stage C3 |
| `src/components/function/format.ts` | `src/components/function/format.ts` | fmtTokens/fmtRel/fmtDuration helpers adapted from ARTEX's dashboard/chat pages to RFC3339 timestamps — Stage C3 |
| `src/components/function/node-detail-sheet.tsx` | `src/components/function/node-detail-sheet.tsx` | adapted from ARTEX's exploration-graph node drawer (attribute rows + copyable raw JSON), rewritten to fetch the node via GET /tasks/:id/nodes/:nodeID and render pack-defined payloads generically — Stage C3 |

| `src/app/(main)/system/mcp/page.tsx` | `src/app/(main)/system/mcp/page.tsx` | adapted from ARTEX's MCP page structure (server table + right Sheet tool list, spin-on-busy Refresh buttons, toast on action result): ARTEX's CRUD form/switch/delete/visibility-per-agent editor dropped — the CP3 registry is read-only over packs' mcp.json, so rows are Refresh (POST …/refresh) / Health (GET …/health, latency + structured failure) / Tools (cached GET /api/mcp/tools with a "refresh first" empty state); labels via next-intl (`system.mcp`) — CP3 |
| `src/app/(main)/system/logs/page.tsx` | `src/app/(main)/system/logs/page.tsx` | adapted from ARTEX's system/logs page patterns (SSE live tail, stick-to-bottom scroll tracking, per-line level tone, terminal-style mono block): ARTEX's filter buttons/level tabs/load-older-history dropped (CP3 has no history endpoint — the 1000-entry ring replays via `?since=`/Last-Event-ID instead), pause reworked to keep accumulating lines with a jump-to-bottom affordance; labels via next-intl (`system.logs`) — CP3 |
Genuinely new files NOT derived from ARTEX (not rows above, listed for
completeness): `src/i18n/config.ts`, `src/i18n/request.ts`,
`src/i18n/README.md`, `messages/en.json`, `messages/zh.json`,
`src/app/not-found.tsx`, `src/app/page.tsx`, `scripts/copy-export.mjs`,
`.gitignore`, `package.json` (versions pinned to ARTEX's majors),
`src/components/system-page-header.tsx` (C2 — extracts the title/subtitle block
every ARTEX system page repeats), `src/components/system-coming-soon.tsx`
(C2 — shared "coming in a later release" Empty, modeled on ARTEX's empty-state
markup), `src/app/(auth)/auth-api.ts` (C2 — pre-auth fetch helper so a wrong
password's 401 shows the inline error instead of tripping http()'s global
redirect; error parsing mirrors lib/api.ts's http()).
Stage CP3/WS-E additions to that list: `src/hooks/use-logs-stream.ts` (SSE tail over GET /api/logs/stream — cursor/Last-Event-ID resume semantics follow this repo's use-activity-stream, itself ARTEX-derived), and the `src/lib/mock/` MCP-registry + log-ring fixtures/routes (CP3-shaped, this project). Stage C3 additions to that list: `src/components/function/payload-view.tsx`
(generic key/value renderer for pack-defined JSON payloads),
`src/components/function/task-select.tsx` (shared task picker), and the
`src/lib/mock/` Stage-C3 extensions (task #43 bugfix story fixtures, job
lifecycle, chat tail — CP3-shaped, not ARTEX-derived).

