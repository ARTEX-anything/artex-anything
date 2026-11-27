"use client";

import * as React from "react";

import {
  AlertTriangle,
  ChevronDown,
  ChevronRight,
  Compass,
  Flag,
  Hand,
  MessageSquare,
  ShieldAlertIcon,
  Trash2,
  UserIcon,
  Users,
  Wrench,
} from "lucide-react";
import { useLocale, useTranslations } from "next-intl";

import { Markdown } from "@/components/markdown";
import { Badge } from "@/components/ui/badge";
import { api } from "@/lib/api";
import type { Event } from "@/lib/types";
import { workerColor } from "@/lib/worker-color";

// TranscriptEvent is the slice of an activity row the renderer reads. Task
// activity rows (Event) satisfy it directly; conversation rows (which carry
// created_at, an optional worker and no task_id) are normalized to it at the
// api boundary. worker/kind/tool stay optional because conversation rows may
// omit them; groupSteps defaults worker to "" for lane coloring.
export type TranscriptEvent = Omit<Event, "task_id" | "worker" | "kind" | "tool" | "detail" | "is_error"> & {
  task_id?: number;
  worker?: string;
  kind?: string;
  tool?: string;
  detail?: string;
  is_error?: boolean;
};

const chip = (worker: string) =>
  `mt-0.5 shrink-0 rounded px-1 text-[9px] font-medium text-white ${workerColor(worker)}`;

// useInView latches true when the ref'd element first comes within `rootMargin`
// of the enclosing scroll viewport. Blocks that always show their full body
// (user bubbles, answers) use it to defer detail fetching until they're about
// to be seen. Observes the ScrollArea viewport (falls back to eager load when
// IntersectionObserver is unavailable, e.g. SSR). Ported from ARTEX.
function useInView(rootMargin = "400px"): [React.RefObject<HTMLDivElement | null>, boolean] {
  const ref = React.useRef<HTMLDivElement | null>(null);
  const [inView, setInView] = React.useState(false);
  React.useEffect(() => {
    if (inView) return; // latch: once seen, stop observing
    const el = ref.current;
    if (!el) return;
    if (typeof IntersectionObserver === "undefined") {
      setInView(true);
      return;
    }
    const root = el.closest('[data-slot="scroll-area-viewport"]') as HTMLElement | null;
    const ob = new IntersectionObserver(
      (entries) => {
        if (entries.some((e) => e.isIntersecting)) setInView(true);
      },
      { root, rootMargin },
    );
    ob.observe(el);
    return () => ob.disconnect();
  }, [inView, rootMargin]);
  return [ref, inView];
}

// Detail fetching: CP3 has no per-row detail endpoint — GET
// /tasks/:id/activity?detail=1 returns the whole transcript with detail bodies
// (bounded at 8k chars by the engine). One bulk fetch per transcript, cached
// per row id; getDetail(id) resolves to the full body or falls back to the
// truncated SSE summary.
export interface DetailProvider {
  getDetail: (id: number, fallback: string) => Promise<string>;
}

export function createDetailProvider(taskId: number): DetailProvider {
  const cache = new Map<number, Promise<string>>();
  return {
    getDetail(id: number, fallback: string) {
      let p = cache.get(id);
      if (!p) {
        p = api
          .taskActivity(taskId, { after: 0, detail: true })
          .then((r) => r.activity.find((e) => e.id === id)?.detail ?? fallback)
          .catch(() => fallback);
        cache.set(id, p);
      }
      return p;
    },
  };
}

// A tool group pairs a tool_use with its matching tool_result. CP3 rows carry
// no tool_use_id, so results bind to the nearest unmatched preceding tool_use
// with the same tool name (parallel calls of one tool resolve in order); a
// run of consecutive conversational steps from the same worker is one message.
type Group =
  | { type: "user"; key: number; step: TranscriptEvent; intent?: boolean }
  | { type: "answer"; key: number; step: TranscriptEvent }
  | { type: "round"; key: number; label: string }
  | { type: "system"; key: number; worker: string; label: string; kind: string }
  | { type: "approval"; key: number; step: TranscriptEvent }
  | { type: "tool"; key: number; worker: string; use?: TranscriptEvent; result?: TranscriptEvent }
  | { type: "msg"; key: number; worker: string; steps: TranscriptEvent[] };

function groupSteps(steps: TranscriptEvent[]): Group[] {
  const out: Group[] = [];
  const openTools = new Map<string, Extract<Group, { type: "tool" }>[]>();
  for (const s of steps) {
    if (s.kind === "usage") continue; // token marker — rendered by the usage page, not the transcript
    if (s.kind === "round") {
      out.push({ type: "round", key: s.id, label: s.summary });
      continue;
    }
    if (s.kind === "user" || s.kind === "intent") {
      // human turn OR the engine-generated intent leading a worker session —
      // both are right-aligned bubbles; `intent` swaps in a target icon.
      out.push({ type: "user", key: s.id, step: s, intent: s.kind === "intent" });
      continue;
    }
    if (s.kind === "claim" || (s.kind === "result" && s.worker === "engine")) {
      // system rows: a worker claiming an intent from the frontier (claim,
      // node_id = the intent) and the engine's run-start marker (worker pool
      // startup, journalled as worker="engine", kind="result"). Metadata-grade
      // lines — kept out of the answer/tool flow.
      out.push({ type: "system", key: s.id, worker: s.worker ?? "", label: s.summary, kind: s.kind });
      continue;
    }
    if (s.kind === "result") {
      // the worker/agent's summary — render full (markdown), never collapsed.
      out.push({ type: "answer", key: s.id, step: s });
      continue;
    }
    if (s.kind === "approval") {
      out.push({ type: "approval", key: s.id, step: s });
      continue;
    }
    if (s.kind === "tool_use") {
      const g: Extract<Group, { type: "tool" }> = { type: "tool", key: s.id, worker: s.worker ?? "", use: s };
      const key = s.tool ?? "";
      const open = openTools.get(key) ?? [];
      open.push(g);
      openTools.set(key, open);
      out.push(g);
      continue;
    }
    if (s.kind === "tool_result") {
      const queue = openTools.get(s.tool ?? "");
      const g = queue?.find((x) => !x.result);
      if (g) {
        g.result = s;
      } else {
        out.push({ type: "tool", key: s.id, worker: s.worker ?? "", result: s }); // orphan result
      }
      continue;
    }
    // hint / sweep / error (and any pack-extra kind) coalesce into messages.
    const last = out[out.length - 1];
    if (last && last.type === "msg" && last.worker === s.worker) last.steps.push(s);
    else out.push({ type: "msg", key: s.id, worker: s.worker ?? "", steps: [s] });
  }
  return out;
}

function ActivityTime({ ts }: { ts: string }) {
  const locale = useLocale();
  const date = new Date(ts);
  if (!ts || Number.isNaN(date.getTime())) return null;
  return (
    <time
      dateTime={date.toISOString()}
      title={date.toLocaleString(locale)}
      className="text-[10px] text-muted-foreground tabular-nums"
      suppressHydrationWarning
    >
      {date.toLocaleString(locale, {
        month: "2-digit",
        day: "2-digit",
        hour: "2-digit",
        minute: "2-digit",
        hour12: false,
      })}
    </time>
  );
}

// ApprovalCard renders an inline approval event. CP3 activity rows don't carry
// the approval's id, so this is display-only (decisions live on the approvals
// page via /api/approvals/pending + POST /api/approvals/:id/decide).
function ApprovalCard({ step }: { step: TranscriptEvent }) {
  const t = useTranslations("transcript.approval");
  return (
    <div className="my-2 rounded-lg border border-amber-400/50 bg-amber-50/40 p-3 text-amber-700 text-xs dark:bg-amber-950/15 dark:text-amber-400">
      <div className="flex flex-wrap items-center gap-2">
        <ShieldAlertIcon className="size-3.5 shrink-0" />
        <span className="font-medium">{t("title")}</span>
        {step.tool && <code className="rounded bg-amber-100 px-1 font-mono dark:bg-amber-900/50">{step.tool}</code>}
        <Badge variant="outline" className="ml-auto">
          {t("pending")}
        </Badge>
      </div>
      <p className="mt-1 truncate font-mono text-muted-foreground">{step.summary}</p>
    </div>
  );
}

// SystemLine renders a subtle metadata row: a worker's claim on an intent
// (kind="claim", summary "claimed intent #X: …") or the engine's run-start
// marker (worker "engine", kind "result" — the worker-pool startup line).
// Styled like the round divider family — quiet system noise, no expand body.
function SystemLine({ group, showWorker }: { group: Extract<Group, { type: "system" }>; showWorker?: boolean }) {
  const t = useTranslations("transcript");
  const isClaim = group.kind === "claim";
  const Icon = isClaim ? Hand : Users;
  return (
    <div className="my-1 flex items-center gap-2 text-[10px] text-muted-foreground">
      <Icon className="size-3 shrink-0" />
      {showWorker && <span className={chip(group.worker)}>{group.worker}</span>}
      {isClaim && <span className="shrink-0 font-medium">{t("kinds.claim")}</span>}
      <span className="min-w-0 flex-1 truncate">{group.label}</span>
    </div>
  );
}

// ToolBlock renders ONE tool call: the command and its result bound into a
// single row (collapsed shows the command + a status marker; expand shows the
// full input AND output together via the detail provider).
function ToolBlock({
  group,
  provider,
  showWorker,
}: {
  group: Extract<Group, { type: "tool" }>;
  provider: DetailProvider;
  showWorker?: boolean;
}) {
  const t = useTranslations("transcript");
  const [open, setOpen] = React.useState(false);
  const [detail, setDetail] = React.useState<string | null>(null);
  const loadedRef = React.useRef(false);
  const { use, result } = group;
  const toolName = use?.tool || result?.tool || t("toolFallback");
  const running = !result;
  const ok = !!result && !result.is_error;
  let statusTone = "text-red-600 dark:text-red-400";
  if (running) statusTone = "text-muted-foreground";
  else if (ok) statusTone = "text-emerald-600 dark:text-emerald-400";
  const cmd = use?.summary ?? "";
  let statusText = `✕ ${t("failed")}`;
  if (running) statusText = t("running");
  else if (ok) statusText = "✓";

  React.useEffect(() => {
    if (!open || loadedRef.current) return;
    let live = true;
    const parts: Array<{ label: string; id?: number }> = [];
    if (use) parts.push({ label: t("command"), id: use.id });
    if (result) parts.push({ label: t("output"), id: result.id });
    void Promise.all(
      parts.map((p) => (p.id == null ? Promise.resolve("") : provider.getDetail(p.id, "").catch(() => ""))),
    ).then((bodies) => {
      if (!live) return;
      setDetail(parts.map((p, i) => `【${p.label}】\n${bodies[i] || "—"}`).join("\n\n"));
      loadedRef.current = true;
    });
    return () => {
      live = false;
    };
  }, [open, use, result, provider, t]);

  return (
    <div className="text-xs">
      <button
        type="button"
        onClick={() => setOpen((o) => !o)}
        className="flex w-full items-start gap-2 py-1 text-left hover:bg-muted/40"
      >
        <span className="mt-0.5 text-muted-foreground">
          {open ? <ChevronDown className="size-3" /> : <ChevronRight className="size-3" />}
        </span>
        <Wrench className={`mt-0.5 size-3.5 shrink-0 ${running ? "text-sky-600 dark:text-sky-400" : statusTone}`} />
        {showWorker && <span className={chip(group.worker)}>{group.worker}</span>}
        <span className="shrink-0 font-medium text-sky-600 dark:text-sky-400">{toolName}</span>
        {cmd && <span className="min-w-0 flex-1 truncate font-mono text-muted-foreground">{cmd}</span>}
        <span className={`ml-auto shrink-0 font-medium ${statusTone}`}>{statusText}</span>
      </button>
      {open && (
        <pre className="mb-1 ml-7 max-h-72 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/50 p-2 font-mono text-[11px] leading-relaxed">
          {detail ?? t("loading")}
        </pre>
      )}
    </div>
  );
}

// MessageBlock renders a coalesced agent message (hint / sweep / error run) so
// the transcript reads as messages, not rows.
function MessageBlock({
  group,
  provider,
  showWorker,
}: {
  group: Extract<Group, { type: "msg" }>;
  provider: DetailProvider;
  showWorker?: boolean;
}) {
  const t = useTranslations("transcript");
  const [open, setOpen] = React.useState(false);
  const [detail, setDetail] = React.useState<string | null>(null);
  const loadedRef = React.useRef(false);
  const isError = group.steps.some((s) => s.is_error);
  const isSweep = group.steps.some((s) => s.kind === "sweep");
  const body = group.steps.map((s) => s.summary).join("  ") || "…";
  let Icon = MessageSquare;
  if (isError) Icon = Flag;
  else if (isSweep) Icon = Trash2;
  const tone = isError ? "text-red-600 dark:text-red-400" : "text-foreground";

  React.useEffect(() => {
    if (!open || loadedRef.current) return;
    let live = true;
    void Promise.all(group.steps.map((s) => provider.getDetail(s.id, s.summary).catch(() => s.summary))).then(
      (parts) => {
        if (!live) return;
        setDetail(group.steps.map((s, i) => `【${t(`kinds.${s.kind}`)}】\n${parts[i]}`).join("\n\n"));
        loadedRef.current = true;
      },
    );
    return () => {
      live = false;
    };
  }, [open, group.steps, provider, t]);

  return (
    <div className="text-xs">
      <button
        type="button"
        onClick={() => setOpen((o) => !o)}
        className="flex w-full items-start gap-2 py-1 text-left hover:bg-muted/40"
      >
        <span className="mt-0.5 text-muted-foreground">
          {open ? <ChevronDown className="size-3" /> : <ChevronRight className="size-3" />}
        </span>
        <Icon className={`mt-0.5 size-3.5 shrink-0 ${tone}`} />
        {showWorker && <span className={chip(group.worker)}>{group.worker}</span>}
        <span className={`min-w-0 flex-1 truncate ${tone}`}>{body}</span>
      </button>
      {open && (
        <pre className="mb-1 ml-7 max-h-72 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/50 p-2 font-mono text-[11px] leading-relaxed">
          {detail ?? t("loading")}
        </pre>
      )}
    </div>
  );
}

// UserRow renders a right-aligned bubble: a human turn (worker "main", kind
// "user") or the engine-generated intent that leads a worker session
// (intent=true). summary is a truncated first line, so the full message is
// pulled via the detail provider once the bubble nears the viewport.
function UserRow({ step, intent, provider }: { step: TranscriptEvent; intent?: boolean; provider: DetailProvider }) {
  const Icon = intent ? Compass : UserIcon;
  const [ref, inView] = useInView();
  const inline = step.detail && step.detail.length > 0 ? step.detail : null;
  const [full, setFull] = React.useState<string | null>(inline);
  React.useEffect(() => {
    if (inline || !inView) return;
    let live = true;
    provider
      .getDetail(step.id, step.summary)
      .then((d) => {
        if (live) setFull(d);
      })
      .catch(() => {
        if (live) setFull(step.summary);
      });
    return () => {
      live = false;
    };
  }, [inView, step.id, step.summary, provider, inline]);
  return (
    <div ref={ref} className="mt-3 mb-2 flex min-w-0 justify-end gap-2">
      <div className="flex min-w-0 max-w-[85%] flex-col items-end gap-1">
        <div className="min-w-0 max-w-full whitespace-pre-wrap rounded-lg rounded-tr-sm bg-primary px-3 py-1.5 text-primary-foreground text-sm [overflow-wrap:anywhere]">
          {full ?? step.summary}
        </div>
        <ActivityTime ts={step.ts} />
      </div>
      <div className="mt-0.5 flex size-6 shrink-0 items-center justify-center rounded-full bg-primary/10">
        <Icon className="size-3.5 text-primary" />
      </div>
    </div>
  );
}

// AnswerBlock renders the agent's summary (kind="result") in full — never
// collapsed; the full body comes from the detail provider.
function AnswerBlock({ step, provider }: { step: TranscriptEvent; provider: DetailProvider }) {
  const [ref, inView] = useInView();
  const [full, setFull] = React.useState<string | null>(null);
  React.useEffect(() => {
    if (!inView) return;
    let live = true;
    provider
      .getDetail(step.id, step.summary)
      .then((d) => {
        if (live) setFull(d);
      })
      .catch(() => {
        if (live) setFull(step.summary);
      });
    return () => {
      live = false;
    };
  }, [inView, step.id, step.summary, provider]);
  return (
    <div ref={ref} className="mt-1 mb-2 flex min-w-0 flex-col gap-1">
      <div
        className={`min-w-0 flex-1 break-words rounded-lg bg-muted px-3 py-2 ${
          step.is_error ? "text-red-600 text-sm dark:text-red-400" : ""
        }`}
      >
        {step.is_error ? (
          <span className="whitespace-pre-wrap">{full ?? step.summary}</span>
        ) : (
          <Markdown text={full ?? step.summary} />
        )}
      </div>
      <ActivityTime ts={step.ts} />
    </div>
  );
}

// ExecView renders an execution replay (planner / main / work-N / engine) in
// the compact, grouped, expand-to-detail format.
function ExecView({
  activity,
  provider,
  roundFallback,
}: {
  activity: TranscriptEvent[];
  provider: DetailProvider;
  roundFallback: string;
}) {
  const showWorker = new Set(activity.map((a) => a.worker)).size > 1;
  const renderGroup = (g: Group): React.ReactNode => {
    switch (g.type) {
      case "round":
        return (
          <div key={`r${g.key}`} className="my-2 flex items-center gap-2 font-medium text-[10px] text-muted-foreground">
            <span className="h-px flex-1 bg-border" />
            {g.label || roundFallback}
            <span className="h-px flex-1 bg-border" />
          </div>
        );
      case "system":
        return <SystemLine key={`s${g.key}`} group={g} showWorker={showWorker} />;
      case "user":
        return <UserRow key={`u${g.key}`} step={g.step} intent={g.intent} provider={provider} />;
      case "answer":
        return <AnswerBlock key={`a${g.key}`} step={g.step} provider={provider} />;
      case "approval":
        return <ApprovalCard key={`ap${g.key}`} step={g.step} />;
      case "tool":
        return <ToolBlock key={`t${g.key}`} group={g} provider={provider} showWorker={showWorker} />;
      default:
        return <MessageBlock key={`m${g.key}`} group={g} provider={provider} showWorker={showWorker} />;
    }
  };
  return <div className="flex flex-col">{groupSteps(activity).map(renderGroup)}</div>;
}

// Transcript renders a task's activity as a compact grouped execution replay:
// human turns, intents, tool calls (use+result paired), approvals, hints,
// sweeps and errors — live or historical.
export function Transcript({
  activity,
  live,
  taskId,
}: {
  activity: TranscriptEvent[];
  live?: boolean;
  taskId?: number;
}) {
  const t = useTranslations("transcript");
  const provider = React.useMemo(
    () =>
      taskId != null
        ? createDetailProvider(taskId)
        : { getDetail: (_id: number, fallback: string) => Promise.resolve(fallback) },
    [taskId],
  );
  return (
    <div className="flex flex-col gap-1">
      <ExecView activity={activity} provider={provider} roundFallback={t("roundFallback")} />
      {live && (
        <div className="flex items-center gap-2 pt-1 pl-2 text-muted-foreground text-xs">
          <span className="flex gap-1">
            <span className="size-1.5 animate-bounce rounded-full bg-blue-500 [animation-delay:-0.3s]" />
            <span className="size-1.5 animate-bounce rounded-full bg-blue-500 [animation-delay:-0.15s]" />
            <span className="size-1.5 animate-bounce rounded-full bg-blue-500" />
          </span>
          {t("live")}
        </div>
      )}
      {activity.length === 0 && (
        <div className="flex items-center gap-2 p-2 text-muted-foreground text-xs">
          <AlertTriangle className="size-3.5" />
          {t("empty")}
        </div>
      )}
    </div>
  );
}
