"use client";

import * as React from "react";

import { RefreshCw } from "lucide-react";
import { useTranslations } from "next-intl";

import { StatusBadge } from "@/components/status-badge";
import { Transcript } from "@/components/transcript";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Skeleton } from "@/components/ui/skeleton";
import { useActivityStream } from "@/hooks/use-activity-stream";
import { api } from "@/lib/api";
import type { Health, Task } from "@/lib/types";

// Placeholder dashboard — proves client + api + SSE hook + transcript
// end-to-end against the real server (or ?mock=1). C2 replaces this page.
export default function DashboardPage() {
  const t = useTranslations("dashboard");
  const tc = useTranslations("common");
  const [health, setHealth] = React.useState<Health | null>(null);
  const [tasks, setTasks] = React.useState<Task[] | null>(null);
  const [error, setError] = React.useState<string | null>(null);

  const load = React.useCallback(async () => {
    setError(null);
    try {
      const [h, ts] = await Promise.all([api.health(), api.tasks({ limit: 10 })]);
      setHealth(h);
      setTasks(ts.tasks);
    } catch (e) {
      setError((e as Error).message);
    }
  }, []);

  React.useEffect(() => {
    void load();
  }, [load]);

  // Newest task (list is newest-first) drives the live transcript.
  const newest = tasks?.[0];
  const stream = useActivityStream(newest ? newest.id : null, { detail: true });

  let recentBody: React.ReactNode;
  if (!tasks) {
    recentBody = (
      <div className="flex flex-col gap-2">
        <Skeleton className="h-5 w-full" />
        <Skeleton className="h-5 w-3/4" />
      </div>
    );
  } else if (tasks.length === 0) {
    recentBody = <p className="text-muted-foreground text-sm">{t("noTasks")}</p>;
  } else {
    recentBody = (
      <ul className="flex flex-col gap-2">
        {tasks.map((task) => (
          <li key={task.id} className="flex items-center gap-3 text-sm">
            <span className="font-mono text-muted-foreground">#{task.id}</span>
            <span className="min-w-0 flex-1 truncate">{task.goal || task.description}</span>
            <Badge variant="outline" className="shrink-0">
              {task.pack}
            </Badge>
            {task.running && <StatusBadge domain="intent" value="running" dot className="shrink-0" />}
          </li>
        ))}
      </ul>
    );
  }

  let transcriptBody: React.ReactNode;
  if (stream.error) {
    transcriptBody = <p className="text-destructive text-sm">{stream.error}</p>;
  } else if (!stream.loaded) {
    transcriptBody = (
      <div className="flex flex-col gap-2">
        <Skeleton className="h-5 w-full" />
        <Skeleton className="h-5 w-2/3" />
      </div>
    );
  } else {
    transcriptBody = <Transcript activity={stream.activity} live={stream.live} taskId={newest?.id} />;
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="flex items-center justify-between">
        <div>
          <h1 className="font-semibold text-lg">{t("title")}</h1>
          <p className="text-muted-foreground text-sm">{t("subtitle")}</p>
        </div>
        <Button variant="outline" size="sm" onClick={() => void load()}>
          <RefreshCw />
          {tc("refresh")}
        </Button>
      </div>

      {error && (
        <Card className="border-destructive/40">
          <CardHeader>
            <CardTitle className="text-destructive text-sm">{tc("error")}</CardTitle>
          </CardHeader>
          <CardContent className="text-sm">
            {error}
            <span className="ml-2 text-muted-foreground">({t("healthDown")})</span>
          </CardContent>
        </Card>
      )}

      <div className="flex flex-wrap items-center gap-3 text-sm">
        <span className="text-muted-foreground">{t("health")}:</span>
        {health ? (
          <>
            <Badge variant="outline">{t("healthOk")}</Badge>
            <span className="text-muted-foreground">
              {t("version")}: <code className="font-mono">{health.version}</code>
            </span>
          </>
        ) : (
          <Skeleton className="h-5 w-40" />
        )}
      </div>

      <Card>
        <CardHeader>
          <CardTitle className="text-sm">{t("recentTasks")}</CardTitle>
        </CardHeader>
        <CardContent>{recentBody}</CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-sm">
            {newest ? t("newestTaskTranscript") : t("recentTasks")}
            {stream.live && <Badge variant="outline">{tc("live")}</Badge>}
          </CardTitle>
        </CardHeader>
        <CardContent>
          <ScrollArea className="h-96">{transcriptBody}</ScrollArea>
        </CardContent>
      </Card>
    </div>
  );
}
