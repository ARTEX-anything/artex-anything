"use client";

import { useCallback, useEffect, useRef, useState } from "react";

import { useTranslations } from "next-intl";

import { SystemComingSoon } from "@/components/system-coming-soon";
import { SystemPageHeader } from "@/components/system-page-header";
import { Badge } from "@/components/ui/badge";
import { api } from "@/lib/api";
import type { Health } from "@/lib/types";

// Live server-log viewer. The CP3 API contract has NO log endpoints (no
// /api/logs/stream, no /api/logs/history — ARTEX's SSE tail cannot be ported
// without inventing routes), so this page is an honest placeholder: it polls
// GET /api/health for liveness and explains that log streaming lands with the
// observability stage. When the server grows a log stream, replace the poll
// below with an EventSource on sseUrl("/api/logs/stream?since=0") following
// ARTEX's system/logs page (ring replay + filter + pause + level dots).
const POLL_MS = 10_000;

export default function SystemLogsPage() {
  const t = useTranslations("system.logs");
  const tn = useTranslations("nav");
  const [health, setHealth] = useState<Health | null>(null);
  const [lastChecked, setLastChecked] = useState("");
  const timer = useRef<ReturnType<typeof setInterval> | null>(null);

  const poll = useCallback(() => {
    api
      .health()
      .then(setHealth)
      .catch(() => setHealth(null))
      .finally(() => setLastChecked(new Date().toLocaleTimeString()));
  }, []);

  useEffect(() => {
    poll();
    timer.current = setInterval(poll, POLL_MS);
    return () => {
      if (timer.current) clearInterval(timer.current);
    };
  }, [poll]);

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <SystemPageHeader title={tn("logs")} subtitle={t("subtitle")} />

      <div className="flex flex-wrap items-center gap-3 text-sm">
        {health ? (
          <Badge variant="outline" className="border-emerald-500/50 text-emerald-600 dark:text-emerald-400">
            {t("serverReachable")}
          </Badge>
        ) : (
          <Badge variant="outline" className="border-destructive/50 text-destructive">
            {t("serverDown")}
          </Badge>
        )}
        {lastChecked && (
          <span className="text-muted-foreground text-xs">{t("lastChecked", { time: lastChecked })}</span>
        )}
      </div>

      <SystemComingSoon />
      <p className="text-muted-foreground text-sm">{t("placeholderBody")}</p>
    </div>
  );
}
