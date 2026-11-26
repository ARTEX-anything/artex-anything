"use client";

import * as React from "react";

import { Activity, Pencil, Plus, RefreshCw, Trash2, Wrench } from "lucide-react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { fmtRel, fmtTime } from "@/components/function/format";
import { SystemPageHeader } from "@/components/system-page-header";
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
import { Sheet, SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { api } from "@/lib/api";
import type { MCPHealthCheck, MCPServer, MCPTool, MCPUserServer } from "@/lib/types";

import { ServerDialog } from "./server-dialog";

// MCP registry: a read-side view over every pack's mcp.json, merged with the
// pack's on-disk tools cache (GET /api/mcp), plus user-level declarations
// (source "user") which are editable via PUT/DELETE /api/mcp/user/{name}.
// The registry never connects on read — Refresh (POST …/refresh) and Health
// (GET …/health) are the only on-demand connects; Tools reads the cache via
// GET /api/mcp/tools (pack-scoped routes, so user rows get Edit/Delete only).
// Page structure (server table + right Sheet for the tools list + spin-on-busy
// refresh buttons) is adapted from ARTEX's system/mcp page — see
// webui/PROVENANCE.md; the data layer is this repo's CP3 contract.

const keyOf = (s: Pick<MCPServer, "pack" | "name" | "source">) => `${s.pack ?? s.source ?? "?"}/${s.name}`;

// The refresh/health/tools routes are pack-scoped; the UI only invokes them on
// pack rows (user rows get Edit/Delete instead), so the fallback never fires.
const packOf = (s: MCPServer): string => s.pack ?? "";

const okBadge = "w-fit border-emerald-500/50 text-emerald-600 dark:text-emerald-400";
const failBadge = "w-fit border-destructive/50 text-destructive";

// Spin-capable icon wrappers (lucide has no spin prop — compose it).
function RefreshCwIcon({ spin }: { spin?: boolean }) {
  return <RefreshCw className={spin ? "animate-spin" : undefined} />;
}

function ActivityIcon({ spin }: { spin?: boolean }) {
  return <Activity className={spin ? "animate-spin" : undefined} />;
}

// Last probe result for a row: the fresher explicit Health probe wins over the
// registry's cached last_health.
function HealthCell({ s, probe }: { s: MCPServer; probe?: MCPHealthCheck }) {
  const t = useTranslations("system.mcp");
  const info = probe ? { ok: probe.ok, checked_at: probe.checked_at, error: probe.error } : s.last_health;
  if (!info) {
    return <span className="text-muted-foreground text-xs">{t("healthNever")}</span>;
  }
  return (
    <div className="flex flex-col gap-0.5">
      <Badge variant="outline" className={info.ok ? okBadge : failBadge} title={info.ok ? undefined : info.error}>
        {info.ok ? t("healthOk") : t("healthFail")}
        {probe && <span className="font-normal">· {t("latency", { ms: probe.latency_ms })}</span>}
      </Badge>
      {!info.ok && info.error && <span className="max-w-52 truncate text-muted-foreground text-xs">{info.error}</span>}
      {info.checked_at && <span className="text-muted-foreground text-xs">{fmtTime(info.checked_at)}</span>}
    </div>
  );
}

interface ToolsSheetProps {
  server: MCPServer;
  tools: MCPTool[] | null;
  updatedAt: string;
  refreshing: boolean;
  onRefresh: (s: MCPServer) => Promise<void>;
  onClose: () => void;
}

// Cached tool list for one server (GET /api/mcp/tools). Empty means the pack
// has no cache mirror yet — point the operator at Refresh.
function ToolsSheet({ server, tools, updatedAt, refreshing, onRefresh, onClose }: ToolsSheetProps) {
  const t = useTranslations("system.mcp");
  const description = updatedAt
    ? `${t("cachedAt", { time: fmtTime(updatedAt) })} · ${server.transport}`
    : server.transport;

  let body: React.ReactNode;
  if (tools === null) {
    body = <p className="py-6 text-muted-foreground text-sm">{t("toolsLoading")}</p>;
  } else if (tools.length === 0) {
    body = (
      <div className="flex flex-col gap-2 py-6 text-muted-foreground text-sm">
        <p>{t("toolsEmpty")}</p>
        <p className="text-muted-foreground/80 text-xs">{t("toolsEmptyHint")}</p>
      </div>
    );
  } else {
    body = (
      <div className="flex flex-col divide-y">
        {tools.map((tool) => (
          <div key={tool.name} className="py-2.5">
            <code className="font-mono text-sm">{tool.name}</code>
            {tool.description && (
              <p className="mt-0.5 text-muted-foreground text-xs leading-relaxed">{tool.description}</p>
            )}
          </div>
        ))}
      </div>
    );
  }

  return (
    <Sheet open onOpenChange={(open) => !open && onClose()}>
      <SheetContent side="right" className="w-full data-[side=right]:sm:max-w-lg">
        <SheetHeader>
          <SheetTitle>{t("toolsTitle", { name: server.name })}</SheetTitle>
          <SheetDescription>{description}</SheetDescription>
        </SheetHeader>
        <div className="flex min-h-0 flex-1 flex-col overflow-y-auto px-4 pb-6">
          <div className="flex items-center justify-between py-2">
            <span className="text-muted-foreground text-sm">
              {tools ? t("toolsCount", { count: tools.length }) : ""}
            </span>
            <Button size="sm" variant="outline" disabled={refreshing} onClick={() => void onRefresh(server)}>
              <RefreshCwIcon spin={refreshing} />
              {t("refresh")}
            </Button>
          </div>
          {body}
        </div>
      </SheetContent>
    </Sheet>
  );
}

export default function SystemMCPPage() {
  const tn = useTranslations("nav");
  const tc = useTranslations("common");
  const t = useTranslations("system.mcp");
  const [servers, setServers] = React.useState<MCPServer[] | null>(null);
  const [error, setError] = React.useState<string | null>(null);
  const [refreshing, setRefreshing] = React.useState<string | null>(null);
  const [probing, setProbing] = React.useState<string | null>(null);
  // Freshest per-row health probe result (registry last_health is the fallback).
  const [health, setHealth] = React.useState<Record<string, MCPHealthCheck>>({});
  const [toolsFor, setToolsFor] = React.useState<MCPServer | null>(null);
  const [tools, setTools] = React.useState<MCPTool[] | null>(null);
  const [toolsUpdatedAt, setToolsUpdatedAt] = React.useState("");
  // Add/Edit dialog state: editing === null means "add".
  const [dialogOpen, setDialogOpen] = React.useState(false);
  const [editing, setEditing] = React.useState<MCPUserServer | null>(null);
  // Row pending deletion (confirm dialog), plus the in-flight flag.
  const [deleting, setDeleting] = React.useState<MCPServer | null>(null);
  const [deletingBusy, setDeletingBusy] = React.useState(false);

  const load = React.useCallback(() => {
    api
      .mcpRegistry()
      .then((r) => {
        setServers(r.servers);
        setError(null);
      })
      .catch((e: unknown) => setError((e as Error).message));
  }, []);

  React.useEffect(() => {
    load();
  }, [load]);

  async function onRefresh(s: MCPServer) {
    setRefreshing(keyOf(s));
    try {
      const r = await api.mcpRefresh(packOf(s), s.name);
      toast.success(t("refreshOk", { count: r.count }));
      load();
    } catch (e) {
      toast.error(`${t("refreshFail")}: ${(e as Error).message}`);
    } finally {
      setRefreshing(null);
    }
  }

  async function onHealth(s: MCPServer) {
    setProbing(keyOf(s));
    try {
      const r = await api.mcpHealth(packOf(s), s.name);
      setHealth((h) => ({ ...h, [keyOf(s)]: r }));
    } catch (e) {
      toast.error(`${t("healthFail")}: ${(e as Error).message}`);
    } finally {
      setProbing(null);
    }
  }

  // 404 (no cache mirror yet) is the expected "never refreshed" state — render
  // the empty hint instead of an error toast.
  async function openTools(s: MCPServer) {
    setToolsFor(s);
    setTools(null);
    setToolsUpdatedAt("");
    try {
      const r = await api.mcpTools(packOf(s), s.name);
      setTools(r.tools);
      setToolsUpdatedAt(r.updated_at);
    } catch {
      setTools([]);
    }
  }

  // Refresh inside the tools sheet: refetch the list after the mirror updates.
  async function refreshToolsInSheet(s: MCPServer) {
    await onRefresh(s);
    try {
      const r = await api.mcpTools(packOf(s), s.name);
      setTools(r.tools);
      setToolsUpdatedAt(r.updated_at);
    } catch {
      setTools([]);
    }
  }

  function closeTools() {
    setToolsFor(null);
    setTools(null);
    setToolsUpdatedAt("");
  }

  function openAdd() {
    setEditing(null);
    setDialogOpen(true);
  }

  // A registry row back into the editable spec. Fields absent on the wire
  // stay absent (undefined vs. empty distinguishes "unset" from "empty").
  function openEdit(s: MCPServer) {
    setEditing({
      name: s.name,
      transport: s.transport as MCPUserServer["transport"],
      ...(s.url ? { url: s.url } : {}),
      ...(s.command ? { command: s.command } : {}),
      ...(s.args?.length ? { args: s.args } : {}),
      ...(s.env ? { env: s.env } : {}),
      ...(s.headers ? { headers: s.headers } : {}),
      ...(s.insecure ? { insecure: true } : {}),
      ...(s.roles?.length ? { roles: s.roles } : {}),
      enabled: s.enabled,
    });
    setDialogOpen(true);
  }

  async function onDelete() {
    const row = deleting;
    if (!row) return;
    setDeletingBusy(true);
    try {
      await api.mcpUserDelete(row.name);
      toast.success(t("deleted", { name: row.name }));
      setDeleting(null);
      load();
    } catch (e) {
      toast.error(`${t("deleteFail")}: ${(e as Error).message}`);
    } finally {
      setDeletingBusy(false);
    }
  }

  let tableBody: React.ReactNode;
  if (servers === null) {
    tableBody = (
      <TableRow>
        <TableCell colSpan={8} className="py-8 text-center text-muted-foreground text-sm">
          {error ?? t("loading")}
        </TableCell>
      </TableRow>
    );
  } else if (servers.length === 0) {
    tableBody = (
      <TableRow>
        <TableCell colSpan={8} className="py-8 text-center text-muted-foreground text-sm">
          {t("empty")}
        </TableCell>
      </TableRow>
    );
  } else {
    tableBody = servers.map((s) => {
      const key = keyOf(s);
      const busy = refreshing === key || probing === key;
      // User-level rows are editable; pack rows are read-only declarations.
      const isUser = s.source === "user";
      return (
        <TableRow key={key} className={s.enabled ? undefined : "opacity-60"}>
          <TableCell>
            <div className="font-medium">{s.name}</div>
            {(s.command || s.url) && (
              <code className="mt-0.5 block max-w-72 truncate font-mono text-muted-foreground text-xs">
                {s.command ?? s.url}
              </code>
            )}
          </TableCell>
          <TableCell>
            {s.pack ? (
              <span className="text-muted-foreground text-sm">{s.pack}</span>
            ) : (
              <Badge variant="outline" className="text-muted-foreground">
                {t("sourceUser")}
              </Badge>
            )}
          </TableCell>
          <TableCell>
            <Badge variant="outline" className="uppercase">
              {s.transport}
            </Badge>
          </TableCell>
          <TableCell>
            <Badge variant="outline" className={s.enabled ? okBadge : "text-muted-foreground"}>
              {s.enabled ? t("enabledOn") : t("enabledOff")}
            </Badge>
          </TableCell>
          <TableCell className="tabular-nums">{s.tool_count}</TableCell>
          <TableCell>
            <HealthCell s={s} probe={health[key]} />
          </TableCell>
          <TableCell className="text-muted-foreground text-sm" title={s.updated_at}>
            {s.updated_at ? `${fmtTime(s.updated_at)} (${fmtRel(s.updated_at)})` : "—"}
          </TableCell>
          <TableCell>
            <div className="flex items-center justify-end gap-1.5">
              {isUser ? (
                <>
                  <Button size="sm" variant="outline" className="h-8" onClick={() => openEdit(s)}>
                    <Pencil />
                    {tc("edit")}
                  </Button>
                  <Button
                    size="sm"
                    variant="outline"
                    className="h-8 border-destructive/50 text-destructive"
                    onClick={() => setDeleting(s)}
                  >
                    <Trash2 />
                    {tc("delete")}
                  </Button>
                </>
              ) : (
                <>
                  <Button
                    size="sm"
                    variant="outline"
                    className="h-8"
                    disabled={!s.enabled || busy}
                    onClick={() => void onRefresh(s)}
                  >
                    <RefreshCwIcon spin={refreshing === key} />
                    {t("refresh")}
                  </Button>
                  <Button
                    size="sm"
                    variant="outline"
                    className="h-8"
                    disabled={!s.enabled || busy}
                    onClick={() => void onHealth(s)}
                  >
                    <ActivityIcon spin={probing === key} />
                    {t("health")}
                  </Button>
                  <Button size="sm" variant="outline" className="h-8" onClick={() => void openTools(s)}>
                    <Wrench />
                    {t("tools")}
                  </Button>
                  <Badge variant="outline" className="text-muted-foreground">
                    {t("packChip")}
                  </Badge>
                </>
              )}
            </div>
          </TableCell>
        </TableRow>
      );
    });
  }

  return (
    <div className="flex flex-1 flex-col gap-4 md:gap-6">
      <div className="flex items-start justify-between gap-4">
        <SystemPageHeader title={tn("mcp")} subtitle={t("subtitle")} />
        <Button onClick={openAdd}>
          <Plus />
          {t("addServer")}
        </Button>
      </div>

      <div className="rounded-lg border">
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{t("colName")}</TableHead>
              <TableHead>{t("colPack")}</TableHead>
              <TableHead>{t("colTransport")}</TableHead>
              <TableHead>{t("colEnabled")}</TableHead>
              <TableHead>{t("colTools")}</TableHead>
              <TableHead>{t("colHealth")}</TableHead>
              <TableHead>{t("colUpdated")}</TableHead>
              <TableHead className="text-right">{t("colActions")}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>{tableBody}</TableBody>
        </Table>
      </div>

      {toolsFor && (
        <ToolsSheet
          server={toolsFor}
          tools={tools}
          updatedAt={toolsUpdatedAt}
          refreshing={refreshing === keyOf(toolsFor)}
          onRefresh={refreshToolsInSheet}
          onClose={closeTools}
        />
      )}

      <ServerDialog open={dialogOpen} server={editing} onOpenChange={setDialogOpen} onSaved={load} />

      <AlertDialog open={deleting !== null} onOpenChange={(o) => !o && setDeleting(null)}>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>{t("deleteTitle")}</AlertDialogTitle>
            <AlertDialogDescription>{t("deleteDescription", { name: deleting?.name ?? "" })}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel disabled={deletingBusy}>{tc("cancel")}</AlertDialogCancel>
            <AlertDialogAction
              disabled={deletingBusy}
              className="bg-destructive text-white hover:bg-destructive/90"
              onClick={(e) => {
                // Keep the dialog mounted while the DELETE is in flight.
                e.preventDefault();
                void onDelete();
              }}
            >
              {tc("delete")}
            </AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    </div>
  );
}
