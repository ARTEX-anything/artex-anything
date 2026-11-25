"use client";

import * as React from "react";

import { BugIcon } from "lucide-react";
import { useTranslations } from "next-intl";

import { fmtTime } from "@/components/function/format";
import { NodeDetailSheet } from "@/components/function/node-detail-sheet";
import { PayloadView, payloadTitle } from "@/components/function/payload-view";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent } from "@/components/ui/card";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import type { GraphNode } from "@/lib/types";

import { useGraphData } from "./graph-data";

// Findings tab — the task's finding nodes (graph filtered kind=finding),
// rendered as expandable payload cards: the finding payload is pack-defined
// JSON, so the body renders generically and the row title comes from the
// common title fields. Clicking a row opens the node detail drawer, which
// re-fetches the node via GET /tasks/:id/nodes/:nodeID.
export function FindingsTab({ taskId }: { taskId: number }) {
  const t = useTranslations("findings");
  const graph = useGraphData(taskId, 10000);
  const findings = React.useMemo(
    () =>
      graph.nodes
        .filter((n) => n.kind === "finding")
        .sort((a, b) => Date.parse(b.updated_at) - Date.parse(a.updated_at)),
    [graph],
  );
  const [openNode, setOpenNode] = React.useState<string | null>(null);
  const [expanded, setExpanded] = React.useState<string | null>(null);

  return (
    <>
      <Card className="overflow-hidden p-0">
        <CardContent className="p-0">
          {findings.length === 0 ? (
            <div className="flex flex-col items-center gap-2 p-10 text-center">
              <BugIcon className="size-8 text-muted-foreground/50" />
              <p className="text-muted-foreground text-sm">{t("emptyTask")}</p>
            </div>
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{t("colTitle")}</TableHead>
                  <TableHead className="w-28">{t("colState")}</TableHead>
                  <TableHead className="w-16">{t("colPriority")}</TableHead>
                  <TableHead className="w-32">{t("colUpdated")}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {findings.map((f: GraphNode) => {
                  const title = payloadTitle(f.payload) ?? f.id;
                  const open = expanded === f.id;
                  return (
                    <React.Fragment key={f.id}>
                      <TableRow className="cursor-pointer" onClick={() => setExpanded(open ? null : f.id)}>
                        <TableCell className="max-w-md">
                          <div className="flex min-w-0 flex-col gap-0.5">
                            <span className="truncate font-medium">{title}</span>
                            <code className="text-[10px] text-muted-foreground">{f.id}</code>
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
                      </TableRow>
                      {open && (
                        <TableRow className="hover:bg-transparent">
                          <TableCell colSpan={4} className="bg-muted/30">
                            <div className="flex flex-col gap-2 py-1">
                              <PayloadView payload={f.payload} />
                              <button
                                type="button"
                                className="text-muted-foreground text-xs hover:text-foreground"
                                onClick={() => setOpenNode(f.id)}
                              >
                                {t("openDetail")}
                              </button>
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
      <NodeDetailSheet taskId={taskId} nodeId={openNode} onOpenChange={(o) => !o && setOpenNode(null)} />
    </>
  );
}
