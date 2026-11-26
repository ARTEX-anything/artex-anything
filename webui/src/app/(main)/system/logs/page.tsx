"use client";

import * as React from "react";

import { ArrowDownToLine, Eraser } from "lucide-react";
import { useTranslations } from "next-intl";

import { SystemPageHeader } from "@/components/system-page-header";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { useLogsStream } from "@/hooks/use-logs-stream";
import { cn } from "@/lib/utils";

// Live server-log tail over SSE (GET /api/logs/stream). The backend keeps a
// 1000-entry ring with monotonic seq; the stream replays it on connect and
// Last-Event-ID resumes exactly after the last seen line on reconnect. Ping
// frames are SSE comments — EventSource swallows them.
//
// Pause-on-scroll-up: incoming lines always accumulate (nothing is dropped —
// the view just stops following). Scrolling back to the bottom (or the
// jump-to-bottom button) resumes the live tail.

const STICK_THRESHOLD = 40;

function fmtClock(ts: string): string {
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return "--:--:--";
  const p = (n: number) => String(n).padStart(2, "0");
  return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
}

// Log lines are raw `s.logf` strings; the level is inferred from the usual
// markers so errors/warns read at a glance in the tail.
function lineTone(line: string): string {
  if (/\bERROR\b/i.test(line)) return "text-red-600 dark:text-red-400";
  if (/\bWARN\b/i.test(line)) return "text-amber-600 dark:text-amber-400";
  return "text-foreground/80";
}

export default function SystemLogsPage() {
  const t = useTranslations("system.logs");
  const tn = useTranslations("nav");
  const { lines, live, error, clear } = useLogsStream();
  // Follow the tail while the viewport is (or was) at the bottom; scrolling up
  // pauses the follow without dropping incoming lines.
  const [stuck, setStuck] = React.useState(true);
  const bottom = React.useRef<HTMLDivElement>(null);

  React.useEffect(() => {
    if (stuck) bottom.current?.scrollIntoView();
  }, [stuck]);

  const onScroll = (e: React.UIEvent<HTMLDivElement>) => {
    const el = e.currentTarget;
    setStuck(el.scrollHeight - el.scrollTop - el.clientHeight < STICK_THRESHOLD);
  };

  const jumpToBottom = () => {
    setStuck(true);
    bottom.current?.scrollIntoView({ behavior: "smooth" });
  };

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <SystemPageHeader title={tn("logs")} subtitle={t("subtitle")} />

      <div className="flex flex-wrap items-center gap-2">
        {live ? (
          <Badge variant="outline" className="border-emerald-500/50 text-emerald-600 dark:text-emerald-400">
            {t("live")}
          </Badge>
        ) : (
          <Badge variant="outline" className="border-amber-500/50 text-amber-600 dark:text-amber-400">
            {t("reconnecting")}
          </Badge>
        )}
        <span className="text-muted-foreground text-xs">{t("count", { n: lines.length })}</span>
        <span className="ml-auto flex items-center gap-2">
          {!stuck && (
            <Button size="sm" variant="outline" className="h-8" onClick={jumpToBottom}>
              <ArrowDownToLine />
              {t("jumpToBottom")}
            </Button>
          )}
          <Button size="sm" variant="outline" className="h-8" onClick={clear}>
            <Eraser />
            {t("clear")}
          </Button>
        </span>
      </div>

      <div
        onScroll={onScroll}
        className="h-[calc(100vh-16rem)] overflow-auto rounded-lg border bg-card p-2 font-mono text-xs leading-relaxed"
      >
        {lines.length === 0 ? (
          <p className="py-10 text-center text-muted-foreground">{error ?? t("empty")}</p>
        ) : (
          lines.map((l) => (
            <div key={l.seq} className="flex items-start gap-2 px-1 py-0.5 hover:bg-muted/40">
              <span className="shrink-0 text-muted-foreground/70 tabular-nums">{fmtClock(l.ts)}</span>
              <span className={cn("min-w-0 whitespace-pre-wrap break-words", lineTone(l.line))}>{l.line}</span>
            </div>
          ))
        )}
        <div ref={bottom} />
      </div>
    </div>
  );
}
