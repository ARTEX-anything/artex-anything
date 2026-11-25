"use client";

import * as React from "react";

import { useTranslations } from "next-intl";

import { fmtDuration, fmtTokens } from "@/components/function/format";
import { PayloadView, parsePayload } from "@/components/function/payload-view";
import { StatusBadge } from "@/components/status-badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { GraphOverview, Task, TaskUsageResponse } from "@/lib/types";

// Overview tab: the task DTO plus the graph_overview payload (windows with
// honest totals + metrics coverage) and per-task usage totals. graphtools
// overview shapes are pack-defined, so unknown blocks render generically.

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

// OverviewWindows renders the graphtools windows block
// ({facts:{total,recent}, findings:{total,recent}, ...}) if present.
function OverviewWindows({ windows }: { windows: Record<string, unknown> }) {
  return (
    <div className="grid grid-cols-2 gap-3 sm:grid-cols-4">
      {Object.entries(windows).map(([key, value]) => {
        const obj = parsePayload(value);
        const total = obj ? numberOrNull(obj.total) : null;
        const recent = obj ? numberOrNull(obj.recent) : null;
        if (total == null) return null;
        return (
          <Card key={key} className="gap-1 py-3">
            <CardHeader className="pb-0">
              <CardTitle className="font-medium text-muted-foreground text-xs capitalize">{key}</CardTitle>
            </CardHeader>
            <CardContent>
              <div className="font-semibold text-2xl tabular-nums">{total}</div>
              {recent != null && <div className="text-[10px] text-muted-foreground">recent {recent}</div>}
            </CardContent>
          </Card>
        );
      })}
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

  const windows =
    overview && typeof overview.windows === "object" && overview.windows !== null
      ? (overview.windows as Record<string, unknown>)
      : null;
  const metrics =
    overview && typeof overview.metrics === "object" && overview.metrics !== null
      ? (overview.metrics as Record<string, unknown>)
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
                    <code className="rounded bg-muted px-1.5 py-0.5 font-mono">{task.result.reason}</code>
                  </InfoRow>
                  <InfoRow label={t("goals")}>
                    {task.result.goals_met}/{task.result.goals_total}
                  </InfoRow>
                  <InfoRow label={t("intents")}>
                    {task.result.intents_done} done · {task.result.intents_failed} failed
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

      {windows && Object.keys(windows).length > 0 && (
        <div>
          <h3 className="mb-2 font-semibold text-muted-foreground text-xs">{t("windowsTitle")}</h3>
          <OverviewWindows windows={windows} />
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
                <span>{fmtTokens(usage.input_tokens)} in</span>
                <span>{fmtTokens(usage.output_tokens)} out</span>
                <span>{fmtTokens(usage.cache_read_tokens)} cache</span>
              </div>
              <PayloadView payload={{ by_worker: usage.by_worker, by_model: usage.by_model }} />
            </CardContent>
          </Card>
        )}
      </div>

      {overview && !windows && !metrics && (
        <Card>
          <CardHeader>
            <CardTitle className="text-sm">{t("overviewRawTitle")}</CardTitle>
          </CardHeader>
          <CardContent>
            <PayloadView payload={overview} />
          </CardContent>
        </Card>
      )}
    </div>
  );
}
