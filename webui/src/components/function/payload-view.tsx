"use client";

import { cn } from "@/lib/utils";

// Finding / entity / overview payloads are pack-defined JSON — the server does
// not know their fields, so the UI renders them generically. PayloadView is
// that generic key/value renderer: string/number/boolean values inline, arrays
// and nested objects as fenced JSON. Shared by findings, entities and the
// task-detail overview cards.

// parsePayload normalizes the wire form: CP3 payloads arrive as an object or
// as a JSON string (packs vary); anything else (null, scalar) is not
// key/value-renderable.
export function parsePayload(payload: unknown): Record<string, unknown> | null {
  if (payload == null) return null;
  if (typeof payload === "string") {
    const s = payload.trim();
    if (!s) return null;
    try {
      const obj: unknown = JSON.parse(s);
      return obj && typeof obj === "object" && !Array.isArray(obj) ? (obj as Record<string, unknown>) : null;
    } catch {
      return null;
    }
  }
  if (typeof payload === "object" && !Array.isArray(payload)) {
    return payload as Record<string, unknown>;
  }
  return null;
}

// payloadTitle pulls a human title out of the common summary fields, mirroring
// the node-summary fallback order used by the exploration graph.
const TITLE_FIELDS = ["title", "name", "summary", "text", "description", "body"];

export function payloadTitle(payload: unknown): string | null {
  const obj = parsePayload(payload);
  if (!obj) {
    if (typeof payload === "string" && payload.trim()) return payload;
    return null;
  }
  for (const f of TITLE_FIELDS) {
    const v = obj[f];
    if (typeof v === "string" && v.trim()) return v;
  }
  return null;
}

function ValueCell({ value }: { value: unknown }) {
  if (value == null) return <span className="text-muted-foreground">—</span>;
  if (typeof value === "string") return <span className="whitespace-pre-wrap break-words">{value}</span>;
  if (typeof value === "number" || typeof value === "boolean") {
    return <span className="font-mono tabular-nums">{String(value)}</span>;
  }
  return (
    <pre className="max-h-48 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/50 p-2 font-mono text-[11px] leading-relaxed">
      {JSON.stringify(value, null, 2)}
    </pre>
  );
}

// PayloadView renders every key of a pack-defined payload object; `hideKeys`
// lets callers drop fields they already render as columns (e.g. title).
export function PayloadView({
  payload,
  hideKeys,
  className,
}: {
  payload: unknown;
  hideKeys?: string[];
  className?: string;
}) {
  const obj = parsePayload(payload);
  if (!obj) {
    // Not an object: show the raw scalar/JSON so nothing is silently dropped.
    if (payload == null) return <span className="text-muted-foreground text-xs">—</span>;
    return (
      <pre className="overflow-x-auto whitespace-pre-wrap break-all rounded bg-muted/50 p-2 font-mono text-[11px]">
        {typeof payload === "string" ? payload : JSON.stringify(payload, null, 2)}
      </pre>
    );
  }
  const hide = new Set(hideKeys ?? []);
  const keys = Object.keys(obj).filter((k) => !hide.has(k));
  if (keys.length === 0) return null;
  return (
    <div className={cn("flex flex-col divide-y rounded-md border", className)}>
      {keys.map((k) => (
        <div key={k} className="grid gap-1 p-2 text-xs sm:grid-cols-[10rem_1fr] sm:gap-3">
          <span className="truncate font-mono text-muted-foreground" title={k}>
            {k}
          </span>
          <ValueCell value={obj[k]} />
        </div>
      ))}
    </div>
  );
}
