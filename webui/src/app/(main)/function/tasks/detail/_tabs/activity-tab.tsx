"use client";

import * as React from "react";

import { useTranslations } from "next-intl";

import { Transcript } from "@/components/transcript";
import { Skeleton } from "@/components/ui/skeleton";
import { useActivityStream } from "@/hooks/use-activity-stream";

// Activity tab — the live execution replay: backlog GET + SSE via
// useActivityStream (backlog/live merge, dedup and overflow-reconnect are the
// hook's job), rendered by the shared Transcript component.
//
// The scroll container carries data-slot="scroll-area-viewport" because the
// Transcript's IntersectionObserver keys lazy detail fetching off that slot
// (see transcript.tsx useInView) — same contract as the ui/ScrollArea viewport.
export function ActivityTab({ taskId }: { taskId: number }) {
  const t = useTranslations("tasks.detail.activity");
  const stream = useActivityStream(taskId, { detail: true });
  const viewportRef = React.useRef<HTMLDivElement | null>(null);
  const stickRef = React.useRef(true);

  // Stick to the bottom while the user is already at (or near) the bottom;
  // scrolling up releases the stick so reading history is not interrupted.
  function onScroll() {
    const el = viewportRef.current;
    if (!el) return;
    stickRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
  }

  // biome-ignore lint/correctness/useExhaustiveDependencies: re-stick on every transcript append
  React.useEffect(() => {
    const el = viewportRef.current;
    if (el && stickRef.current) el.scrollTop = el.scrollHeight;
  }, [stream.activity]);

  let streamText = t("idle");
  if (stream.error) streamText = `${t("streamError")}: ${stream.error}`;
  if (stream.live) streamText = t("live");
  return (
    <div className="flex flex-col gap-2">
      <div className="flex items-center gap-2 text-muted-foreground text-xs">
        <span
          className={`inline-block size-1.5 rounded-full ${
            stream.live ? "animate-pulse bg-blue-500" : "bg-muted-foreground/40"
          }`}
        />
        {streamText}
      </div>
      <div
        ref={viewportRef}
        data-slot="scroll-area-viewport"
        onScroll={onScroll}
        className="h-[calc(100vh-16rem)] min-h-[24rem] overflow-y-auto rounded-lg border p-2"
      >
        {stream.loaded ? (
          <Transcript activity={stream.activity} live={stream.live} taskId={taskId} />
        ) : (
          <div className="flex flex-col gap-2 p-2">
            {[0, 1, 2, 3, 4].map((i) => (
              <Skeleton key={i} className="h-8 w-full" />
            ))}
          </div>
        )}
      </div>
    </div>
  );
}
