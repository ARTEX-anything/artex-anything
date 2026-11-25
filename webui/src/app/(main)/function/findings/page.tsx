"use client";

import * as React from "react";

import Link from "next/link";

import { BugIcon, ChevronDownIcon, ChevronRightIcon } from "lucide-react";
import { useTranslations } from "next-intl";

import { fmtTime } from "@/components/function/format";
import { NodeDetailSheet } from "@/components/function/node-detail-sheet";
import { PayloadView, payloadTitle } from "@/components/function/payload-view";
import { TaskSelect, useTaskList } from "@/components/function/task-select";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { api } from "@/lib/api";
import type { GraphNode } from "@/lib/types";

// Findings — cross-task view is not in CP3 (findings are graph nodes scoped
// to a task), so this is the selected task's finding table: pick a task, get
// its graph, filter kind=finding. Payloads are pack-defined JSON — the title
// comes from the common title fields and the body renders generically; the
// node drawer re-fetches the full node. Adapted from ARTEX's findings table
// (sortable column + expandable row), minus the ARTEX-only editing/retest
// actions (CP3 has no finding mutation API).

type SortField = "updated" | "state" | "title";
type SortDirection = "asc" | "desc";

export default function FindingsPage() {
  const t = useTranslations("findings");
  const { tasks } = useTaskList();
  const [selected, setSelected] = React.useState<number | null>(null);
  const [graph, setGraph] = React.useState<{ nodes: GraphNode[] } | null>(null);
  const [sortField, setSortField] = React.useState<SortField>("updated");
  const [sortDir, setSortDir] = React.useState<SortDirection>("desc");
  const [expanded, setExpanded] = React.useState<string | null>(null);
  const [openNode, setOpenNode] = React.useState<string | null>(null);

  React.useEffect(() => {
    setSelected((cur) => cur ?? tasks[0]?.id ?? null);
  }, [tasks]);

  React.useEffect(() => {
    if (selected == null) return;
    let alive = true;
    api
      .taskGraph(selected)
      .then((g) => {
        if (alive) setGraph({ nodes: g.nodes });
      })
      .catch(() => {
        if (alive) setGraph({ nodes: [] });
      });
    return () => {
      alive = false;
    };
  }, [selected]);

  const findings = React.useMemo(() => {
    const rows = (graph?.nodes ?? []).filter((n) => n.kind === "finding");
    const dir = sortDir === "asc" ? 1 : -1;
    return [...rows].sort((a, b) => {
      if (sortField === "state") return a.state.localeCompare(b.state) * dir;
      if (sortField === "title") {
        return (payloadTitle(a.payload) ?? a.id).localeCompare(payloadTitle(b.payload) ?? b.id) * dir;
      }
      return (Date.parse(a.updated_at) - Date.parse(b.updated_at)) * dir;
    });
  }, [graph, sortField, sortDir]);

  function toggleSort(field: SortField) {
    if (sortField === field) {
      setSortDir((d) => (d === "asc" ? "desc" : "asc"));
    } else {
      setSortField(field);
      setSortDir("desc");
    }
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-2">
        <div>
          <h1 className="font-semibold text-lg tracking-tight">{t("title")}</h1>
          <p className="text-muted-foreground text-xs">{t("subtitle")}</p>
        </div>
        <TaskSelect tasks={tasks} value={selected} onChange={setSelected} className="ml-auto w-full sm:w-96" />
      </div>

      <Card className="overflow-hidden p-0">
        <CardContent className="p-0">
          {findings.length === 0 ? (
            <div className="flex flex-col items-center gap-2 p-10 text-center">
              <BugIcon className="size-8 text-muted-foreground/50" />
              <p className="text-muted-foreground text-sm">{t("empty")}</p>
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>
                    <button type="button" className="flex items-center gap-1" onClick={() => toggleSort("title")}>
                      {t("colTitle")}
                      {sortField === "title" && (sortDir === "asc" ? "↑" : "↓")}
                    </button>
                  </TableHead>
                  <TableHead className="w-28">
                    <button type="button" className="flex items-center gap-1" onClick={() => toggleSort("state")}>
                      {t("colState")}
                      {sortField === "state" && (sortDir === "asc" ? "↑" : "↓")}
                    </button>
                  </TableHead>
                  <TableHead className="w-20">{t("colPriority")}</TableHead>
                  <TableHead className="w-32">
                    <button type="button" className="flex items-center gap-1" onClick={() => toggleSort("updated")}>
                      {t("colUpdated")}
                      {sortField === "updated" && (sortDir === "asc" ? "↑" : "↓")}
                    </button>
                  </TableHead>
                  <TableHead className="w-24 text-right">{t("colActions")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {findings.map((f) => {
                  const title = payloadTitle(f.payload) ?? f.id;
                  const open = expanded === f.id;
                  return (
                    <React.Fragment key={f.id}>
                      <TableRow className="cursor-pointer" onClick={() => setExpanded(open ? null : f.id)}>
                        <TableCell className="max-w-md">
                          <div className="flex min-w-0 flex-col gap-0.5">
                            <span className="truncate font-medium">{title}</span>
                            <span className="text-[10px] text-muted-foreground">
                              {t("task")} #{selected} · <code>{f.id}</code>
                            </span>
                          </div>
                        </TableCell>
                        <TableCell>
                          <Badge variant="outline" className="font-mono">
                            {f.state}
                          </Badge>
                        </TableCell>
                        <TableCell className="tabular-nums">{f.priority}</TableCell>
                        <TableCell className="text-muted-foreground text-xs tabular-nums">
                          {fmtTime(f.updated_at)}
                        </TableCell>
                        <TableCell className="text-right">
                          {open ? (
                            <ChevronDownIcon className="ml-auto size-4 text-muted-foreground" />
                          ) : (
                            <ChevronRightIcon className="ml-auto size-4 text-muted-foreground" />
                          )}
                        </TableCell>
                      </TableRow>
                      {open && (
                        <TableRow className="hover:bg-transparent">
                          <TableCell colSpan={5} className="bg-muted/30">
                            <div className="flex flex-col gap-2 py-1">
                              <PayloadView payload={f.payload} />
                              <div className="flex items-center gap-2">
                                <Button size="sm" variant="outline" onClick={() => setOpenNode(f.id)}>
                                  {t("openDetail")}
                                </Button>
                                {selected != null && (
                                  <Button asChild size="sm" variant="ghost">
                                    <Link href={`/function/tasks/detail?id=${selected}`}>{t("openTask")}</Link>
                                  </Button>
                                )}
                              </div>
                            </div>
                          </TableCell>
                        </TableRow>
                      )}
                    </React.Fragment>
                  );
                })}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>

      <NodeDetailSheet taskId={selected} nodeId={openNode} onOpenChange={(o) => !o && setOpenNode(null)} />
    </div>
  );
}
