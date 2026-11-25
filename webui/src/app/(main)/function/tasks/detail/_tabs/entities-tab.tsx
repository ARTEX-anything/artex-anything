"use client";

import * as React from "react";

import { BoxesIcon, ChevronDownIcon, ChevronRightIcon } from "lucide-react";
import { useTranslations } from "next-intl";

import { PayloadView } from "@/components/function/payload-view";
import { Badge } from "@/components/ui/badge";
import { Card, CardContent } from "@/components/ui/card";
import { api } from "@/lib/api";
import type { Entity } from "@/lib/types";

// Entities tab — GET /tasks/:id/entities, grouped by type. Entity payloads
// are pack-defined JSON, so the columns beyond id/type are generic: the keys
// observed across the group's payloads (primitives only) become columns and
// the full payload renders as an expandable key/value block.
export function EntitiesTab({ taskId }: { taskId: number }) {
  const t = useTranslations("entities");
  const [entities, setEntities] = React.useState<Entity[] | null>(null);
  const [error, setError] = React.useState<string | null>(null);
  const [expanded, setExpanded] = React.useState<string | null>(null);

  React.useEffect(() => {
    let alive = true;
    api
      .taskEntities(taskId)
      .then((r) => {
        if (alive) setEntities(r.entities);
      })
      .catch((e: unknown) => {
        if (alive) setError((e as Error).message);
      });
    return () => {
      alive = false;
    };
  }, [taskId]);

  const groups = React.useMemo(() => {
    const m = new Map<string, Entity[]>();
    for (const e of entities ?? []) {
      const list = m.get(e.type) ?? [];
      list.push(e);
      m.set(e.type, list);
    }
    return [...m.entries()].sort(([a], [b]) => a.localeCompare(b));
  }, [entities]);

  // Primitive payload keys seen within one type group — the generic columns.
  function primitiveKeys(list: Entity[]): string[] {
    const keys = new Set<string>();
    for (const e of list) {
      const p = e.payload;
      if (p && typeof p === "object" && !Array.isArray(p)) {
        for (const [k, v] of Object.entries(p as Record<string, unknown>)) {
          if (typeof v === "string" || typeof v === "number" || typeof v === "boolean") keys.add(k);
        }
      }
    }
    return [...keys].slice(0, 4);
  }

  function cellValue(e: Entity, key: string): string {
    const p = e.payload;
    if (p && typeof p === "object" && !Array.isArray(p)) {
      const v = (p as Record<string, unknown>)[key];
      if (v == null) return "—";
      return String(v);
    }
    return "—";
  }

  return (
    <div className="flex flex-col gap-4">
      {error && <Card className="border-destructive/40 p-4 text-destructive text-xs">{error}</Card>}
      {entities === null && !error && <p className="text-muted-foreground text-sm">{t("loading")}</p>}
      {entities !== null && groups.length === 0 && (
        <div className="flex flex-col items-center gap-2 p-10 text-center">
          <BoxesIcon className="size-8 text-muted-foreground/50" />
          <p className="text-muted-foreground text-sm">{t("empty")}</p>
        </div>
      )}
      {groups.map(([type, list]) => {
        const cols = primitiveKeys(list);
        return (
          <Card key={type} className="overflow-hidden p-0">
            <div className="flex items-center gap-2 border-b px-4 py-2.5">
              <span className="font-semibold text-sm capitalize">{type}</span>
              <Badge variant="outline" className="tabular-nums">
                {t("count", { count: list.length })}
              </Badge>
            </div>
            <CardContent className="p-0">
              <table className="w-full border-collapse text-xs">
                <thead>
                  <tr className="border-b">
                    <th className="px-4 py-2 text-left font-semibold text-muted-foreground uppercase tracking-widest">
                      id
                    </th>
                    {cols.map((c) => (
                      <th
                        key={c}
                        className="px-4 py-2 text-left font-semibold text-muted-foreground uppercase tracking-widest"
                      >
                        {c}
                      </th>
                    ))}
                    <th className="w-10" />
                  </tr>
                </thead>
                <tbody>
                  {list.map((e) => {
                    const open = expanded === e.id;
                    return (
                      <React.Fragment key={e.id}>
                        <tr
                          className="cursor-pointer border-b transition-colors last:border-0 hover:bg-muted/30"
                          onClick={() => setExpanded(open ? null : e.id)}
                        >
                          <td className="max-w-[16rem] truncate px-4 py-2 font-mono" title={e.id}>
                            {e.id}
                          </td>
                          {cols.map((c) => (
                            <td key={c} className="max-w-[16rem] truncate px-4 py-2" title={cellValue(e, c)}>
                              {cellValue(e, c)}
                            </td>
                          ))}
                          <td className="px-2 py-2 text-muted-foreground">
                            {open ? (
                              <ChevronDownIcon className="size-3.5" />
                            ) : (
                              <ChevronRightIcon className="size-3.5" />
                            )}
                          </td>
                        </tr>
                        {open && (
                          <tr className="hover:bg-transparent">
                            <td colSpan={cols.length + 2} className="bg-muted/30 p-3">
                              <PayloadView payload={e.payload} />
                            </td>
                          </tr>
                        )}
                      </React.Fragment>
                    );
                  })}
                </tbody>
              </table>
            </CardContent>
          </Card>
        );
      })}
    </div>
  );
}
