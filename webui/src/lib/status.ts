// Centralised status → color/label semantics, reused across the whole app.
// Spec §8.3: intent / coverage / task / severity each have a consistent color
// set. Labels are i18n keys under the `status` message namespace — the
// component that renders them (StatusBadge) resolves the translated text, so
// no hardcoded copy lives here.

export type Tone = "neutral" | "blue" | "green" | "amber" | "red" | "rose" | "violet" | "slate";

export const toneClasses: Record<Tone, string> = {
  neutral: "bg-muted text-muted-foreground border-transparent",
  blue: "bg-blue-500/15 text-blue-600 dark:text-blue-400 border-blue-500/20",
  green: "bg-emerald-500/15 text-emerald-600 dark:text-emerald-400 border-emerald-500/20",
  amber: "bg-amber-500/15 text-amber-600 dark:text-amber-400 border-amber-500/20",
  red: "bg-red-500/15 text-red-600 dark:text-red-400 border-red-500/20",
  // rose is "critical" — solid and high-emphasis, visually louder than the
  // soft red outline used for "high".
  rose: "bg-rose-600 text-white border-rose-600 dark:bg-rose-600 dark:text-white",
  violet: "bg-violet-500/15 text-violet-600 dark:text-violet-400 border-violet-500/20",
  slate: "bg-slate-500/15 text-slate-600 dark:text-slate-400 border-slate-500/20",
};

export const toneDot: Record<Tone, string> = {
  neutral: "bg-muted-foreground",
  blue: "bg-blue-500",
  green: "bg-emerald-500",
  amber: "bg-amber-500",
  red: "bg-red-500",
  rose: "bg-white",
  violet: "bg-violet-500",
  slate: "bg-slate-500",
};

interface StatusMeta {
  // Message key under the `status` namespace (e.g. "intent.running").
  // Empty for unknown values — the caller then shows the raw value.
  key: string;
  tone: Tone;
}

const intent: Record<string, StatusMeta> = {
  open: { key: "intent.open", tone: "slate" },
  running: { key: "intent.running", tone: "blue" },
  paused: { key: "intent.paused", tone: "amber" },
  done: { key: "intent.done", tone: "green" },
  // blocked = model/API/network retries exhausted; this intent was never
  // really explored (as opposed to blocked by a goal).
  blocked: { key: "intent.blocked", tone: "red" },
  // exhausted = cut off mid-intent by the step/time budget, partial results
  // written back (as opposed to the direction being fully explored).
  exhausted: { key: "intent.exhausted", tone: "violet" },
  // stopped = legacy soft-delete state (kept for historical data).
  stopped: { key: "intent.stopped", tone: "slate" },
  // deleted = the user soft-deleted the intent (node and lineage are kept;
  // the reason is in the delete_reason field).
  deleted: { key: "intent.deleted", tone: "slate" },
};

const task: Record<string, StatusMeta> = {
  created: { key: "task.created", tone: "slate" },
  queued: { key: "task.queued", tone: "amber" },
  running: { key: "task.running", tone: "blue" },
  paused: { key: "task.paused", tone: "amber" },
  done: { key: "task.done", tone: "green" },
  failed: { key: "task.failed", tone: "red" },
  timeout: { key: "task.timeout", tone: "amber" },
};

// Task/settled-run terminal reasons (engine.TerminalReason, mirrored by
// TaskResultReason in lib/types.ts). Every enum member has a labeled, toned
// badge — a settled task never renders a bare string.
const reason: Record<string, StatusMeta> = {
  goal_met: { key: "reason.goal_met", tone: "green" },
  max_turns: { key: "reason.max_turns", tone: "violet" },
  timeout: { key: "reason.timeout", tone: "amber" },
  error: { key: "reason.error", tone: "red" },
  stopped: { key: "reason.stopped", tone: "slate" },
  // budget_exhausted = the pack's token budget policy cut the run (task
  // status maps to "stopped"); amber flags the spend cap, not a fault.
  budget_exhausted: { key: "reason.budget_exhausted", tone: "amber" },
  // interrupted = the host cancelled the run context (boot recovery /
  // explicit resume can continue it) — quiet slate, like stopped.
  interrupted: { key: "reason.interrupted", tone: "slate" },
};

const severity: Record<string, StatusMeta> = {
  critical: { key: "severity.critical", tone: "rose" },
  high: { key: "severity.high", tone: "red" },
  medium: { key: "severity.medium", tone: "amber" },
  low: { key: "severity.low", tone: "slate" },
};

const finding: Record<string, StatusMeta> = {
  pending: { key: "finding.pending", tone: "amber" },
  in_progress: { key: "finding.in_progress", tone: "blue" },
  confirmed: { key: "finding.confirmed", tone: "red" },
  resolved: { key: "finding.resolved", tone: "green" },
  fixed: { key: "finding.fixed", tone: "green" },
  false_positive: { key: "finding.false_positive", tone: "slate" },
  ignored: { key: "finding.ignored", tone: "neutral" },
  duplicate: { key: "finding.duplicate", tone: "neutral" },
  risk_accepted: { key: "finding.risk_accepted", tone: "violet" },
};

const engine: Record<string, StatusMeta> = {
  exploring: { key: "engine.exploring", tone: "blue" },
  paused: { key: "engine.paused", tone: "amber" },
  stalled: { key: "engine.stalled", tone: "red" },
  idle: { key: "engine.idle", tone: "neutral" },
};

const goal: Record<string, StatusMeta> = {
  open: { key: "goal.open", tone: "blue" },
  met: { key: "goal.met", tone: "green" },
  abandoned: { key: "goal.abandoned", tone: "slate" },
};

const audit: Record<string, StatusMeta> = {
  allow: { key: "audit.allow", tone: "green" },
  block: { key: "audit.block", tone: "red" },
};

const node: Record<string, StatusMeta> = {
  observed: { key: "node.observed", tone: "slate" },
  confirmed: { key: "node.confirmed", tone: "green" },
  tombstoned: { key: "node.tombstoned", tone: "neutral" },
};

// Push-delivery states. sending is blue rather than amber: it is not "there
// is a problem" but "claimed and in flight", which must stay visually
// distinct from pending's waiting semantics.
const delivery: Record<string, StatusMeta> = {
  pending: { key: "delivery.pending", tone: "amber" },
  sending: { key: "delivery.sending", tone: "blue" },
  sent: { key: "delivery.sent", tone: "green" },
  failed: { key: "delivery.failed", tone: "red" },
  skipped: { key: "delivery.skipped", tone: "neutral" },
};

const maps = {
  intent,
  task,
  reason,
  severity,
  finding,
  engine,
  goal,
  audit,
  node,
  delivery,
} as const;

export type StatusDomain = keyof typeof maps;

export function statusMeta(domain: StatusDomain, key: string): StatusMeta {
  return maps[domain][key] ?? { key: "", tone: "neutral" };
}
