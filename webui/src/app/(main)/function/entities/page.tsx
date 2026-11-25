"use client";

import * as React from "react";

import { BoxesIcon } from "lucide-react";
import { useTranslations } from "next-intl";

import { PayloadView } from "@/components/function/payload-view";
import { TaskSelect, useTaskList } from "@/components/function/task-select";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { Entity } from "@/lib/types";

// Entities — the selected task's entity scope (GET /tasks/:id/entities),
// grouped by type with generic payload key/value rows. Same rendering as the
// task-detail entities tab, as a standalone page with a task picker.
export default function EntitiesPage() {
  const t = useTranslations("entities");
  const { tasks } = useTaskList();
  const [selected, setSelected] = React.useState<number | null>(null);
  const [entities, setEntities] = React.useState<Entity[] | null>(null);
  const [error, setError] = React.useState<string | null>(null);

  React.useEffect(() => {
    setSelected((cur) => cur ?? tasks[0]?.id ?? null);
  }, [tasks]);

  React.useEffect(() => {
    if (selected == null) return;
    let alive = true;
    setEntities(null);
    api
      .taskEntities(selected)
      .then((r) => {
        if (alive) setEntities(r.entities);
      })
      .catch((e: unknown) => {
        if (alive) setError((e as Error).message);
      });
    return () => {
      alive = false;
    };
  }, [selected]);

  const groups = React.useMemo(() => {
    const m = new Map<string, Entity[]>();
    for (const e of entities ?? []) {
      const list = m.get(e.type) ?? [];
      list.push(e);
      m.set(e.type, list);
    }
    return [...m.entries()].sort(([a], [b]) => a.localeCompare(b));
  }, [entities]);

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center gap-2">
        <div>
          <h1 className="font-semibold text-lg tracking-tight">{t("title")}</h1>
          <p className="text-muted-foreground text-xs">{t("subtitle")}</p>
        </div>
        <TaskSelect tasks={tasks} value={selected} onChange={setSelected} className="ml-auto w-full sm:w-96" />
      </div>

      {error && <Card className="border-destructive/40 p-4 text-destructive text-xs">{error}</Card>}
      {entities === null && !error && <p className="text-muted-foreground text-sm">{t("loading")}</p>}
      {entities !== null && groups.length === 0 && (
        <div className="flex flex-col items-center gap-2 p-10 text-center">
          <BoxesIcon className="size-8 text-muted-foreground/50" />
          <p className="text-muted-foreground text-sm">{t("empty")}</p>
        </div>
      )}

      {groups.map(([type, list]) => (
        <Card key={type} className="overflow-hidden p-0">
          <div className="flex items-center gap-2 border-b px-4 py-2.5">
            <span className="font-semibold text-sm capitalize">{type}</span>
            <Badge variant="outline" className="tabular-nums">
              {t("count", { count: list.length })}
            </Badge>
          </div>
          <CardContent className="flex flex-col divide-y">
            {list.map((e) => (
              <div key={e.id} className="flex flex-col gap-1.5 px-4 py-3">
                <code className="text-muted-foreground text-xs" title={e.id}>
                  {e.id}
                </code>
                <PayloadView payload={e.payload} />
              </div>
            ))}
          </CardContent>
        </Card>
      ))}
    </div>
  );
}
