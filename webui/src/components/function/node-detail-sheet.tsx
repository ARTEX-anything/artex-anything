"use client";

import * as React from "react";

import { Bug, Compass, FlaskConical, Layers, Lightbulb, type LucideIcon, Puzzle, Target } from "lucide-react";
import { useTranslations } from "next-intl";

import { PayloadView } from "@/components/function/payload-view";
import { StatusBadge } from "@/components/status-badge";
import { Badge } from "@/components/ui/badge";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { api } from "@/lib/api";
import type { GraphNode } from "@/lib/types";
import { cn } from "@/lib/utils";

// NodeDetailSheet is the shared node drawer for the /function pages (findings,
// entities-adjacent clicks, graph cross-links). Unlike the exploration graph's
// built-in sheet — which renders the node object it was handed — this one
// re-fetches the node via GET /tasks/:id/nodes/:nodeID so the drawer always
// shows the full, current payload (the graph endpoint is the same data, but a
// stale table row can be out of date).

const kindIcons: Record<string, LucideIcon> = {
  goal: Target,
  intent: Compass,
  fact: FlaskConical,
  finding: Bug,
  hint: Lightbulb,
  digest: Layers,
};

const kindIconBg: Record<string, string> = {
  goal: "bg-emerald-500",
  intent: "bg-blue-500",
  fact: "bg-amber-500",
  finding: "bg-rose-500",
  hint: "bg-violet-500",
  digest: "bg-teal-500",
};

export function NodeDetailSheet({
  taskId,
  nodeId,
  onOpenChange,
}: {
  taskId: number | null;
  nodeId: string | null;
  onOpenChange: (open: boolean) => void;
}) {
  const t = useTranslations("graph");
  const tf = useTranslations("findings");
  const [node, setNode] = React.useState<GraphNode | null>(null);
  const [error, setError] = React.useState<string | null>(null);
  const [copied, setCopied] = React.useState(false);
  const open = taskId != null && nodeId != null;

  React.useEffect(() => {
    if (!open) {
      setNode(null);
      setError(null);
      return;
    }
    let alive = true;
    api
      .taskNode(taskId, nodeId)
      .then((n) => {
        if (alive) setNode(n);
      })
      .catch((e: unknown) => {
        if (alive) setError((e as Error).message);
      });
    return () => {
      alive = false;
    };
  }, [open, taskId, nodeId]);

  const Icon = node ? (kindIcons[node.kind] ?? Puzzle) : null;
  const iconBg = node ? (kindIconBg[node.kind] ?? "bg-slate-500") : "";

  const copy = () => {
    if (!node) return;
    void navigator.clipboard?.writeText(JSON.stringify(node, null, 2)).then(() => {
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1500);
    });
  };

  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent side="right" className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-md">
        {node && Icon && (
          <>
            <SheetHeader className="border-b p-4">
              <div className="flex items-center gap-2.5 pr-8">
                <span className={cn("flex size-8 shrink-0 items-center justify-center rounded-lg shadow-sm", iconBg)}>
                  <Icon className="size-4 text-white" />
                </span>
                <div className="min-w-0">
                  <SheetTitle className="leading-tight">{t(`kinds.${node.kind}`)}</SheetTitle>
                  <SheetDescription className="font-mono text-xs">{node.id}</SheetDescription>
                </div>
              </div>
            </SheetHeader>
            <ScrollArea className="min-h-0 flex-1">
              <div className="flex w-full min-w-0 flex-col gap-4 p-4">
                <div className="flex flex-wrap items-center gap-2 text-xs">
                  {node.kind === "goal" || node.kind === "intent" ? (
                    <StatusBadge domain={node.kind === "goal" ? "goal" : "intent"} value={node.state} dot />
                  ) : (
                    <Badge variant="outline" className="font-mono">
                      {node.state}
                    </Badge>
                  )}
                  <span className="text-muted-foreground">
                    {t("detail.priority")}: <span className="tabular-nums">{node.priority}</span>
                  </span>
                  {node.origin && (
                    <span className="truncate font-mono text-muted-foreground" title={node.origin}>
                      {node.origin}
                    </span>
                  )}
                </div>
                <section className="border-t pt-3">
                  <h4 className="mb-1.5 font-medium text-muted-foreground text-xs">{tf("payload")}</h4>
                  <PayloadView payload={node.payload} />
                </section>
                <section className="border-t pt-3">
                  <div className="mb-1.5 flex items-center justify-between">
                    <h4 className="font-medium text-muted-foreground text-xs">{t("detail.raw")}</h4>
                    <button
                      type="button"
                      onClick={copy}
                      className="text-muted-foreground text-xs transition-colors hover:text-foreground"
                    >
                      {copied ? t("detail.copied") : t("detail.copy")}
                    </button>
                  </div>
                  <pre className="max-h-64 overflow-auto whitespace-pre-wrap break-all rounded-md border bg-muted/50 p-3 font-mono text-xs leading-relaxed">
                    {JSON.stringify(node, null, 2)}
                  </pre>
                </section>
              </div>
            </ScrollArea>
          </>
        )}
        {open && !node && (
          <div className="flex flex-1 items-center justify-center p-6 text-center text-muted-foreground text-sm">
            {error ?? t("empty")}
          </div>
        )}
      </SheetContent>
    </Sheet>
  );
}
