"use client";

import * as React from "react";

import {
  ArrowUpIcon,
  BotIcon,
  BrainIcon,
  ChevronDownIcon,
  ChevronRightIcon,
  MoreHorizontalIcon,
  PencilIcon,
  PinIcon,
  PinOffIcon,
  PlusIcon,
  Square,
  Trash2Icon,
  WrenchIcon,
} from "lucide-react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { SideQuestionPanel } from "@/components/side-question-panel";
import { Transcript } from "@/components/transcript";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { Textarea } from "@/components/ui/textarea";
import { useConversationDetailProvider, useConversationStream } from "@/hooks/use-conversation-stream";
import { api } from "@/lib/api";
import type { AgentKey, Conversation } from "@/lib/types";

// Conversations — standalone chats with the three builtin agent identities
// (planner / mainagent / worker), running the generic chat agent with that
// role's prompts (NOT the autonomous loop). ARTEX chat-page shape: the left
// rail groups conversations by agent into collapsible groups (pinned rows
// first, flat), the right pane is the selected conversation's transcript with
// an in-flight stop button. Standalone conversations have no task transcript,
// so the old HITL main-role chat lives on the task detail's Sessions tab.

const AGENT_KEYS: AgentKey[] = ["planner", "mainagent", "worker"];

function agentIcon(key: string) {
  if (key === "planner") return BrainIcon;
  if (key === "worker") return WrenchIcon;
  return BotIcon;
}

function LiveBadge({ label }: { label: string }) {
  return (
    <span className="inline-flex items-center gap-1 rounded bg-blue-500/15 px-1.5 py-0.5 font-medium text-[10px] text-blue-600 dark:text-blue-400">
      <span className="size-1 animate-pulse rounded-full bg-blue-500" />
      {label}
    </span>
  );
}

// ConversationItem — one rail row: title, date, running marker, inline rename
// (double-click or the menu), pin toggle, delete with confirm.
const ConversationItem = React.memo(function ConversationItem({
  conv,
  agentLabel,
  active,
  renaming,
  renameText,
  onSelect,
  onStartRename,
  onRenameText,
  onCommitRename,
  onCancelRename,
  onTogglePinned,
  onDelete,
}: {
  conv: Conversation;
  agentLabel: string;
  active: boolean;
  renaming: boolean;
  renameText: string;
  onSelect: (id: number) => void;
  onStartRename: (conv: Conversation) => void;
  onRenameText: (v: string) => void;
  onCommitRename: (id: number, title: string) => void;
  onCancelRename: () => void;
  onTogglePinned: (conv: Conversation) => void;
  onDelete: (conv: Conversation) => void;
}) {
  const t = useTranslations("chat");
  const renameInputRef = React.useRef<HTMLInputElement>(null);
  const cancelRenameRef = React.useRef(false);

  React.useEffect(() => {
    if (renaming) renameInputRef.current?.focus();
  }, [renaming]);

  return (
    <div
      className={`group flex min-w-0 items-center gap-1 rounded-md pr-1 transition-colors ${
        active ? "bg-accent text-accent-foreground" : "hover:bg-accent/50"
      }`}
    >
      {renaming ? (
        <input
          ref={renameInputRef}
          value={renameText}
          onChange={(e) => onRenameText(e.target.value)}
          onBlur={() => {
            if (!cancelRenameRef.current) onCommitRename(conv.id, renameText);
          }}
          onKeyDown={(e) => {
            if (e.key === "Enter") onCommitRename(conv.id, renameText);
            if (e.key === "Escape") {
              e.preventDefault();
              cancelRenameRef.current = true;
              onCancelRename();
            }
          }}
          className="border-input bg-background min-w-0 flex-1 rounded-md border px-2 py-1 text-sm"
        />
      ) : (
        <button
          type="button"
          onClick={() => onSelect(conv.id)}
          onDoubleClick={() => onStartRename(conv)}
          title={t("renameHint")}
          className="min-w-0 flex-1 rounded-md px-2 py-1.5 text-left"
        >
          <div className="flex min-w-0 items-center gap-1.5">
            {conv.pinned && <PinIcon className="size-3 shrink-0 text-primary" aria-label={t("pinned")} />}
            <div className="truncate text-sm">{conv.title || t("untitled")}</div>
            {conv.running && (
              <Badge
                variant="secondary"
                className="gap-1 bg-blue-500/15 px-1 text-[10px] text-blue-600 dark:text-blue-400"
              >
                {t("running")}
              </Badge>
            )}
          </div>
          <div className="flex min-w-0 items-center gap-1 text-[11px] text-muted-foreground">
            <span className="shrink-0">{agentLabel}</span>
            <span className="shrink-0">·</span>
            <span className="shrink-0 tabular-nums">#{conv.id}</span>
          </div>
        </button>
      )}
      <DropdownMenu>
        <DropdownMenuTrigger asChild>
          <Button
            variant="ghost"
            size="icon"
            className="size-7 shrink-0 text-muted-foreground"
            aria-label={t("manage", { title: conv.title || t("untitled") })}
          >
            <MoreHorizontalIcon className="size-4" />
          </Button>
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuItem onSelect={() => onStartRename(conv)}>
            <PencilIcon />
            {t("rename")}
          </DropdownMenuItem>
          <DropdownMenuItem onSelect={() => onTogglePinned(conv)}>
            {conv.pinned ? <PinOffIcon /> : <PinIcon />}
            {conv.pinned ? t("unpin") : t("pin")}
          </DropdownMenuItem>
          <DropdownMenuSeparator />
          <DropdownMenuItem variant="destructive" onSelect={() => onDelete(conv)}>
            <Trash2Icon />
            {t("delete")}
          </DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
    </div>
  );
});

// Composer — the shared bottom input (Enter sends, Shift+Enter newlines).
// While a turn is in flight the send button becomes the stop button.
function Composer({
  value,
  onChange,
  onSend,
  disabled,
  placeholder,
  running,
  onStop,
  stopDisabled,
  stopLabel,
}: {
  value: string;
  onChange: (v: string) => void;
  onSend: () => void;
  disabled: boolean;
  placeholder: string;
  running?: boolean;
  onStop?: () => void;
  stopDisabled?: boolean;
  stopLabel: string;
}) {
  return (
    <div className="flex items-end gap-2 border-t p-3">
      <div className="flex size-8 shrink-0 items-center justify-center rounded-full bg-primary/10">
        <BotIcon className="size-4 text-primary" />
      </div>
      <Textarea
        value={value}
        onChange={(e) => onChange(e.target.value)}
        onKeyDown={(e) => {
          if (e.key === "Enter" && !e.shiftKey) {
            e.preventDefault();
            onSend();
          }
        }}
        rows={1}
        disabled={disabled}
        placeholder={placeholder}
        className="max-h-40 min-h-9 flex-1 resize-none"
      />
      {running ? (
        <Button size="icon" variant="destructive" onClick={onStop} disabled={stopDisabled} title={stopLabel}>
          <Square className="size-4 fill-current" />
        </Button>
      ) : (
        <Button size="icon" onClick={onSend} disabled={disabled || !value.trim()}>
          <ArrowUpIcon />
        </Button>
      )}
    </div>
  );
}

export default function ConversationsPage() {
  const t = useTranslations("chat");

  const [convs, setConvs] = React.useState<Conversation[]>([]);
  const [loaded, setLoaded] = React.useState(false);
  const [loadError, setLoadError] = React.useState<string | null>(null);
  const [selectedId, setSelectedId] = React.useState<number | null>(null);
  const [collapsed, setCollapsed] = React.useState<Set<AgentKey>>(new Set());
  const [renamingId, setRenamingId] = React.useState<number | null>(null);
  const [renameText, setRenameText] = React.useState("");
  const [deleteTarget, setDeleteTarget] = React.useState<Conversation | null>(null);
  const [draftAgent, setDraftAgent] = React.useState<AgentKey>("mainagent");

  const reload = React.useCallback(async () => {
    try {
      const r = await api.conversations();
      setConvs(r.conversations);
      setLoaded(true);
      setLoadError(null);
    } catch (e) {
      setLoadError((e as Error).message);
    }
  }, []);

  // One list poll supplies the running flags for every rail row (a turn may
  // start from another tab); the selected transcript streams over SSE.
  React.useEffect(() => {
    let disposed = false;
    let timer: ReturnType<typeof setTimeout>;
    const poll = async () => {
      await reload();
      if (!disposed) timer = setTimeout(() => void poll(), 4000);
    };
    void poll();
    return () => {
      disposed = true;
      clearTimeout(timer);
    };
  }, [reload]);

  const selected = React.useMemo(() => convs.find((c) => c.id === selectedId) ?? null, [convs, selectedId]);

  const agentLabel = (key: string) => t(`agents.${key}`);

  const pinned = React.useMemo(() => convs.filter((c) => c.pinned), [convs]);
  const groups = React.useMemo(
    () =>
      AGENT_KEYS.map((key) => ({
        key,
        items: convs.filter((c) => !c.pinned && c.agent_key === key),
      })).filter((g) => g.items.length > 0),
    [convs],
  );

  async function createDraft(text: string) {
    try {
      const conv = await api.conversationCreate({ agent_key: draftAgent });
      setConvs((prev) => [conv, ...prev.filter((c) => c.id !== conv.id)]);
      setSelectedId(conv.id);
      await api.conversationMessage(conv.id, text);
      void reload();
    } catch (e) {
      toast.error(`${t("sendFailed")}: ${(e as Error).message}`);
    }
  }

  async function togglePinned(conv: Conversation) {
    try {
      await api.conversationPatch(conv.id, { pinned: !conv.pinned });
      void reload();
    } catch (e) {
      toast.error(`${t("pinFailed")}: ${(e as Error).message}`);
    }
  }

  async function commitRename(id: number, title: string) {
    setRenamingId(null);
    const name = title.trim();
    if (!name) return;
    try {
      await api.conversationPatch(id, { title: name });
      void reload();
    } catch (e) {
      toast.error(`${t("renameFailed")}: ${(e as Error).message}`);
    }
  }

  async function remove(conv: Conversation) {
    try {
      await api.conversationDelete(conv.id);
      setSelectedId((cur) => (cur === conv.id ? null : cur));
      setDeleteTarget(null);
      void reload();
    } catch (e) {
      toast.error(`${t("deleteFailed")}: ${(e as Error).message}`);
    }
  }

  return (
    <div className="grid h-[calc(100vh-7rem)] min-h-[28rem] min-w-0 flex-1 grid-cols-1 grid-rows-[minmax(10rem,14rem)_minmax(0,1fr)] gap-3 lg:grid-cols-[18rem_minmax(0,1fr)] lg:grid-rows-[minmax(0,1fr)]">
      {/* left rail: conversations grouped by agent identity */}
      <div className="flex min-h-0 min-w-0 flex-col overflow-hidden rounded-lg border bg-card">
        <div className="flex flex-col gap-2 border-b p-2">
          <Select value={draftAgent} onValueChange={(v) => setDraftAgent(v as AgentKey)}>
            <SelectTrigger size="sm" className="w-full min-w-0" aria-label={t("pickAgent")}>
              <BotIcon />
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectGroup>
                {AGENT_KEYS.map((key) => (
                  <SelectItem key={key} value={key}>
                    {agentLabel(key)}
                  </SelectItem>
                ))}
              </SelectGroup>
            </SelectContent>
          </Select>
          <p className="text-muted-foreground px-1 text-[11px]">{t("railHint")}</p>
        </div>
        <div data-slot="scroll-area-viewport" className="min-h-0 flex-1 overflow-y-auto p-2">
          {loadError && (
            <p className="text-destructive px-2 py-2 text-xs">
              {t("listFailed")}: {loadError}
            </p>
          )}
          {!loaded && !loadError && (
            <div className="flex flex-col gap-2 p-1">
              {[0, 1, 2].map((i) => (
                <Skeleton key={i} className="h-10 w-full" />
              ))}
            </div>
          )}
          {loaded && convs.length === 0 && (
            <p className="px-2 py-6 text-center text-muted-foreground text-xs">{t("empty")}</p>
          )}

          {pinned.length > 0 && (
            <div className="mb-2 flex flex-col gap-0.5">
              {pinned.map((conv) => (
                <ConversationItem
                  key={conv.id}
                  conv={conv}
                  agentLabel={agentLabel(conv.agent_key)}
                  active={selectedId === conv.id}
                  renaming={renamingId === conv.id}
                  renameText={renamingId === conv.id ? renameText : ""}
                  onSelect={setSelectedId}
                  onStartRename={(c) => {
                    setRenamingId(c.id);
                    setRenameText(c.title);
                  }}
                  onRenameText={setRenameText}
                  onCommitRename={commitRename}
                  onCancelRename={() => setRenamingId(null)}
                  onTogglePinned={togglePinned}
                  onDelete={setDeleteTarget}
                />
              ))}
            </div>
          )}

          {groups.map((group) => {
            const Icon = agentIcon(group.key);
            const isCollapsed = collapsed.has(group.key);
            return (
              <div key={group.key} className="flex flex-col gap-0.5">
                <button
                  type="button"
                  onClick={() =>
                    setCollapsed((cur) => {
                      const next = new Set(cur);
                      if (next.has(group.key)) next.delete(group.key);
                      else next.add(group.key);
                      return next;
                    })
                  }
                  aria-expanded={!isCollapsed}
                  className="flex min-w-0 items-center gap-1.5 rounded-md px-1.5 py-1 text-left font-medium text-[11px] text-muted-foreground hover:bg-accent/50"
                >
                  {isCollapsed ? (
                    <ChevronRightIcon className="size-3 shrink-0" />
                  ) : (
                    <ChevronDownIcon className="size-3 shrink-0" />
                  )}
                  <Icon className="size-3 shrink-0" />
                  <span className="min-w-0 flex-1 truncate">{agentLabel(group.key)}</span>
                  {group.items.some((c) => c.id === selectedId) && (
                    <span className="size-1.5 shrink-0 rounded-full bg-primary" />
                  )}
                  <span className="shrink-0 tabular-nums opacity-60">{group.items.length}</span>
                </button>
                {!isCollapsed &&
                  group.items.map((conv) => (
                    <ConversationItem
                      key={conv.id}
                      conv={conv}
                      agentLabel={agentLabel(conv.agent_key)}
                      active={selectedId === conv.id}
                      renaming={renamingId === conv.id}
                      renameText={renamingId === conv.id ? renameText : ""}
                      onSelect={setSelectedId}
                      onStartRename={(c) => {
                        setRenamingId(c.id);
                        setRenameText(c.title);
                      }}
                      onRenameText={setRenameText}
                      onCommitRename={commitRename}
                      onCancelRename={() => setRenamingId(null)}
                      onTogglePinned={togglePinned}
                      onDelete={setDeleteTarget}
                    />
                  ))}
              </div>
            );
          })}
        </div>
      </div>

      {/* right pane: selected conversation or the empty state */}
      <div className="flex min-h-0 min-w-0 flex-col overflow-hidden rounded-lg border bg-card">
        {selected ? (
          <ConversationView key={selected.id} conv={selected} onChanged={reload} />
        ) : (
          <DraftView agentKey={draftAgent} onAgentChange={setDraftAgent} onStart={createDraft} />
        )}
      </div>

      <AlertDialog open={deleteTarget !== null} onOpenChange={(open) => !open && setDeleteTarget(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>
              {t("deleteConfirmTitle", { title: deleteTarget?.title || t("untitled") })}
            </AlertDialogTitle>
            <AlertDialogDescription>{t("deleteConfirmBody")}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>{t("cancel")}</AlertDialogCancel>
            <AlertDialogAction onClick={() => deleteTarget && void remove(deleteTarget)}>
              {t("delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}

// DraftView — the right pane before any conversation is selected: agent picker
// + composer. The conversation is created lazily on the first send
// (ChatGPT-style), then the parent switches to the real view.
function DraftView({
  agentKey,
  onAgentChange,
  onStart,
}: {
  agentKey: AgentKey;
  onAgentChange: (key: AgentKey) => void;
  onStart: (text: string) => void;
}) {
  const t = useTranslations("chat");
  const [input, setInput] = React.useState("");

  function send() {
    const text = input.trim();
    if (!text) return;
    setInput("");
    onStart(text);
  }

  return (
    <>
      <div className="flex min-h-0 flex-1 flex-col items-center justify-center gap-2 px-4 text-center">
        <div className="flex size-12 items-center justify-center rounded-full bg-primary/10">
          <BotIcon className="size-6 text-primary" />
        </div>
        <div className="font-medium text-sm">{t("startWith", { agent: t(`agents.${agentKey}`) })}</div>
        <p className="max-w-md text-muted-foreground text-xs">{t("emptyHint")}</p>
      </div>
      <Composer
        value={input}
        onChange={setInput}
        onSend={send}
        disabled={false}
        placeholder={t("placeholder")}
        stopLabel={t("stop")}
      />
    </>
  );
}

// ConversationView — one conversation's transcript + composer. Remounted per
// conversation (key=conv.id) so the stream hook resets cleanly on switch.
function ConversationView({ conv, onChanged }: { conv: Conversation; onChanged: () => void }) {
  const t = useTranslations("chat");
  const stream = useConversationStream(conv.id);
  const provider = useConversationDetailProvider(conv.id);
  const [input, setInput] = React.useState("");
  const [sending, setSending] = React.useState(false);
  // Optimistic in-flight: the SSE stream's tail goes quiet only after the
  // turn's result lands, so "running" = the list's flag OR a send we just
  // made (the list poll catches up within 4s).
  const [inFlight, setInFlight] = React.useState(false);
  const viewportRef = React.useRef<HTMLDivElement | null>(null);
  const stickRef = React.useRef(true);

  const running = inFlight || (conv.running ?? false);

  // biome-ignore lint/correctness/useExhaustiveDependencies: re-stick on every transcript append
  React.useEffect(() => {
    const el = viewportRef.current;
    if (el && stickRef.current) el.scrollTop = el.scrollHeight;
  }, [stream.activity]);

  async function send() {
    const text = input.trim();
    if (!text || sending || running) return;
    setSending(true);
    try {
      await api.conversationMessage(conv.id, text);
      setInput("");
      setInFlight(true);
      stickRef.current = true;
    } catch (e) {
      toast.error(`${t("sendFailed")}: ${(e as Error).message}`);
    } finally {
      setSending(false);
    }
  }

  // The turn settles when the stream delivers a result row after our send —
  // cheap and honest (the list poll reconciles the badge anyway).
  React.useEffect(() => {
    if (!inFlight) return;
    const last = stream.activity[stream.activity.length - 1];
    if (last && last.kind === "result") {
      setInFlight(false);
      onChanged();
    }
  }, [inFlight, stream.activity, onChanged]);

  async function stop() {
    try {
      await api.conversationStop(conv.id);
      setInFlight(false);
      onChanged();
    } catch (e) {
      toast.error(`${t("stopFailed")}: ${(e as Error).message}`);
    }
  }

  return (
    <>
      <div className="flex min-w-0 flex-wrap items-center gap-2 border-b px-3 py-2">
        <BotIcon className="size-4 shrink-0 text-muted-foreground" />
        <span className="min-w-0 max-w-48 truncate font-medium text-sm">{conv.title || t("untitled")}</span>
        <code className="hidden rounded bg-muted px-1 font-mono text-muted-foreground text-xs sm:inline">
          {conv.agent_key}
        </code>
        {running && <LiveBadge label={t("live")} />}
        <div className="ml-auto">
          <SideQuestionPanel parent={{ type: "conversation", id: conv.id }} />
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
          <Transcript activity={stream.activity} live={stream.live} />
        ) : stream.error ? (
          <p className="text-destructive p-2 text-xs">
            {t("loadFailed")}: {stream.error}
          </p>
        ) : (
          <div className="flex flex-col gap-2 p-2">
            {[0, 1, 2].map((i) => (
              <Skeleton key={i} className="h-8 w-full" />
            ))}
          </div>
        )}
      </div>

      <Composer
        value={input}
        onChange={setInput}
        onSend={send}
        disabled={running || sending}
        placeholder={running ? t("placeholderRunning") : t("placeholder")}
        running={running}
        onStop={stop}
        stopLabel={t("stop")}
      />
    </>
  );
}
