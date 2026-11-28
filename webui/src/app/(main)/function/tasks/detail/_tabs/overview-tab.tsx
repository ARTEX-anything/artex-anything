"use client";

import * as React from "react";

import { useTranslations } from "next-intl";

import { fmtDuration, fmtTokens } from "@/components/function/format";
import { PayloadView } from "@/components/function/payload-view";
import { StatusBadge } from "@/components/status-badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { GraphOverview, Task, TaskUsageResponse } from "@/lib/types";

// Overview tab: the task DTO (incl. the settled engine `result`), the
// graph_overview payload (honest totals + lists, coverage under metrics —
// engine/graphtools/overview.go) and per-task usage totals. Overview blocks
// beyond the scalar totals render generically (pack-defined shapes).

function InfoRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex items-start gap-3 py-1 text-sm">
      <span className="w-24 shrink-0 text-muted-foreground text-xs">{label}</span>
      <span className="min-w-0 flex-1 break-words text-xs">{children}</span>
    </div>
  );
}

function numberOrNull(v: unknown): number | null {
  return typeof v === "number" && Number.isFinite(v) ? v : null;
}

// OverviewTotals renders the graphtools overview's honest totals
// (facts_total / findings_total / done_intents_total / frontier_open). The
// windows-with-lists blocks (goals, recent_facts, findings, …) render in the
// generic overview card below; only the scalar counts get tiles.
function OverviewTotals({ overview }: { overview: GraphOverview }) {
  const t = useTranslations("tasks.detail.overview");
  const tiles: Array<[string, number]> = [
    ["factsTotal", overview.facts_total],
    ["findingsTotal", overview.findings_total],
    ["doneIntentsTotal", overview.done_intents_total],
    ["frontierOpen", overview.frontier_open],
  ]
    .map(([key, v]) => [key, numberOrNull(v)] as const)
    .filter((pair): pair is [string, number] => pair[1] != null);
  if (tiles.length === 0) return null;
  return (
    <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
      {tiles.map(([key, value]) => (
        <Card key={key} className="gap-1 py-3">
          <CardHeader className="pb-0">
            <CardTitle className="font-medium text-muted-foreground text-xs">{t(key)}</CardTitle>
          </CardHeader>
          <CardContent>
            <div className="font-semibold text-2xl tabular-nums">{value}</div>
          </CardContent>
        </Card>
      ))}
    </div>
  );
}

export function OverviewTab({ taskId }: { taskId: number }) {
  const t = useTranslations("tasks.detail.overview");
  const [task, setTask] = React.useState<Task | null>(null);
  const [overview, setOverview] = React.useState<GraphOverview | null>(null);
  const [usage, setUsage] = React.useState<TaskUsageResponse | null>(null);

  React.useEffect(() => {
    let alive = true;
    void Promise.all([
      api.task(taskId),
      api.taskOverview(taskId).catch(() => null),
      api.taskUsage(taskId).catch(() => null),
    ]).then(([taskRow, ov, u]) => {
      if (!alive) return;
      setTask(taskRow);
      setOverview(ov);
      setUsage(u);
    });
    return () => {
      alive = false;
    };
  }, [taskId]);

  const metrics =
    overview && typeof overview.metrics === "object" && overview.metrics !== null
      ? (overview.metrics as Record<string, unknown>)
      : null;
  // The generic card carries the non-scalar blocks (task, goals, open_intents,
  // recent_facts, findings, …) — everything except the metrics subtree.
  const overviewBody =
    overview && Object.keys(overview).some((k) => k !== "metrics")
      ? Object.fromEntries(Object.entries(overview).filter(([k]) => k !== "metrics"))
      : null;

  return (
    <div className="flex flex-col gap-4">
      <Card>
        <CardHeader>
          <CardTitle className="text-sm">{t("taskTitle")}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-1">
          {task ? (
            <>
              <InfoRow label={t("goal")}>{task.goal || "—"}</InfoRow>
              <InfoRow label={t("description")}>{task.description || "—"}</InfoRow>
              <InfoRow label={t("pack")}>
                <code className="rounded bg-muted px-1.5 py-0.5 font-mono">{task.pack}</code>
              </InfoRow>
              <InfoRow label={t("status")}>
                <StatusBadge domain="task" value={task.status} dot />
              </InfoRow>
              <InfoRow label={t("created")}>{new Date(task.created_at).toLocaleString()}</InfoRow>
              {task.result && (
                <>
                  <InfoRow label={t("resultReason")}>
                    {/* domain="reason" covers every engine.TerminalReason incl.
                        budget_exhausted / interrupted — labeled badge, never a
                        bare string (unknown values fall back to the raw code). */}
                    <StatusBadge domain="reason" value={task.result.reason} dot />
                  </InfoRow>
                  <InfoRow label={t("goals")}>
                    {task.result.goals_met}/{task.result.goals_total}
                  </InfoRow>
                  <InfoRow label={t("intents")}>
                    {t("intentsDone", { count: task.result.intents_done })} ·{" "}
                    {t("intentsFailed", { count: task.result.intents_failed })}
                  </InfoRow>
                  <InfoRow label={t("factsFindings")}>
                    {task.result.facts} facts · {task.result.findings} findings
                  </InfoRow>
                  <InfoRow label={t("duration")}>{fmtDuration(task.result.duration_ms)}</InfoRow>
                </>
              )}
            </>
          ) : (
            <p className="text-muted-foreground text-sm">{t("loading")}</p>
          )}
        </CardContent>
      </Card>

      {overview && (
        <div>
          <h3 className="mb-2 font-semibold text-muted-foreground text-xs">{t("totalsTitle")}</h3>
          <OverviewTotals overview={overview} />
        </div>
      )}

      <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
        {metrics && (
          <Card>
            <CardHeader>
              <CardTitle className="text-sm">{t("metricsTitle")}</CardTitle>
            </CardHeader>
            <CardContent>
              <PayloadView payload={metrics} />
            </CardContent>
          </Card>
        )}
        {usage && (
          <Card>
            <CardHeader>
              <CardTitle className="text-sm">{t("usageTitle")}</CardTitle>
            </CardHeader>
            <CardContent className="flex flex-col gap-2 text-xs">
              <div className="flex gap-4 font-semibold tabular-nums">
                <span>
                  {fmtTokens(usage.input_tokens)} {t("tokensIn")}
                </span>
                <span>
                  {fmtTokens(usage.output_tokens)} {t("tokensOut")}
                </span>
                <span>
                  {fmtTokens(usage.cache_read_tokens)} {t("tokensCache")}
                </span>
              </div>
              <PayloadView
                payload={{
                  by_worker: usage.by_worker,
                  by_model: usage.by_model,
                  ...(usage.by_worker_split ? { by_worker_split: usage.by_worker_split } : {}),
                  ...(usage.input_unreported ? { input_unreported: usage.input_unreported } : {}),
                }}
              />
            </CardContent>
          </Card>
        )}
      </div>

      {overviewBody && Object.keys(overviewBody).length > 0 && (
        <Card>
          <CardHeader>
            <CardTitle className="text-sm">{t("overviewRawTitle")}</CardTitle>
          </CardHeader>
          <CardContent>
            <PayloadView payload={overviewBody} />
          </CardContent>
        </Card>
      )}
    </div>
  );
}
