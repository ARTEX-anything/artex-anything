"use client";

import * as React from "react";

import Link from "next/link";

import { CheckIcon, RefreshCwIcon, ShieldAlertIcon, XIcon } from "lucide-react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { fmtTime } from "@/components/function/format";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Input } from "@/components/ui/input";
import { api } from "@/lib/api";
import type { Approval } from "@/lib/types";

// approvalInputText renders the approval's input payload. The server
// serializes approvalDTO.Input as a JSON-encoded STRING; JSON.stringify-ing
// that double-encodes it (quoted + escaped) — strings pass through verbatim,
// anything else (mock objects, future shapes) gets stringified.
function approvalInputText(input: unknown): string {
  if (typeof input === "string") return input;
  try {
    return JSON.stringify(input, null, 2);
  } catch {
    return String(input);
  }
}

// Approvals — the cross-task pending queue (GET /api/approvals/pending),
// auto-refreshed every 5s. Each card: tool name, truncated input preview
// (collapsible to full JSON, ARTEX approval-records styling), task link, and
// Approve/Deny with an optional reason. A 409 (already decided elsewhere)
// surfaces as a toast and disappears on the next poll.
export default function ApprovalsPage() {
  const t = useTranslations("approvals");
  const [approvals, setApprovals] = React.useState<Approval[] | null>(null);
  const [error, setError] = React.useState<string | null>(null);
  const [reasons, setReasons] = React.useState<Record<number, string>>({});
  const [deciding, setDeciding] = React.useState<number | null>(null);
  // Bumped after a decision so the 5s poll's next tick is not the only
  // refresh path (the tick itself is never read — the setter is the trigger).
  const [_refreshTick, setRefreshTick] = React.useState(0);

  React.useEffect(() => {
    let alive = true;
    const load = async () => {
      try {
        const r = await api.approvalsPending();
        if (!alive) return;
        setApprovals(r.approvals);
        setError(null);
      } catch (e) {
        if (alive) setError((e as Error).message);
      }
    };
    void load();
    const timer = setInterval(load, 5000);
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, []);

  async function decide(approval: Approval, approve: boolean) {
    setDeciding(approval.id);
    try {
      const reason = reasons[approval.id]?.trim();
      await api.approvalDecide(approval.id, { approve, reason: reason || undefined });
      toast.success(t(approve ? "approvedToast" : "deniedToast", { id: approval.id }));
      setRefreshTick((n) => n + 1);
    } catch (e) {
      toast.error(`${t("decideFailed")}: ${(e as Error).message}`);
    } finally {
      setDeciding(null);
    }
  }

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
      {approvals === null && !error && <p className="text-muted-foreground text-sm">{t("loading")}</p>}
      {approvals !== null && approvals.length === 0 && (
        <div className="flex flex-col items-center gap-2 p-10 text-center">
          <ShieldAlertIcon className="size-8 text-muted-foreground/50" />
          <p className="text-muted-foreground text-sm">{t("empty")}</p>
        </div>
      )}

      {approvals?.map((a) => (
        <Card key={a.id}>
          <CardContent className="flex flex-col gap-2 p-4">
            <div className="flex flex-wrap items-center gap-2 text-xs">
              <ShieldAlertIcon className="size-3.5 shrink-0 text-amber-500" />
              <span className="font-medium">{t("approvalTitle", { id: a.id })}</span>
              <code className="rounded bg-muted px-1.5 py-0.5 font-mono">{a.tool}</code>
              <Badge variant="outline">{t("statusPending")}</Badge>
              <Link href={`/function/tasks/detail?id=${a.task_id}`} className="text-primary hover:underline">
                {t("task", { id: a.task_id })}
              </Link>
              <span className="ml-auto text-muted-foreground tabular-nums">
                {fmtTime(a.created_at)} · {t("timeout")} {fmtTime(a.timeout_at)}
              </span>
            </div>
            <Collapsible>
              <div className="relative">
                <pre className="max-h-24 overflow-hidden whitespace-pre-wrap break-all rounded bg-muted/50 p-2 pr-16 font-mono text-[11px] leading-relaxed">
                  {approvalInputText(a.input)}
                </pre>
                <CollapsibleTrigger className="absolute top-1.5 right-1.5 rounded bg-background/80 px-1.5 py-0.5 text-[10px] text-muted-foreground hover:text-foreground">
                  {t("showAll")}
                </CollapsibleTrigger>
              </div>
              <CollapsibleContent>
                <pre className="max-h-64 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/50 p-2 font-mono text-[11px] leading-relaxed">
                  {approvalInputText(a.input)}
                </pre>
              </CollapsibleContent>
            </Collapsible>
            <div className="flex flex-wrap items-center gap-2">
              <Input
                value={reasons[a.id] ?? ""}
                onChange={(e) => setReasons((r) => ({ ...r, [a.id]: e.target.value }))}
                placeholder={t("reasonPlaceholder")}
                className="h-8 max-w-xs flex-1 text-xs"
              />
              <Button size="sm" onClick={() => void decide(a, true)} disabled={deciding === a.id}>
                <CheckIcon />
                {t("approve")}
              </Button>
              <Button
                size="sm"
                variant="destructive"
                onClick={() => void decide(a, false)}
                disabled={deciding === a.id}
              >
                <XIcon />
                {t("deny")}
              </Button>
            </div>
          </CardContent>
        </Card>
      ))}
    </div>
  );
}
