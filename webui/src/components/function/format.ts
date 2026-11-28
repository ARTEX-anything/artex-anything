// Small formatting helpers shared by the /function pages. Adapted from ARTEX's
// dashboard/chat helpers (fmtTokens, fmtRel, fmtDuration) to the CP3 data
// shapes (RFC3339 timestamps, token totals without cache-write buckets).

import type { TokenSplit } from "@/lib/types";

// NormalizedTokenSplit is the canonical lowercase form every consumer reads.
export interface NormalizedTokenSplit {
  input: number;
  output: number;
  cache_read: number;
}

// tokenSplitOf reads one by_worker_split bucket in whichever key style the
// server sent. store.TokenSplit has no json tags today, so the real wire is
// "Input"/"Output"/"CacheRead"; the API doc specifies lowercase snake_case —
// both are accepted here (see TokenSplit in lib/types.ts).
export function tokenSplitOf(split: TokenSplit | undefined): NormalizedTokenSplit {
  const n = (v: number | undefined): number => (typeof v === "number" && Number.isFinite(v) ? v : 0);
  return {
    input: n(split?.input ?? split?.Input),
    output: n(split?.output ?? split?.Output),
    cache_read: n(split?.cache_read ?? split?.CacheRead),
  };
}

// fmtTokens renders a compact token count (1234 → 1.2k, 2_000_000 → 2M).
export function fmtTokens(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(n >= 10_000_000 ? 0 : 1)}M`;
  if (n >= 1000) return `${(n / 1000).toFixed(n >= 10000 ? 0 : 1)}k`;
  return String(n);
}

// fmtRel renders an RFC3339 timestamp as a coarse relative age ("3m ago" style
// without locale strings — the number is the message).
export function fmtRel(ts?: string): string {
  if (!ts) return "—";
  const ms = Date.now() - Date.parse(ts);
  if (Number.isNaN(ms)) return "—";
  const s = Math.max(0, Math.floor(ms / 1000));
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m`;
  const h = Math.floor(m / 60);
  if (h < 24) return `${h}h`;
  return `${Math.floor(h / 24)}d`;
}

// fmtDuration renders an elapsed milliseconds span compactly (90s → 1m30s).
export function fmtDuration(ms?: number): string {
  if (!ms || ms <= 0) return "—";
  const s = Math.floor(ms / 1000);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  if (m < 60) return `${m}m${String(s % 60).padStart(2, "0")}s`;
  const h = Math.floor(m / 60);
  return `${h}h${String(m % 60).padStart(2, "0")}m`;
}

// fmtTime renders an RFC3339 timestamp as MM/dd HH:mm (locale-independent
// numeric form; the full value stays available via title=).
export function fmtTime(ts?: string): string {
  if (!ts) return "—";
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return "—";
  const p = (n: number) => String(n).padStart(2, "0");
  return `${p(d.getMonth() + 1)}/${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
}
