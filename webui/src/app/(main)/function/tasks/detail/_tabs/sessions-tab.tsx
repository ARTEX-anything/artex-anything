"use client";

import * as React from "react";

import { ArrowUpIcon, BotIcon, BrainIcon, PauseIcon, PlayIcon, WrenchIcon } from "lucide-react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { SideQuestionPanel } from "@/components/side-question-panel";
import { StatusBadge } from "@/components/status-badge";
import { Transcript } from "@/components/transcript";
import { Button } from "@/components/ui/button";
import { Skeleton } from "@/components/ui/skeleton";
import { Textarea } from "@/components/ui/textarea";
import { useActivityStream } from "@/hooks/use-activity-stream";
import { api } from "@/lib/api";
import { intentCanMessage, intentCanPause, intentCanResume, intentGate } from "@/lib/channels";
import type { Intent } from "@/lib/types";

// Sessions tab — ARTEX sessions-tab semantics adapted to the CP3 surface: a
// channel switcher with the two fixed chat channels (main agent / planner)
// plus one channel per superviseable intent (GET /tasks/:id/intents: summary,
// state badge, live dot). Selecting a channel shows its transcript slice
// (worker=="main" | worker=="planner" | ?node_id=<intent>) via the same
// activity stream hook the Activity tab uses, narrowed server-side.
//
// Composers: main/planner POST /api/chat with the channel; an intent channel's
// composer is ENABLED ONLY while that intent is paused (the engine contract —
// 409 otherwise); pause/resume buttons sit beside it. A side question can be
// asked about the main channel or any intent channel (read-only one-shot Q&A
// over a frozen snapshot; the parent keeps running).

type ChannelKey = { type: "main" } | { type: "planner" } | { type: "intent"; id: number };

const channelKeyOf = (c: ChannelKey): string => (c.type === "intent" ? `intent:${c.id}` : c.type);

export function SessionsTab({ taskId }: { taskId: number }) {
  const t = useTranslations("tasks.detail.sessions");
  const [intents, setIntents] = React.useState<Intent[]>([]);
  const [intentsLoaded, setIntentsLoaded] = React.useState(false);
  const [selected, setSelected] = React.useState<ChannelKey>({ type: "main" });
  const [input, setInput] = React.useState("");
  const [sending, setSending] = React.useState(false);
  const [controlling, setControlling] = React.useState<number | null>(null);

  // Intent list poll — drives the channel list AND the selected intent's
  // state (the composer gate must follow pause/resume within a poll tick).
  React.useEffect(() => {
    let alive = true;
    const load = () =>
      api
        .taskIntents(taskId)
        .then((r) => {
          if (!alive) return;
          setIntents(r.intents);
          setIntentsLoaded(true);
        })
        .catch(() => {
          // best-effort poll; the next tick retries
        });
    void load();
    const timer = setInterval(load, 5000);
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, [taskId]);

  const selectedIntent = selected.type === "intent" ? (intents.find((i) => i.id === selected.id) ?? null) : null;

  const stream = useActivityStream(taskId, {
    detail: true,
    channel: selected.type === "main" ? "main" : selected.type === "planner" ? "planner" : undefined,
    nodeID: selected.type === "intent" ? String(selected.id) : undefined,
  });

  const viewportRef = React.useRef<HTMLDivElement | null>(null);
  const stickRef = React.useRef(true);
  // biome-ignore lint/correctness/useExhaustiveDependencies: re-stick on every transcript append
  React.useEffect(() => {
    const el = viewportRef.current;
    if (el && stickRef.current) el.scrollTop = el.scrollHeight;
  }, [stream.activity]);

  function selectChannel(c: ChannelKey) {
    setSelected(c);
    setInput("");
    stickRef.current = true;
  }

  async function send() {
    const text = input.trim();
    if (!text || sending || selected.type === "intent") return;
    setSending(true);
    try {
      await api.chatSend({ taskID: taskId, text, channel: selected.type });
      setInput("");
      stickRef.current = true;
    } catch (e) {
      toast.error(`${t("sendFailed")}: ${(e as Error).message}`);
    } finally {
      setSending(false);
    }
  }

  async function controlIntent(intent: Intent, action: "pause" | "resume") {
    if (controlling !== null) return;
    setControlling(intent.id);
    try {
      const r =
        action === "pause" ? await api.intentPause(taskId, intent.id) : await api.intentResume(taskId, intent.id);
      setIntents((cur) => cur.map((i) => (i.id === intent.id ? { ...i, state: r.state } : i)));
    } catch (e) {
      toast.error(`${t("controlFailed")}: ${(e as Error).message}`);
    } finally {
      setControlling(null);
    }
  }

  async function messageIntent(intent: Intent) {
    const text = input.trim();
    if (!text || sending || !intentCanMessage(intent.state)) return;
    setSending(true);
    const requestId =
      globalThis.crypto?.randomUUID?.() ?? `msg-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 10)}`;
    try {
      const r = await api.intentMessage(taskId, intent.id, { message: text, request_id: requestId });
      setIntents((cur) => cur.map((i) => (i.id === intent.id ? { ...i, state: r.state } : i)));
      setInput("");
      stickRef.current = true;
    } catch (e) {
      toast.error(`${t("sendFailed")}: ${(e as Error).message}`);
    } finally {
      setSending(false);
    }
  }

  const channelTitle =
    selected.type === "main"
      ? t("channels.main")
      : selected.type === "planner"
        ? t("channels.planner")
        : t("intentChannel", { id: selected.id });

  const gate = selectedIntent ? intentGate(selectedIntent.state) : null;

  return (
    <div className="grid min-h-[28rem] grid-cols-1 grid-rows-[minmax(10rem,14rem)_minmax(0,1fr)] gap-3 lg:h-[calc(100vh-16rem)] lg:grid-cols-[18rem_minmax(0,1fr)] lg:grid-rows-[minmax(0,1fr)]">
      {/* left rail: channel switcher */}
      <div className="flex min-h-0 min-w-0 flex-col overflow-hidden rounded-lg border bg-card">
        <div className="border-b px-3 py-2 font-medium text-muted-foreground text-xs">{t("channelList")}</div>
        <div data-slot="scroll-area-viewport" className="min-h-0 flex-1 overflow-y-auto p-2">
          {/* fixed channels */}
          <ChannelRow
            active={selected.type === "main"}
            icon={<BotIcon className="size-3.5" />}
            label={t("channels.main")}
            onClick={() => selectChannel({ type: "main" })}
          />
          <ChannelRow
            active={selected.type === "planner"}
            icon={<BrainIcon className="size-3.5" />}
            label={t("channels.planner")}
            onClick={() => selectChannel({ type: "planner" })}
          />

          <div className="mt-3 mb-1 flex items-center gap-1.5 px-2 font-medium text-[11px] text-muted-foreground">
            <WrenchIcon className="size-3" />
            {t("intentChannels")}
          </div>
          {!intentsLoaded && (
            <div className="flex flex-col gap-2 p-2">
              {[0, 1, 2].map((i) => (
                <Skeleton key={i} className="h-8 w-full" />
              ))}
            </div>
          )}
          {intentsLoaded && intents.length === 0 && (
            <p className="px-2 py-3 text-muted-foreground text-xs">{t("noIntents")}</p>
          )}
          {intents.map((intent) => (
            <ChannelRow
              key={intent.id}
              active={selected.type === "intent" && selected.id === intent.id}
              icon={
                <span className="flex w-3.5 shrink-0 items-center justify-center">
                  {intent.live && <span className="size-1.5 animate-pulse rounded-full bg-blue-500" />}
                </span>
              }
              label={intent.summary || `#${intent.id}`}
              suffix={<code className="shrink-0 font-mono text-[10px] text-muted-foreground">#{intent.id}</code>}
              badge={<StatusBadge domain="intent" value={intent.state} className="shrink-0 px-1 py-0 text-[9px]" />}
              onClick={() => selectChannel({ type: "intent", id: intent.id })}
            />
          ))}
        </div>
      </div>

      {/* right pane: the selected channel's transcript + composer */}
      <div className="flex min-h-0 min-w-0 flex-col overflow-hidden rounded-lg border bg-card">
        <div className="flex min-w-0 flex-wrap items-center gap-2 border-b px-3 py-2">
          <span className="min-w-0 truncate font-medium text-sm">{channelTitle}</span>
          {selectedIntent && selectedIntent.summary && (
            <span className="min-w-0 truncate text-muted-foreground text-xs" title={selectedIntent.summary}>
              {selectedIntent.summary}
            </span>
          )}
          {selectedIntent && <StatusBadge domain="intent" value={selectedIntent.state} dot className="shrink-0" />}
          {stream.live && (
            <span className="inline-flex items-center gap-1 rounded bg-blue-500/15 px-1.5 py-0.5 font-medium text-[10px] text-blue-600 dark:text-blue-400">
              <span className="size-1 animate-pulse rounded-full bg-blue-500" />
              {t("live")}
            </span>
          )}
          <div className="ml-auto">
            <SideQuestionPanel
              parent={
                selected.type === "intent" && selectedIntent
                  ? { type: "intent", id: selectedIntent.id, task_id: taskId }
                  : selected.type === "main"
                    ? { type: "task-chat", id: taskId }
                    : null
              }
            />
          </div>
        </div>

        <div
          ref={viewportRef}
          data-slot="scroll-area-viewport"
          onScroll={() => {
            const el = viewportRef.current;
            if (el) stickRef.current = el.scrollHeight - el.scrollTop - el.clientHeight < 80;
          }}
          className="min-h-0 flex-1 overflow-y-auto p-3"
        >
          {stream.loaded ? (
            <Transcript activity={stream.activity} live={stream.live} taskId={taskId} />
          ) : stream.error ? (
            <p className="text-destructive p-2 text-xs">
              {t("loadFailed")}: {stream.error}
            </p>
          ) : (
            <div className="flex flex-col gap-2 p-2">
              {[0, 1, 2, 3].map((i) => (
                <Skeleton key={i} className="h-8 w-full" />
              ))}
            </div>
          )}
        </div>

        {/* composer per channel */}
        {selected.type === "intent" && selectedIntent ? (
          <div className="border-t p-3">
            <div className="mb-2 flex flex-wrap items-center gap-2">
              <Button
                size="sm"
                variant="outline"
                className="gap-1"
                disabled={!intentCanPause(selectedIntent.state, selectedIntent.live) || controlling !== null}
                onClick={() => void controlIntent(selectedIntent, "pause")}
                title={t("pauseHint")}
              >
                <PauseIcon className="size-3.5" />
                {controlling === selectedIntent.id ? t("working") : t("pause")}
              </Button>
              <Button
                size="sm"
                variant="outline"
                className="gap-1"
                disabled={!intentCanResume(selectedIntent.state) || controlling !== null}
                onClick={() => void controlIntent(selectedIntent, "resume")}
                title={t("resumeHint")}
              >
                <PlayIcon className="size-3.5" />
                {t("resume")}
              </Button>
              <span className="min-w-0 flex-1 text-muted-foreground text-xs">
                {gate === "running" && t("gateRunning")}
                {gate === "idle" && t("gateIdle")}
                {gate === "paused" && t("gatePaused")}
              </span>
            </div>
            <div className="flex items-end gap-2">
              <Textarea
                value={input}
                onChange={(e) => setInput(e.target.value)}
                onKeyDown={(e) => {
                  if (e.key === "Enter" && !e.shiftKey) {
                    e.preventDefault();
                    void messageIntent(selectedIntent);
                  }
                }}
                rows={1}
                disabled={!intentCanMessage(selectedIntent.state) || sending}
                placeholder={
                  intentCanMessage(selectedIntent.state) ? t("intentPlaceholder") : t("intentPlaceholderOff")
                }
                className="max-h-40 min-h-9 flex-1 resize-none"
              />
              <Button
                size="icon"
                onClick={() => void messageIntent(selectedIntent)}
                disabled={!intentCanMessage(selectedIntent.state) || sending || !input.trim()}
              >
                <ArrowUpIcon />
              </Button>
            </div>
          </div>
        ) : (
          <div className="flex items-end gap-2 border-t p-3">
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
              disabled={sending}
              placeholder={selected.type === "planner" ? t("plannerPlaceholder") : t("mainPlaceholder")}
              className="max-h-40 min-h-9 flex-1 resize-none"
            />
            <Button size="icon" onClick={() => void send()} disabled={sending || !input.trim()}>
              <ArrowUpIcon />
            </Button>
          </div>
        )}
      </div>
    </div>
  );
}

function ChannelRow({
  active,
  icon,
  label,
  suffix,
  badge,
  onClick,
}: {
  active: boolean;
  icon: React.ReactNode;
  label: string;
  suffix?: React.ReactNode;
  badge?: React.ReactNode;
  onClick: () => void;
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={`flex min-w-0 w-full items-center gap-1.5 rounded-md px-2 py-1.5 text-left text-sm transition-colors ${
        active ? "bg-accent text-accent-foreground" : "hover:bg-accent/50"
      }`}
    >
      {icon}
      <span className="min-w-0 flex-1 truncate">{label}</span>
      {badge}
      {suffix}
    </button>
  );
}
