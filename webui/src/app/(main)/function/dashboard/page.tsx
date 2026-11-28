"use client";

import * as React from "react";

import Link from "next/link";

import {
  ActivityIcon,
  ArrowUpRightIcon,
  BugIcon,
  CheckCircle2Icon,
  ClockIcon,
  ListTodoIcon,
  ShieldAlertIcon,
  ZapIcon,
} from "lucide-react";
import { useTranslations } from "next-intl";
import { Bar, BarChart, CartesianGrid, XAxis, YAxis } from "recharts";

import { fmtRel, fmtTokens } from "@/components/function/format";
import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { type ChartConfig, ChartContainer, ChartTooltip, ChartTooltipContent } from "@/components/ui/chart";
import { useActivityStream } from "@/hooks/use-activity-stream";
import { api } from "@/lib/api";
import type { Approval, GlobalUsageResponse, Task, UsageTotals } from "@/lib/types";
import { cn } from "@/lib/utils";

// Dashboard — adapted from ARTEX's dashboard page (stat tiles + usage chart +
// recent tasks table + live activity feed), retargeted at the CP3 API: status
// counts come from GET /tasks, usage totals from GET /usage, pending approvals
// from GET /approvals/pending, and the activity feed is the newest task's
// live SSE stream. CP3 has no time-series usage endpoint, so the chart plots
// the real per-task totals (stacked input/cache/output bars) instead of an
// invented daily trend.

const usageChartConfig = {
  input: { label: "Input", color: "hsl(217 91% 60%)" },
  cache: { label: "Cache read", color: "hsl(160 60% 45%)" },
  output: { label: "Output", color: "hsl(263 70% 60%)" },
} satisfies ChartConfig;

// Statuses the tile breaks out explicitly; unknown pack statuses still count
// toward the total and render as generic chips.
const TILE_STATUSES = ["running", "queued", "created", "paused", "done", "stopped"] as const;

function StatTile({
  icon: Icon,
  label,
  value,
  sub,
  children,
}: {
  icon: React.ElementType;
  label: string;
  value: React.ReactNode;
  sub?: React.ReactNode;
  children?: React.ReactNode;
}) {
  return (
    <Card className="gap-1">
      <CardHeader className="pb-0">
        <div className="flex items-center gap-1.5 text-[10px] text-muted-foreground">
          <Icon className="size-3" />
          {label}
        </div>
        <div className="flex items-baseline gap-1.5">
          <span className="font-semibold text-2xl tabular-nums">{value}</span>
          {sub != null && <span className="text-muted-foreground text-xs">{sub}</span>}
        </div>
      </CardHeader>
      {children && <CardContent className="flex flex-wrap gap-x-2.5 gap-y-0.5 text-[10px]">{children}</CardContent>}
    </Card>
  );
}

export default function FunctionDashboardPage() {
  const t = useTranslations("dashboard");
  const [tasks, setTasks] = React.useState<Task[]>([]);
  const [usage, setUsage] = React.useState<GlobalUsageResponse | null>(null);
  const [approvals, setApprovals] = React.useState<Approval[]>([]);
  const [loadError, setLoadError] = React.useState<string | null>(null);

  const load = React.useCallback(async () => {
    try {
      const [tr, ur, ar] = await Promise.all([
        api.tasks({ limit: 50 }),
        api.usage().catch(() => null),
        api.approvalsPending().catch(() => ({ approvals: [] as Approval[] })),
      ]);
      setTasks(tr.tasks);
      if (ur) setUsage(ur);
      setApprovals(ar.approvals);
      setLoadError(null);
    } catch (e) {
      setLoadError((e as Error).message);
    }
  }, []);

  React.useEffect(() => {
    void load();
    const timer = setInterval(() => void load(), 5000);
    return () => clearInterval(timer);
  }, [load]);

  const tasksByStatus = React.useMemo(() => {
    const m: Record<string, number> = {};
    for (const task of tasks) m[task.status] = (m[task.status] ?? 0) + 1;
    return m;
  }, [tasks]);

  const total = usage?.total;
  const inputTokens = total?.input_tokens ?? 0;
  const outputTokens = total?.output_tokens ?? 0;
  const cacheTokens = total?.cache_read_tokens ?? 0;
  const hitPct = inputTokens > 0 ? Math.round((cacheTokens / inputTokens) * 100) : 0;

  // Per-task stacked bars — real totals from GET /usage (no time series in CP3).
  const usageByTask = React.useMemo(() => {
    if (!usage?.tasks) return [];
    return Object.entries(usage.tasks)
      .map(([id, u]: [string, UsageTotals]) => ({
        task: `#${id}`,
        input: Math.max(0, u.input_tokens - u.cache_read_tokens),
        cache: u.cache_read_tokens,
        output: u.output_tokens,
      }))
      .slice(-12);
  }, [usage]);

  const recentTasks = React.useMemo(() => tasks.slice(0, 5), [tasks]);
  const newest = tasks[0];
  const stream = useActivityStream(newest ? newest.id : null);
  const recentActivity = React.useMemo(
    () =>
      stream.activity
        .filter((a) => a.kind !== "usage")
        .slice(-8)
        .reverse(),
    [stream.activity],
  );

  const statusTone: Record<string, string> = {
    running: "text-blue-500",
    queued: "text-amber-500",
    paused: "text-amber-500",
    done: "text-emerald-500",
    stopped: "text-slate-500",
  };

  return (
    <div className="flex flex-col gap-4">
      <div>
        <h1 className="font-semibold text-lg tracking-tight">{t("title")}</h1>
        <p className="text-muted-foreground text-xs">{t("subtitle")}</p>
      </div>

      {loadError && (
        <Card className="border-destructive/40">
          <CardHeader>
            <CardTitle className="text-destructive text-sm">{t("loadError")}</CardTitle>
          </CardHeader>
          <CardContent className="text-muted-foreground text-xs">{loadError}</CardContent>
        </Card>
      )}

      {/* Row 1: stat tiles */}
      <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
        <StatTile
          icon={ListTodoIcon}
          label={t("tasksTile")}
          value={tasksByStatus.running ?? 0}
          sub={`/ ${tasks.length}`}
        >
          {TILE_STATUSES.filter((s) => (tasksByStatus[s] ?? 0) > 0).map((s) => (
            <span key={s} className={cn(statusTone[s])}>
              {t(`status.${s}`)} {tasksByStatus[s]}
            </span>
          ))}
          {Object.keys(tasksByStatus)
            .filter((s) => !(TILE_STATUSES as readonly string[]).includes(s))
            .map((s) => (
              <span key={s} className="text-muted-foreground">
                {s} {tasksByStatus[s]}
              </span>
            ))}
          {tasks.length === 0 && <span className="text-muted-foreground">{t("noTasks")}</span>}
        </StatTile>

        <StatTile icon={ShieldAlertIcon} label={t("approvalsTile")} value={approvals.length}>
          {approvals.length > 0 ? (
            <Link href="/function/approvals" className="flex items-center gap-0.5 text-amber-500 hover:underline">
              {t("goToApprovals")} <ArrowUpRightIcon className="size-3" />
            </Link>
          ) : (
            <span className="text-muted-foreground">{t("noPending")}</span>
          )}
        </StatTile>

        <StatTile icon={ZapIcon} label={t("tokensTile")} value={fmtTokens(inputTokens + outputTokens)}>
          <span className="text-muted-foreground">
            {t("tokensIn")} {fmtTokens(inputTokens)} · {t("tokensOut")} {fmtTokens(outputTokens)}
          </span>
        </StatTile>

        <StatTile icon={CheckCircle2Icon} label={t("cacheTile")} value={`${hitPct}%`}>
          <span className="text-muted-foreground">
            {t("cacheRead")} {fmtTokens(cacheTokens)}
          </span>
        </StatTile>
      </div>

      {/* Row 2: usage by task (real totals, stacked) */}
      <Card className="p-4">
        <div className="mb-3 flex items-center justify-between">
          <div className="flex items-center gap-1.5 font-semibold text-xs">
            <ZapIcon className="size-3.5 text-muted-foreground" />
            {t("usageChartTitle")}
          </div>
          <Link
            href="/function/llm-records"
            className="flex items-center gap-0.5 text-[10px] text-muted-foreground hover:text-foreground"
          >
            {t("usageChartLink")} <ArrowUpRightIcon className="size-3" />
          </Link>
        </div>
        {usageByTask.length === 0 ? (
          <div
            className="flex items-center justify-center rounded-lg border border-dashed text-muted-foreground text-xs"
            style={{ minHeight: 160 }}
          >
            {t("noUsage")}
          </div>
        ) : (
          <ChartContainer config={usageChartConfig} className="h-[200px] w-full">
            <BarChart data={usageByTask} margin={{ top: 4, right: 4, bottom: 0, left: 0 }} maxBarSize={40}>
              <CartesianGrid vertical={false} />
              <XAxis dataKey="task" tickLine={false} axisLine={false} tick={{ fontSize: 10 }} tickMargin={6} />
              <YAxis
                tickFormatter={(v) => fmtTokens(Number(v))}
                tickLine={false}
                axisLine={false}
                tick={{ fontSize: 10 }}
                width={44}
              />
              <ChartTooltip cursor={false} content={<ChartTooltipContent indicator="line" labelKey="task" />} />
              <Bar dataKey="input" stackId="1" fill="var(--color-input)" radius={[0, 0, 0, 0]} />
              <Bar dataKey="cache" stackId="1" fill="var(--color-cache)" radius={[0, 0, 0, 0]} />
              <Bar dataKey="output" stackId="1" fill="var(--color-output)" radius={[4, 4, 0, 0]} />
            </BarChart>
          </ChartContainer>
        )}
      </Card>

      {/* Row 3: activity feed | pending approvals */}
      <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
        <Card className="p-4">
          <div className="mb-3 flex items-center justify-between">
            <div className="flex items-center gap-1.5 font-semibold text-xs">
              <ActivityIcon className="size-3.5 text-muted-foreground" />
              {t("activityTitle")}
            </div>
            {newest && (
              <Link
                href={`/function/tasks/detail?id=${newest.id}`}
                className="flex items-center gap-0.5 text-[10px] text-muted-foreground hover:text-foreground"
              >
                {t("activityTask", { id: newest.id })} <ArrowUpRightIcon className="size-3" />
              </Link>
            )}
          </div>
          <div className="divide-y">
            {recentActivity.length === 0 ? (
              <div className="py-4 text-center text-muted-foreground text-xs">{t("noActivity")}</div>
            ) : (
              recentActivity.map((a) => (
                <div key={a.id} className="flex items-start gap-2 py-2">
                  <span className="shrink-0 rounded border bg-muted/30 px-1.5 py-0.5 font-mono text-[9px] text-muted-foreground">
                    {a.worker}
                  </span>
                  <div className="min-w-0 flex-1">
                    <div className="truncate font-medium text-[11px]">{a.tool || a.kind}</div>
                    <div className="mt-0.5 truncate text-[10px] text-muted-foreground">{a.summary}</div>
                  </div>
                  <div className="shrink-0 text-right">
                    <Badge variant="outline" className="px-1.5 py-0 text-[9px] text-muted-foreground">
                      {t("activityKind", { kind: a.kind })}
                    </Badge>
                    <div className="mt-0.5 text-[9px] text-muted-foreground tabular-nums">{fmtRel(a.ts)}</div>
                  </div>
                </div>
              ))
            )}
          </div>
        </Card>

        <Card className="p-4">
          <div className="mb-3 flex items-center justify-between">
            <div className="flex items-center gap-1.5 font-semibold text-xs">
              <BugIcon className="size-3.5 text-muted-foreground" />
              {t("approvalsTitle")}
            </div>
            <Link
              href="/function/approvals"
              className="flex items-center gap-0.5 text-[10px] text-muted-foreground hover:text-foreground"
            >
              {t("viewAll")} <ArrowUpRightIcon className="size-3" />
            </Link>
          </div>
          <div className="divide-y">
            {approvals.length === 0 ? (
              <div className="py-4 text-center text-muted-foreground text-xs">{t("noPending")}</div>
            ) : (
              approvals.slice(0, 5).map((a) => (
                <Link
                  key={a.id}
                  href={`/function/tasks/detail?id=${a.task_id}`}
                  className="flex items-center gap-2 py-2 hover:bg-muted/30"
                >
                  <ShieldAlertIcon className="size-3.5 shrink-0 text-amber-500" />
                  <div className="min-w-0 flex-1">
                    <div className="font-medium text-[11px]">
                      <code className="rounded bg-muted px-1 font-mono">{a.tool}</code>
                    </div>
                    <div className="truncate text-[10px] text-muted-foreground">
                      {t("approvalTask", { id: a.task_id })} · {fmtRel(a.created_at)}
                    </div>
                  </div>
                  <ArrowUpRightIcon className="size-3 shrink-0 text-muted-foreground" />
                </Link>
              ))
            )}
          </div>
        </Card>
      </div>

      {/* Row 4: recent tasks table */}
      <Card className="overflow-hidden p-0">
        <div className="flex items-center justify-between border-b px-4 py-3">
          <div className="flex items-center gap-1.5 font-semibold text-xs">
            <ClockIcon className="size-3.5 text-muted-foreground" />
            {t("recentTasks")}
          </div>
          <Link
            href="/function/tasks"
            className="flex items-center gap-0.5 text-[10px] text-muted-foreground hover:text-foreground"
          >
            {t("viewAll")} <ArrowUpRightIcon className="size-3" />
          </Link>
        </div>
        <table className="w-full border-collapse text-xs">
          <thead>
            <tr className="border-b">
              {["#", t("colPack"), t("colGoal"), t("colStatus"), t("colResult"), t("colCreated")].map((h) => (
                <th
                  key={h}
                  className="px-4 py-2 text-left font-semibold text-[9px] text-muted-foreground uppercase tracking-widest"
                >
                  {h}
                </th>
              ))}
            </tr>
          </thead>
          <tbody>
            {recentTasks.length === 0 ? (
              <tr>
                <td colSpan={6} className="px-4 py-6 text-center text-muted-foreground text-xs">
                  {t("noTasks")}
                </td>
              </tr>
            ) : (
              recentTasks.map((task) => (
                <tr key={task.id} className="border-b transition-colors last:border-0 hover:bg-muted/30">
                  <td className="px-4 py-3 font-mono tabular-nums">
                    <Link href={`/function/tasks/detail?id=${task.id}`} className="hover:underline">
                      {task.id}
                    </Link>
                  </td>
                  <td className="px-4 py-3">
                    <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-[10px]">{task.pack}</code>
                  </td>
                  <td className="max-w-xs px-4 py-3">
                    <Link
                      href={`/function/tasks/detail?id=${task.id}`}
                      className="block truncate hover:underline"
                      title={task.goal || task.description}
                    >
                      {task.goal || task.description || "—"}
                    </Link>
                  </td>
                  <td className="px-4 py-3">
                    <StatusBadge domain="task" value={task.status} dot className="px-1.5 py-0 text-[10px]" />
                  </td>
                  <td className="px-4 py-3 text-muted-foreground">
                    {task.result ? (
                      <span className="flex flex-wrap items-center gap-1.5">
                        {/* labeled/toned for every TerminalReason (see status.ts reason) */}
                        <StatusBadge domain="reason" value={task.result.reason} className="px-1.5 py-0 text-[10px]" />
                        {task.result.goals_met}/{task.result.goals_total}
                      </span>
                    ) : (
                      "—"
                    )}
                  </td>
                  <td className="px-4 py-3 text-muted-foreground tabular-nums">{fmtRel(task.created_at)}</td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      </Card>
    </div>
  );
}
