"use client";

import * as React from "react";

import Link from "next/link";

import { RefreshCwIcon, WalletIcon } from "lucide-react";
import { useTranslations } from "next-intl";

import { fmtTokens, tokenSplitOf } from "@/components/function/format";
import { PayloadView } from "@/components/function/payload-view";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { api } from "@/lib/api";
import type { GlobalUsageResponse, TokenSplit, UsageTotals } from "@/lib/types";

// LLM records — the usage ledger view. CP3 journals aggregate token totals
// per task (GET /api/usage) and per worker/model breakdowns (GET
// /api/tasks/:id/usage) but has NO raw per-call record endpoint, so this page
// renders exactly what exists: global totals, the per-task table, and (for a
// selected task) the by-worker / by-model splits. Nothing is invented to look
// like a per-request ledger.

function TokenTiles({ total }: { total: UsageTotals }) {
  const t = useTranslations("llm-records");
  const hitPct = total.input_tokens > 0 ? Math.round((total.cache_read_tokens / total.input_tokens) * 100) : 0;
  const tiles: Array<[string, string]> = [
    [t("inputTokens"), fmtTokens(total.input_tokens)],
    [t("outputTokens"), fmtTokens(total.output_tokens)],
    [t("cacheTokens"), fmtTokens(total.cache_read_tokens)],
    [t("cacheHit"), `${hitPct}%`],
  ];
  return (
    <div className="grid grid-cols-2 gap-3 lg:grid-cols-4">
      {tiles.map(([label, value]) => (
        <Card key={label} className="gap-1">
          <CardHeader className="pb-0">
            <CardTitle className="font-medium text-muted-foreground text-xs">{label}</CardTitle>
          </CardHeader>
          <CardContent>
            <div className="font-semibold text-2xl tabular-nums">{value}</div>
          </CardContent>
        </Card>
      ))}
    </div>
  );
}

function BreakdownTable({ title, rows }: { title: string; rows: Array<[string, number]> }) {
  const t = useTranslations("llm-records");
  const max = Math.max(1, ...rows.map(([, v]) => v));
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-sm">{title}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-2">
        {rows.length === 0 && <p className="text-muted-foreground text-xs">{t("empty")}</p>}
        {rows.map(([key, value]) => (
          <div key={key} className="flex items-center gap-2 text-xs">
            <span className="w-28 shrink-0 truncate font-mono" title={key}>
              {key}
            </span>
            <div className="h-1.5 flex-1 overflow-hidden rounded-full bg-muted">
              <div className="h-full rounded-full bg-blue-500" style={{ width: `${(value / max) * 100}%` }} />
            </div>
            <span className="w-14 text-right font-mono tabular-nums">{fmtTokens(value)}</span>
          </div>
        ))}
      </CardContent>
    </Card>
  );
}

function mapRows(m: Record<string, number> | undefined): Array<[string, number]> {
  return Object.entries(m ?? {}).sort(([, a], [, b]) => b - a);
}

// WorkerSplitTable renders the usage ledger's per-role input/output/cache-read
// breakdown (by_worker_split) plus the input_unreported footnote. Absent or
// empty split → null (old ledgers carry totals only). Keys are read through
// tokenSplitOf because the wire's bucket shape is dual-style (see TokenSplit).
function WorkerSplitTable({
  title,
  split,
  unreported,
}: {
  title: string;
  split?: Record<string, TokenSplit>;
  unreported?: number;
}) {
  const t = useTranslations("llm-records");
  const rows = React.useMemo(
    () =>
      Object.entries(split ?? {})
        .map(([role, s]) => [role, tokenSplitOf(s)] as const)
        .sort(([, a], [, b]) => b.input + b.output - (a.input + a.output)),
    [split],
  );
  if (rows.length === 0 && !unreported) return null;
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-sm">{title}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-2">
        {rows.length === 0 ? (
          <p className="text-muted-foreground text-xs">{t("empty")}</p>
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t("roleCol")}</TableHead>
                <TableHead className="w-24">{t("splitInput")}</TableHead>
                <TableHead className="w-24">{t("splitOutput")}</TableHead>
                <TableHead className="w-24">{t("splitCache")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map(([role, s]) => (
                <TableRow key={role}>
                  <TableCell className="font-mono text-xs">{role}</TableCell>
                  <TableCell className="tabular-nums text-xs">{fmtTokens(s.input)}</TableCell>
                  <TableCell className="tabular-nums text-xs">{fmtTokens(s.output)}</TableCell>
                  <TableCell className="tabular-nums text-xs">{fmtTokens(s.cache_read)}</TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
        {unreported ? (
          <p className="text-muted-foreground text-xs">{t("inputUnreported", { count: unreported })}</p>
        ) : null}
      </CardContent>
    </Card>
  );
}

export default function LlmRecordsPage() {
  const t = useTranslations("llm-records");
  const [usage, setUsage] = React.useState<GlobalUsageResponse | null>(null);
  const [error, setError] = React.useState<string | null>(null);
  const [selectedTask, setSelectedTask] = React.useState<string | null>(null);

  const load = React.useCallback(async () => {
    try {
      const u = await api.usage();
      setUsage(u);
      setError(null);
      setSelectedTask((cur) => cur ?? Object.keys(u.tasks)[0] ?? null);
    } catch (e) {
      setError((e as Error).message);
    }
  }, []);

  React.useEffect(() => {
    void load();
    const timer = setInterval(() => void load(), 10000);
    return () => clearInterval(timer);
  }, [load]);

  const taskRows = React.useMemo(() => {
    if (!usage?.tasks) return [];
    return Object.entries(usage.tasks).sort(([a], [b]) => Number(a) - Number(b));
  }, [usage]);

  const selectedUsage = selectedTask != null ? usage?.tasks[selectedTask] : undefined;

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h1 className="font-semibold text-lg tracking-tight">{t("title")}</h1>
          <p className="text-muted-foreground text-xs">{t("subtitle")}</p>
        </div>
        <div className="flex items-center gap-2 text-muted-foreground text-xs">
          <RefreshCwIcon className="size-3" />
          {t("autoRefresh")}
        </div>
      </div>

      {error && <Card className="border-destructive/40 p-4 text-destructive text-xs">{error}</Card>}

      {usage && (
        <>
          <TokenTiles total={usage.total} />

          <Card className="border-dashed">
            <CardContent className="flex items-start gap-2 p-3 text-muted-foreground text-xs">
              <WalletIcon className="mt-0.5 size-3.5 shrink-0" />
              {t("noRawRecords")}
            </CardContent>
          </Card>

          <Card className="overflow-hidden p-0">
            <div className="flex items-center justify-between border-b px-4 py-3">
              <h2 className="font-semibold text-xs">{t("perTaskTitle")}</h2>
              <Badge variant="outline" className="tabular-nums">
                {t("taskCount", { count: taskRows.length })}
              </Badge>
            </div>
            {taskRows.length === 0 ? (
              <p className="p-6 text-center text-muted-foreground text-xs">{t("empty")}</p>
            ) : (
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="w-20">#</TableHead>
                    <TableHead className="w-32">{t("inputTokens")}</TableHead>
                    <TableHead className="w-32">{t("outputTokens")}</TableHead>
                    <TableHead className="w-32">{t("cacheTokens")}</TableHead>
                    <TableHead className="w-28">{t("totalTokens")}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {taskRows.map(([id, u]) => {
                    const total = u.input_tokens + u.output_tokens;
                    return (
                      <TableRow
                        key={id}
                        className={`cursor-pointer ${selectedTask === id ? "bg-muted/40" : ""}`}
                        onClick={() => setSelectedTask(id)}
                      >
                        <TableCell className="font-mono tabular-nums">
                          <Link href={`/function/tasks/detail?id=${id}`} className="hover:underline">
                            {id}
                          </Link>
                        </TableCell>
                        <TableCell className="tabular-nums">{fmtTokens(u.input_tokens)}</TableCell>
                        <TableCell className="tabular-nums">{fmtTokens(u.output_tokens)}</TableCell>
                        <TableCell className="tabular-nums">{fmtTokens(u.cache_read_tokens)}</TableCell>
                        <TableCell className="font-semibold tabular-nums">{fmtTokens(total)}</TableCell>
                      </TableRow>
                    );
                  })}
                </TableBody>
              </Table>
            )}
          </Card>

          {selectedTask != null && selectedUsage && (
            <div className="grid grid-cols-1 gap-3 lg:grid-cols-2">
              <BreakdownTable title={t("byWorker", { id: selectedTask })} rows={mapRows(selectedUsage.by_worker)} />
              <BreakdownTable title={t("byModel", { id: selectedTask })} rows={mapRows(selectedUsage.by_model)} />
              <WorkerSplitTable
                title={t("byRoleTask", { id: selectedTask })}
                split={selectedUsage.by_worker_split}
                unreported={selectedUsage.input_unreported}
              />
              <WorkerSplitTable
                title={t("byRoleTotal")}
                split={usage.total.by_worker_split}
                unreported={usage.total.input_unreported}
              />
            </div>
          )}

          {usage.total && Object.keys(usage.total).length > 0 && (
            <Card>
              <CardHeader>
                <CardTitle className="text-sm">{t("rawTotals")}</CardTitle>
              </CardHeader>
              <CardContent>
                <PayloadView payload={usage.total} />
              </CardContent>
            </Card>
          )}
        </>
      )}
    </div>
  );
}
