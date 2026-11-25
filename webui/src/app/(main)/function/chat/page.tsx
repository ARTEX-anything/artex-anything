"use client";

import * as React from "react";

import { ArrowUpIcon, BotIcon } from "lucide-react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { TaskSelect, useTaskList } from "@/components/function/task-select";
import { Transcript } from "@/components/transcript";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Textarea } from "@/components/ui/textarea";
import { useActivityStream } from "@/hooks/use-activity-stream";
import { api } from "@/lib/api";
import type { Event } from "@/lib/types";

// Chat — the HITL main-role conversation, ported from ARTEX's chat page
// structure (task selector → live transcript → composer) to the CP3
// single-task model: POST /api/chat queues one main-role turn over graph
// tools; the human turn lands as (worker:"main", kind:"user") and the reply
// as kind:"result" (or kind:"error") on /api/tasks/:id/chat/stream, which is
// the same activity stream the hook already consumes — we render the
// worker=="main" slice of it. Conversation continuity is server-side (the
// engine replays the last 20 main-transcript turns).

// isMainRow filters the transcript slice owned by the HITL chat role. Errors
// from other workers are engine noise, not chat; main's own error rows are
// the failed-turn case and stay.
function isMainRow(e: Event): boolean {
  return e.worker === "main" && (e.kind === "user" || e.kind === "result" || e.kind === "error");
}

export default function ChatPage() {
  const t = useTranslations("chat");
  const { tasks, error: listError } = useTaskList();
  const [selected, setSelected] = React.useState<number | null>(null);
  const [input, setInput] = React.useState("");
  const [sending, setSending] = React.useState(false);

  // Default to the newest task once the list arrives.
  React.useEffect(() => {
    setSelected((cur) => cur ?? tasks[0]?.id ?? null);
  }, [tasks]);

  const stream = useActivityStream(selected);
  const rows = React.useMemo(() => stream.activity.filter(isMainRow), [stream.activity]);
  const viewportRef = React.useRef<HTMLDivElement | null>(null);
  const stickRef = React.useRef(true);

  React.useEffect(() => {
    const el = viewportRef.current;
    if (el && stickRef.current) el.scrollTop = el.scrollHeight;
  }, []);

  async function send() {
    const text = input.trim();
    if (!text || selected == null || sending) return;
    setSending(true);
    try {
      await api.chatSend({ taskID: selected, text });
      setInput("");
      stickRef.current = true;
    } catch (e) {
      toast.error(`${t("sendFailed")}: ${(e as Error).message}`);
    } finally {
      setSending(false);
    }
  }

  const task = tasks.find((taskItem) => taskItem.id === selected);

  return (
    <div className="flex h-[calc(100vh-7rem)] min-h-[28rem] flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <h1 className="font-semibold text-lg tracking-tight">{t("title")}</h1>
        <TaskSelect tasks={tasks} value={selected} onChange={setSelected} className="w-full sm:w-96" />
        {stream.live && (
          <span className="inline-flex items-center gap-1 rounded bg-blue-500/15 px-1.5 py-0.5 font-medium text-[10px] text-blue-600 dark:text-blue-400">
            <span className="size-1 animate-pulse rounded-full bg-blue-500" />
            {t("live")}
          </span>
        )}
        {task && (
          <span className="min-w-0 flex-1 truncate text-muted-foreground text-xs" title={task.goal}>
            {task.goal || task.description}
          </span>
        )}
      </div>

      {listError && (
        <p className="text-destructive text-xs">
          {t("listFailed")}: {listError}
        </p>
      )}

      {/* Transcript: right-aligned user bubbles + full-width answers, same
          renderer as the task detail (detail bodies resolve lazily). */}
      <div
        ref={viewportRef}
        data-slot="scroll-area-viewport"
        onScroll={() => {
          const el = viewportRef.current;
          if (el) stickRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
        }}
        className="min-h-0 flex-1 overflow-y-auto rounded-lg border p-3"
      >
        {stream.loaded ? (
          <Transcript activity={rows} live={stream.live} taskId={selected ?? undefined} />
        ) : (
          <div className="flex flex-col gap-2 p-2">
            {[0, 1, 2].map((i) => (
              <Skeleton key={i} className="h-8 w-full" />
            ))}
          </div>
        )}
      </div>

      {/* Composer */}
      <div className="flex items-end gap-2">
        <div className="flex size-8 shrink-0 items-center justify-center rounded-full bg-primary/10">
          <BotIcon className="size-4 text-primary" />
        </div>
        <Textarea
          value={input}
          onChange={(e) => setInput(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Enter" && !e.shiftKey) {
              e.preventDefault();
              void send();
            }
          }}
          rows={1}
          disabled={selected == null || sending}
          placeholder={selected == null ? t("placeholderNoTask") : t("placeholder")}
          className="max-h-40 min-h-9 flex-1 resize-none"
        />
        <Button size="icon" onClick={() => void send()} disabled={selected == null || sending || !input.trim()}>
          <ArrowUpIcon />
        </Button>
      </div>
    </div>
  );
}
