"use client";

import * as React from "react";

import Link from "next/link";
import { useSearchParams } from "next/navigation";

import { ArrowLeftIcon } from "lucide-react";
import { useTranslations } from "next-intl";

import { StatusBadge } from "@/components/status-badge";
import { Button } from "@/components/ui/button";
import { Separator } from "@/components/ui/separator";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { api } from "@/lib/api";
import type { Approval, Task } from "@/lib/types";

import { ActivityTab } from "./_tabs/activity-tab";
import { ApprovalsTab } from "./_tabs/approvals-tab";
import { EntitiesTab } from "./_tabs/entities-tab";
import { FindingsTab } from "./_tabs/findings-tab";
import { GraphTab } from "./_tabs/graph-tab";
import { OverviewTab } from "./_tabs/overview-tab";
import { SessionsTab } from "./_tabs/sessions-tab";

// Task detail — adapted from ARTEX's tabbed full-bleed detail page, cut to the
// CP3 surface: Overview / Activity (live SSE transcript) / Graph / Findings /
// Entities / Approvals. NOTE on full-bleed: ARTEX collapses the shell header
// via a layout-level flag; the (main) layout here is owned by another agent
// and has no such hook yet, so the detail page renders inside the standard
// shell — the sticky tab header still pins to the viewport top. Wiring an
// isFullBleed-style flag into the shell is a follow-up for the layout owner.

const TAB_KEYS = ["overview", "activity", "sessions", "graph", "findings", "entities", "approvals"] as const;
type TabKey = (typeof TAB_KEYS)[number];

function TaskDetailInner() {
  const t = useTranslations("tasks.detail");
  const searchParams = useSearchParams();
  const idParam = searchParams.get("id") ?? "";
  const id = Number(idParam);
  const [task, setTask] = React.useState<Task | null>(null);
  const [loaded, setLoaded] = React.useState(false);
  // Deep-linkable tab: ?tab=sessions (etc.) opens that tab directly —
  // unknown values fall back to overview.
  const tabParam = searchParams.get("tab") as TabKey | null;
  const [tab, setTab] = React.useState<TabKey>(tabParam && TAB_KEYS.includes(tabParam) ? tabParam : "overview");
  const [pendingCount, setPendingCount] = React.useState(0);

  const valid = Number.isInteger(id) && idParam !== "" && id > 0;

  React.useEffect(() => {
    if (!valid) {
      setLoaded(true);
      return;
    }
    let alive = true;
    const load = () =>
      api
        .task(id)
        .then((taskRow) => {
          if (alive) setTask(taskRow);
        })
        .catch(() => {
          // Keep the last rendered state on a transient poll failure.
        })
        .finally(() => {
          if (alive) setLoaded(true);
        });
    void load();
    const timer = setInterval(load, 5000);
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, [valid, id]);

  // Pending approvals badge for THIS task (best-effort poll, like ARTEX's
  // intercept tab counter).
  React.useEffect(() => {
    if (!valid) return;
    let alive = true;
    const load = () =>
      api
        .approvalsPending()
        .then((r: { approvals: Approval[] }) => {
          if (alive) setPendingCount(r.approvals.filter((a) => a.task_id === id).length);
        })
        .catch(() => {
          // badge count is best-effort; next poll retries
        });
    void load();
    const timer = setInterval(load, 5000);
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, [valid, id]);

  if (!valid || (!task && loaded)) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-3 p-10 text-center">
        <p className="text-muted-foreground">{t("notFound", { id: idParam })}</p>
        <Button asChild variant="outline">
          <Link href="/function/tasks">
            <ArrowLeftIcon />
            {t("back")}
          </Link>
        </Button>
      </div>
    );
  }

  if (!task) {
    return <div className="p-10 text-center text-muted-foreground text-sm">{t("loading")}</div>;
  }

  return (
    <Tabs value={tab} onValueChange={(v) => setTab(v as TabKey)} className="flex flex-col gap-0">
      <header className="sticky top-0 z-10 flex flex-col gap-2 border-b bg-background/95 px-4 py-2.5 backdrop-blur lg:px-6">
        <div className="flex items-center gap-2">
          <Button asChild variant="ghost" size="icon" className="size-7">
            <Link href="/function/tasks">
              <ArrowLeftIcon />
            </Link>
          </Button>
          <h1 className="min-w-0 flex-1 truncate font-semibold text-sm" title={task.goal || task.description}>
            {task.goal || task.description || `#${task.id}`}
          </h1>
          <code className="hidden rounded bg-muted px-1.5 py-0.5 font-mono text-muted-foreground text-xs sm:inline">
            #{task.id}
          </code>
          <Separator orientation="vertical" className="mx-1 hidden h-4 sm:block" />
          <code className="hidden rounded bg-muted px-1.5 py-0.5 font-mono text-muted-foreground text-xs sm:inline">
            {task.pack}
          </code>
          <StatusBadge domain="task" value={task.status} dot />
        </div>
        {task.description && task.goal && (
          <p className="truncate text-muted-foreground text-xs" title={task.description}>
            {task.description}
          </p>
        )}
        <div className="no-scrollbar min-w-0 overflow-x-auto">
          <TabsList className="min-w-max">
            {TAB_KEYS.map((key) => (
              <TabsTrigger key={key} value={key}>
                {t(`tabs.${key}`)}
                {key === "approvals" && pendingCount > 0 && (
                  <span className="ml-1.5 inline-flex h-4 min-w-[16px] items-center justify-center rounded-full bg-amber-500 px-1 font-semibold text-[10px] text-white leading-none">
                    {pendingCount > 99 ? "99+" : pendingCount}
                  </span>
                )}
              </TabsTrigger>
            ))}
          </TabsList>
        </div>
      </header>

      <div className="flex-1 p-4 lg:p-6">
        <TabsContent value="overview" className="mt-0">
          <OverviewTab taskId={id} />
        </TabsContent>
        <TabsContent value="activity" className="mt-0">
          <ActivityTab taskId={id} />
        </TabsContent>
        <TabsContent value="sessions" className="mt-0">
          <SessionsTab taskId={id} />
        </TabsContent>
        <TabsContent value="graph" className="mt-0">
          <GraphTab taskId={id} running={task.running} />
        </TabsContent>
        <TabsContent value="findings" className="mt-0">
          <FindingsTab taskId={id} />
        </TabsContent>
        <TabsContent value="entities" className="mt-0">
          <EntitiesTab taskId={id} />
        </TabsContent>
        <TabsContent value="approvals" className="mt-0">
          <ApprovalsTab taskId={id} />
        </TabsContent>
      </div>
    </Tabs>
  );
}

// useSearchParams must sit under a Suspense boundary for static export.
export default function TaskDetailPage() {
  return (
    <React.Suspense fallback={null}>
      <TaskDetailInner />
    </React.Suspense>
  );
}
