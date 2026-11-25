"use client";

import * as React from "react";

import { useTranslations } from "next-intl";

import { StatusBadge } from "@/components/status-badge";
import { Select, SelectContent, SelectGroup, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { api } from "@/lib/api";

// TaskSelect is the shared "pick a task" control used by the chat / findings /
// entities / llm-records pages: it loads the task list once, defaults to the
// newest task (the server returns newest-first) and reports the numeric id.
export function useTaskList(): { tasks: Awaited<ReturnType<typeof api.tasks>>["tasks"]; error: string | null } {
  const [tasks, setTasks] = React.useState<Awaited<ReturnType<typeof api.tasks>>["tasks"]>([]);
  const [error, setError] = React.useState<string | null>(null);
  React.useEffect(() => {
    let alive = true;
    api
      .tasks()
      .then((r) => {
        if (alive) setTasks(r.tasks);
      })
      .catch((e: unknown) => {
        if (alive) setError((e as Error).message);
      });
    return () => {
      alive = false;
    };
  }, []);
  return { tasks, error };
}

export function TaskSelect({
  tasks,
  value,
  onChange,
  className,
}: {
  tasks: ReturnType<typeof useTaskList>["tasks"];
  value: number | null;
  onChange: (id: number) => void;
  className?: string;
}) {
  const t = useTranslations("tasks");
  return (
    <Select value={value != null ? String(value) : undefined} onValueChange={(v) => onChange(Number(v))}>
      <SelectTrigger className={className}>
        <SelectValue placeholder={t("selectTask")} />
      </SelectTrigger>
      <SelectContent>
        <SelectGroup>
          {tasks.map((task) => (
            <SelectItem key={task.id} value={String(task.id)}>
              <span className="flex min-w-0 items-center gap-2">
                <StatusBadge domain="task" value={task.status} className="shrink-0 px-1.5 py-0 text-[10px]" />
                <span className="truncate">
                  #{task.id} · {task.goal || task.description || task.pack}
                </span>
              </span>
            </SelectItem>
          ))}
        </SelectGroup>
      </SelectContent>
    </Select>
  );
}
