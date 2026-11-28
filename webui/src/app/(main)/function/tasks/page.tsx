"use client";

import * as React from "react";

import Link from "next/link";

import { ListTodoIcon, PlusIcon, RefreshCwIcon } from "lucide-react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { fmtRel } from "@/components/function/format";
import { StatusBadge } from "@/components/status-badge";
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Skeleton } from "@/components/ui/skeleton";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Textarea } from "@/components/ui/textarea";
import { api } from "@/lib/api";
import type { PackInfo, Task } from "@/lib/types";

// Tasks list — adapted from ARTEX's tasks page (list + create-task sheet +
// per-row lifecycle actions), cut down to the CP3 task model: one pack + goal
// + optional description/workdir; cancel is allowed while running, delete only
// on settled tasks. A 409 concurrency cap from POST /tasks surfaces the
// server's message via a toast.

function CreateTaskDialog({
  open,
  onOpenChange,
  onCreated,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onCreated: (task: Task) => void;
}) {
  const t = useTranslations("tasks");
  const tc = useTranslations("tasks.create");
  const [packs, setPacks] = React.useState<PackInfo[]>([]);
  const [pack, setPack] = React.useState<string>("");
  const [goal, setGoal] = React.useState("");
  const [description, setDescription] = React.useState("");
  const [workdir, setWorkdir] = React.useState("");
  const [submitting, setSubmitting] = React.useState(false);
  const [loadingPacks, setLoadingPacks] = React.useState(false);

  React.useEffect(() => {
    if (!open) return;
    setLoadingPacks(true);
    // ?validate=1 so the select can badge each pack and keep unloadable ones
    // out of the submit path (the server would 422 them anyway).
    api
      .packs(true)
      .then((r) => {
        setPacks(r.packs);
        // `name` (pack.yaml) is the canonical identity POST /api/tasks
        // resolves; a pack that failed to load has no name — fall back to its
        // dir so the entry stays selectable (creating from it 422s honestly).
        setPack((cur) => cur || r.packs.find((p) => p.valid !== false)?.name || r.packs[0]?.name || "");
      })
      .catch((e: unknown) => toast.error((e as Error).message))
      .finally(() => setLoadingPacks(false));
  }, [open]);

  async function submit() {
    if (!pack || submitting) return;
    setSubmitting(true);
    try {
      const task = await api.taskCreate({
        pack,
        goal: goal.trim() || undefined,
        description: description.trim() || undefined,
        workdir: workdir.trim() || undefined,
      });
      toast.success(t("created", { id: task.id }));
      onCreated(task);
      setGoal("");
      setDescription("");
      setWorkdir("");
      onOpenChange(false);
    } catch (e) {
      // 409 at-cap, 404 unknown pack ("unknown pack: …"), 422 pack fails to
      // load — all come back as {"error": "..."} and land here via the http
      // wrapper, so the server's own text is what the toast shows.
      toast.error(`${tc("failed")}: ${(e as Error).message}`);
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{tc("title")}</DialogTitle>
          <DialogDescription>{tc("description")}</DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-4">
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="create-pack">{t("colPack")}</Label>
            <Select value={pack} onValueChange={setPack}>
              <SelectTrigger id="create-pack" className="w-full">
                <SelectValue placeholder={loadingPacks ? "…" : tc("packPlaceholder")} />
              </SelectTrigger>
              <SelectContent>
                {packs.map((p) => (
                  <SelectItem key={p.dir} value={p.name || p.dir} disabled={p.valid === false}>
                    <span className="flex min-w-0 items-center gap-2">
                      <span className="truncate">{p.name || p.dir}</span>
                      {p.version && <span className="text-muted-foreground text-xs">v{p.version}</span>}
                      {p.valid === true && (
                        <span className="text-[10px] text-emerald-600 dark:text-emerald-400">{tc("valid")}</span>
                      )}
                      {p.valid === false && (
                        <span className="text-[10px] text-red-600 dark:text-red-400">{tc("invalid")}</span>
                      )}
                    </span>
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="create-goal">{t("colGoal")}</Label>
            <Textarea
              id="create-goal"
              rows={3}
              value={goal}
              onChange={(e) => setGoal(e.target.value)}
              placeholder={tc("goalPlaceholder")}
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="create-description">
              {t("colDescription")} <span className="text-muted-foreground text-xs">({tc("goalOrDescription")})</span>
            </Label>
            <Textarea
              id="create-description"
              rows={2}
              value={description}
              onChange={(e) => setDescription(e.target.value)}
              placeholder={tc("descriptionPlaceholder")}
            />
          </div>
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="create-workdir">
              {tc("workdir")} <span className="text-muted-foreground text-xs">({tc("optional")})</span>
            </Label>
            <Input
              id="create-workdir"
              value={workdir}
              onChange={(e) => setWorkdir(e.target.value)}
              placeholder={tc("workdirPlaceholder")}
            />
          </div>
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)} disabled={submitting}>
            {tc("cancel")}
          </Button>
          <Button onClick={() => void submit()} disabled={submitting || !pack || (!goal.trim() && !description.trim())}>
            {submitting ? tc("submitting") : tc("submit")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

function DeleteTaskDialog({ task, onDeleted }: { task: Task; onDeleted: (id: number) => void }) {
  const t = useTranslations("tasks");
  const [pending, setPending] = React.useState(false);
  async function remove() {
    setPending(true);
    try {
      await api.taskDelete(task.id);
      toast.success(t("deleted", { id: task.id }));
      onDeleted(task.id);
    } catch (e) {
      toast.error(`${t("deleteFailed")}: ${(e as Error).message}`);
    } finally {
      setPending(false);
    }
  }
  return (
    <AlertDialog>
      <AlertDialogTrigger asChild>
        <Button size="sm" variant="ghost" className="text-muted-foreground hover:text-destructive" disabled={pending}>
          {t("delete")}
        </Button>
      </AlertDialogTrigger>
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{t("deleteConfirmTitle", { id: task.id })}</AlertDialogTitle>
          <AlertDialogDescription>{t("deleteConfirmBody")}</AlertDialogDescription>
        </AlertDialogHeader>
        <AlertDialogFooter>
          <AlertDialogCancel>{t("cancel")}</AlertDialogCancel>
          <AlertDialogAction onClick={() => void remove()}>{t("delete")}</AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  );
}

function CancelButton({ task, onCanceled }: { task: Task; onCanceled: (id: number) => void }) {
  const t = useTranslations("tasks");
  const [pending, setPending] = React.useState(false);
  async function cancel() {
    setPending(true);
    try {
      await api.taskCancel(task.id);
      toast.success(t("canceling", { id: task.id }));
      onCanceled(task.id);
    } catch (e) {
      toast.error(`${t("cancelFailed")}: ${(e as Error).message}`);
    } finally {
      setPending(false);
    }
  }
  return (
    <Button size="sm" variant="ghost" onClick={() => void cancel()} disabled={pending}>
      {pending ? t("cancelingShort") : t("cancel")}
    </Button>
  );
}

export default function TasksPage() {
  const t = useTranslations("tasks");
  const [tasks, setTasks] = React.useState<Task[] | null>(null);
  const [error, setError] = React.useState<string | null>(null);
  const [createOpen, setCreateOpen] = React.useState(false);

  const load = React.useCallback(async () => {
    try {
      const r = await api.tasks({ limit: 100 });
      setTasks(r.tasks);
      setError(null);
    } catch (e) {
      setError((e as Error).message);
    }
  }, []);

  React.useEffect(() => {
    void load();
    const timer = setInterval(() => void load(), 5000);
    return () => clearInterval(timer);
  }, [load]);

  // List body: loading skeletons → empty state → the task table (kept as
  // statements rather than nested ternaries).
  let listBody: React.ReactNode;
  if (tasks === null) {
    listBody = (
      <div className="flex flex-col gap-2 p-4">
        {[0, 1, 2].map((i) => (
          <Skeleton key={i} className="h-10 w-full" />
        ))}
      </div>
    );
  } else if (tasks.length === 0) {
    listBody = (
      <div className="flex flex-col items-center gap-2 p-10 text-center">
        <ListTodoIcon className="size-8 text-muted-foreground/50" />
        <p className="text-muted-foreground text-sm">{t("empty")}</p>
        <Button variant="outline" size="sm" onClick={() => setCreateOpen(true)}>
          <PlusIcon />
          {t("create")}
        </Button>
      </div>
    );
  } else {
    listBody = (
      <ScrollArea className="max-w-full">
        <Table className="min-w-[52rem]">
          <TableHeader>
            <TableRow>
              <TableHead className="w-16">#</TableHead>
              <TableHead className="w-28">{t("colPack")}</TableHead>
              <TableHead>{t("colGoal")}</TableHead>
              <TableHead className="w-28">{t("colStatus")}</TableHead>
              <TableHead className="w-40">{t("colResult")}</TableHead>
              <TableHead className="w-24">{t("colCreated")}</TableHead>
              <TableHead className="w-44 text-right">{t("colActions")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {tasks.map((task) => (
              <TableRow key={task.id}>
                <TableCell className="font-mono tabular-nums">
                  <Link href={`/function/tasks/detail?id=${task.id}`} className="hover:underline">
                    {task.id}
                  </Link>
                </TableCell>
                <TableCell>
                  <code className="rounded bg-muted px-1.5 py-0.5 font-mono text-xs">{task.pack}</code>
                </TableCell>
                <TableCell className="max-w-md">
                  <Link
                    href={`/function/tasks/detail?id=${task.id}`}
                    className="block truncate hover:underline"
                    title={task.goal || task.description}
                  >
                    {task.goal || task.description || "—"}
                  </Link>
                </TableCell>
                <TableCell>
                  <StatusBadge domain="task" value={task.status} dot />
                </TableCell>
                <TableCell className="text-muted-foreground text-xs">
                  {task.result ? (
                    <span className="flex flex-wrap items-center gap-1.5">
                      {/* labeled/toned for every TerminalReason (see status.ts reason) */}
                      <StatusBadge domain="reason" value={task.result.reason} className="px-1.5 py-0 text-[10px]" />
                      {task.result.goals_met}/{task.result.goals_total} · {t("colFindings")} {task.result.findings}
                    </span>
                  ) : (
                    "—"
                  )}
                </TableCell>
                <TableCell className="text-muted-foreground text-xs tabular-nums">{fmtRel(task.created_at)}</TableCell>
                <TableCell className="text-right">
                  <div className="flex items-center justify-end gap-1">
                    <Button asChild size="sm" variant="ghost">
                      <Link href={`/function/tasks/detail?id=${task.id}`}>{t("open")}</Link>
                    </Button>
                    {task.running && <CancelButton task={task} onCanceled={() => void load()} />}
                    {!task.running && <DeleteTaskDialog task={task} onDeleted={() => void load()} />}
                  </div>
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </ScrollArea>
    );
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div>
          <h1 className="font-semibold text-lg tracking-tight">{t("title")}</h1>
          <p className="text-muted-foreground text-xs">{t("subtitle")}</p>
        </div>
        <div className="flex items-center gap-2">
          <Button variant="outline" size="sm" onClick={() => void load()}>
            <RefreshCwIcon />
            {t("refresh")}
          </Button>
          <Button size="sm" onClick={() => setCreateOpen(true)}>
            <PlusIcon />
            {t("create")}
          </Button>
        </div>
      </div>

      {error && (
        <Card className="border-destructive/40">
          <CardHeader>
            <CardTitle className="text-destructive text-sm">{t("loadFailed")}</CardTitle>
          </CardHeader>
          <CardContent className="text-muted-foreground text-xs">{error}</CardContent>
        </Card>
      )}

      <Card className="overflow-hidden p-0">{listBody}</Card>

      <CreateTaskDialog open={createOpen} onOpenChange={setCreateOpen} onCreated={() => void load()} />
    </div>
  );
}
