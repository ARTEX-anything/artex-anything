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

Genuinely new files NOT derived from ARTEX (not rows above, listed for
completeness): `src/i18n/config.ts`, `src/i18n/request.ts`,
`src/i18n/README.md`, `messages/en.json`, `messages/zh.json`,
`src/app/not-found.tsx`, `src/app/page.tsx`, `scripts/copy-export.mjs`,
`.gitignore`, `package.json` (versions pinned to ARTEX's majors).

