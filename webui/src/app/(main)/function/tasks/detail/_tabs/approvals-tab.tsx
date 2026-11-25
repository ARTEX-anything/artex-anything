"use client";

import * as React from "react";

import { CheckIcon, ShieldAlertIcon, XIcon } from "lucide-react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { fmtTime } from "@/components/function/format";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { api } from "@/lib/api";
import type { Approval } from "@/lib/types";

// Approvals tab — pending approvals for THIS task with inline decide actions
// (POST /api/approvals/:id/decide). An optional reason can be typed before
// deciding; a 409 (already decided elsewhere) surfaces as a toast and the
// next poll drops the row.
export function ApprovalsTab({ taskId }: { taskId: number }) {
  const t = useTranslations("approvals");
  const [approvals, setApprovals] = React.useState<Approval[] | null>(null);
  const [reasons, setReasons] = React.useState<Record<number, string>>({});
  const [deciding, setDeciding] = React.useState<number | null>(null);

  const load = React.useCallback(async () => {
    try {
      const r = await api.approvalsPending();
      setApprovals(r.approvals.filter((a) => a.task_id === taskId));
    } catch {
      /* keep last list; the poll retries */
    }
  }, [taskId]);

  React.useEffect(() => {
    void load();
    const timer = setInterval(() => void load(), 5000);
    return () => clearInterval(timer);
  }, [load]);

  async function decide(approval: Approval, approve: boolean) {
    setDeciding(approval.id);
    try {
      const reason = reasons[approval.id]?.trim();
      await api.approvalDecide(approval.id, { approve, reason: reason || undefined });
      toast.success(t(approve ? "approvedToast" : "deniedToast", { id: approval.id }));
      await load();
    } catch (e) {
      toast.error(`${t("decideFailed")}: ${(e as Error).message}`);
    } finally {
      setDeciding(null);
    }
  }

  return (
    <div className="flex flex-col gap-3">
      {approvals === null && <p className="text-muted-foreground text-sm">{t("loading")}</p>}
      {approvals !== null && approvals.length === 0 && (
        <div className="flex flex-col items-center gap-2 p-10 text-center">
          <ShieldAlertIcon className="size-8 text-muted-foreground/50" />
          <p className="text-muted-foreground text-sm">{t("emptyTask")}</p>
        </div>
      )}
      {approvals?.map((a) => (
        <Card key={a.id}>
          <CardContent className="flex flex-col gap-2 p-4">
            <div className="flex flex-wrap items-center gap-2 text-xs">
              <ShieldAlertIcon className="size-3.5 shrink-0 text-amber-500" />
              <code className="rounded bg-muted px-1.5 py-0.5 font-mono">{a.tool}</code>
              <Badge variant="outline">{t("statusPending")}</Badge>
              <span className="text-muted-foreground">
                #{a.id} · {fmtTime(a.created_at)} · {t("timeout")} {fmtTime(a.timeout_at)}
              </span>
            </div>
            <pre className="max-h-32 overflow-auto whitespace-pre-wrap break-all rounded bg-muted/50 p-2 font-mono text-[11px] leading-relaxed">
              {JSON.stringify(a.input, null, 2)}
            </pre>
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
