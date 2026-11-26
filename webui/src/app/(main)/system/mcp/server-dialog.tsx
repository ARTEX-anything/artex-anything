"use client";

import * as React from "react";

import { Info, Plus, X } from "lucide-react";
import { useTranslations } from "next-intl";
import { toast } from "sonner";

import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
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
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Switch } from "@/components/ui/switch";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { api } from "@/lib/api";
import type { MCPTransport, MCPUserServer } from "@/lib/types";

// Add/Edit dialog for user-level MCP servers (PUT /api/mcp/user/{name} —
// upsert, the name in the URL is the identity). ${VAR} templates travel
// verbatim: they are interpolated by the server from ITS process environment
// at connect time, so the UI stores and shows them exactly as typed (never
// expanded, never masked). Concrete values — no template — are likely
// secrets, so those inputs render password-style after entry.

const TRANSPORTS: MCPTransport[] = ["stdio", "http", "sse"];
const ROLES = ["planner", "worker", "main"] as const;

// The name is URL-pathed and doubles as the engine-side server key, so keep
// it a plain identifier.
const NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]*$/;

// One KV editor row. `id` exists purely for React keys (rows are blank-keyed
// while being typed, so the pair itself is not a stable identity).
let kvRowSeq = 0;

interface KVRow {
  id: number;
  key: string;
  value: string;
}

const makeRow = (key = "", value = ""): KVRow => {
  kvRowSeq += 1;
  return { id: kvRowSeq, key, value };
};

const toRows = (kv?: Record<string, string>): KVRow[] =>
  Object.entries(kv ?? {}).map(([key, value]) => makeRow(key, value));

// Blank keys drop out; values are kept byte-for-byte (including ${VAR}).
const fromRows = (rows: KVRow[]): Record<string, string> | undefined => {
  const out: Record<string, string> = {};
  for (const r of rows) {
    const k = r.key.trim();
    if (k) out[k] = r.value;
  }
  return Object.keys(out).length > 0 ? out : undefined;
};

// One text input, split on whitespace/commas — a quoted argument containing
// spaces is outside this simple editor's scope.
const parseArgs = (text: string): string[] => text.split(/[\s,]+/).filter(Boolean);

// Section label with the ${VAR} info tooltip: the interpolation story is the
// one non-obvious thing about this form.
function FieldLabel({ label, tooltip }: { label: string; tooltip?: string }) {
  return (
    <span className="flex items-center gap-1">
      {label}
      {tooltip && (
        <Tooltip>
          <TooltipTrigger asChild>
            <button type="button" aria-label={tooltip} className="text-muted-foreground hover:text-foreground">
              <Info className="size-3.5" />
            </button>
          </TooltipTrigger>
          <TooltipContent className="max-w-72">{tooltip}</TooltipContent>
        </Tooltip>
      )}
    </span>
  );
}

// Minimal key/value rows editor for env vars and headers.
function KVEditor({
  rows,
  onChange,
  valueTooltip,
}: {
  rows: KVRow[];
  onChange: (rows: KVRow[]) => void;
  valueTooltip: string;
}) {
  const t = useTranslations("system.mcp");
  const setRow = (id: number, patch: Partial<KVRow>) =>
    onChange(rows.map((r) => (r.id === id ? { ...r, ...patch } : r)));
  const removeRow = (id: number) => onChange(rows.filter((r) => r.id !== id));
  const addRow = () => onChange([...rows, makeRow()]);

  return (
    <div className="flex flex-col gap-1.5">
      {rows.map((row) => (
        <div key={row.id} className="flex items-center gap-1.5">
          <Input
            value={row.key}
            placeholder={t("kvKey")}
            className="h-8 w-40 font-mono text-sm"
            onChange={(e) => setRow(row.id, { key: e.target.value })}
          />
          <Input
            // ${VAR} templates must stay readable — only concrete (likely
            // secret) values are masked.
            type={row.value.includes("${") ? "text" : "password"}
            value={row.value}
            placeholder={t("kvValue")}
            title={valueTooltip}
            className="h-8 flex-1 font-mono text-sm"
            onChange={(e) => setRow(row.id, { value: e.target.value })}
          />
          <Button
            type="button"
            variant="ghost"
            size="icon"
            className="size-8 shrink-0"
            aria-label={t("kvRemove")}
            onClick={() => removeRow(row.id)}
          >
            <X />
          </Button>
        </div>
      ))}
      <Button type="button" variant="outline" size="sm" className="w-fit" onClick={addRow}>
        <Plus />
        {t("kvAdd")}
      </Button>
    </div>
  );
}

export function ServerDialog({
  open,
  server,
  onOpenChange,
  onSaved,
}: {
  open: boolean;
  // Existing server when editing (identity locked), null when adding.
  server: MCPUserServer | null;
  onOpenChange: (open: boolean) => void;
  onSaved: () => void;
}) {
  const t = useTranslations("system.mcp");
  const tc = useTranslations("common");
  const [name, setName] = React.useState("");
  const [transport, setTransport] = React.useState<MCPTransport>("stdio");
  const [command, setCommand] = React.useState("");
  const [argsText, setArgsText] = React.useState("");
  const [url, setUrl] = React.useState("");
  const [envRows, setEnvRows] = React.useState<KVRow[]>([]);
  const [headerRows, setHeaderRows] = React.useState<KVRow[]>([]);
  const [insecure, setInsecure] = React.useState(false);
  const [roles, setRoles] = React.useState<string[]>([]);
  const [enabled, setEnabled] = React.useState(true);
  const [formError, setFormError] = React.useState("");
  const [submitting, setSubmitting] = React.useState(false);

  // Re-seed the fields from the row under edit every time the dialog opens,
  // so a stale previous entry never leaks into the next one.
  React.useEffect(() => {
    if (!open) return;
    setName(server?.name ?? "");
    setTransport(server?.transport ?? "stdio");
    setCommand(server?.command ?? "");
    setArgsText((server?.args ?? []).join(" "));
    setUrl(server?.url ?? "");
    setEnvRows(toRows(server?.env));
    setHeaderRows(toRows(server?.headers));
    setInsecure(server?.insecure ?? false);
    setRoles(server?.roles ?? []);
    setEnabled(server?.enabled ?? true);
    setFormError("");
  }, [open, server]);

  const toggleRole = (role: string) =>
    setRoles((cur) => (cur.includes(role) ? cur.filter((r) => r !== role) : [...cur, role]));

  function validate(): string {
    if (!name.trim()) return t("nameRequired");
    if (!NAME_RE.test(name.trim())) return t("nameInvalid");
    if (transport === "stdio" && !command.trim()) return t("commandRequired");
    if (transport !== "stdio" && !url.trim()) return t("urlRequired");
    return "";
  }

  // Only the active transport's fields go on the wire; ${VAR} templates and
  // entered values both stay verbatim (PUT /api/mcp/user/{name}).
  function buildSpec(): MCPUserServer {
    const spec: MCPUserServer = { name: name.trim(), transport, enabled };
    if (transport === "stdio") {
      spec.command = command.trim();
    } else {
      spec.url = url.trim();
    }
    const args = parseArgs(argsText);
    if (args.length > 0) spec.args = args;
    const env = fromRows(envRows);
    if (env) spec.env = env;
    const headers = fromRows(headerRows);
    if (headers) spec.headers = headers;
    if (insecure && transport !== "stdio") spec.insecure = true;
    if (roles.length > 0) spec.roles = roles;
    return spec;
  }

  async function submit() {
    const err = validate();
    if (err) {
      setFormError(err);
      return;
    }
    setSubmitting(true);
    try {
      await api.mcpUserPut(name.trim(), buildSpec());
      toast.success(t("saved", { name: name.trim() }));
      onSaved();
      onOpenChange(false);
    } catch (e) {
      setFormError((e as Error).message);
      toast.error(`${t("saveFail")}: ${(e as Error).message}`);
    } finally {
      setSubmitting(false);
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-lg">
        <DialogHeader>
          <DialogTitle>{server ? t("edit") : t("addServer")}</DialogTitle>
          <DialogDescription>{t("dialogHint")}</DialogDescription>
        </DialogHeader>

        <div className="flex flex-col gap-4">
          <div className="flex flex-col gap-1.5">
            <Label htmlFor="mcp-server-name">{t("fieldName")}</Label>
            <Input
              id="mcp-server-name"
              value={name}
              disabled={server !== null}
              className="font-mono"
              onChange={(e) => setName(e.target.value)}
            />
            {server ? <p className="text-muted-foreground text-xs">{t("nameHint")}</p> : null}
          </div>

          <div className="flex flex-col gap-1.5">
            <Label>{t("colTransport")}</Label>
            <Select value={transport} onValueChange={(v) => setTransport(v as MCPTransport)}>
              <SelectTrigger className="w-40">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {TRANSPORTS.map((tr) => (
                  <SelectItem key={tr} value={tr}>
                    {tr}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>

          {transport === "stdio" ? (
            <>
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="mcp-server-command">{t("fieldCommand")}</Label>
                <Input
                  id="mcp-server-command"
                  value={command}
                  placeholder="npx -y @modelcontextprotocol/server-filesystem /data"
                  className="font-mono"
                  onChange={(e) => setCommand(e.target.value)}
                />
              </div>
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="mcp-server-args">{t("fieldArgs")}</Label>
                <Input
                  id="mcp-server-args"
                  value={argsText}
                  placeholder="--verbose, --port 8787"
                  className="font-mono"
                  onChange={(e) => setArgsText(e.target.value)}
                />
                <p className="text-muted-foreground text-xs">{t("argsHint")}</p>
              </div>
              <div className="flex flex-col gap-1.5">
                <Label>
                  <FieldLabel label={t("fieldEnv")} tooltip={t("varNote")} />
                </Label>
                <KVEditor rows={envRows} onChange={setEnvRows} valueTooltip={t("varNote")} />
              </div>
            </>
          ) : (
            <>
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="mcp-server-url">{t("fieldUrl")}</Label>
                <Input
                  id="mcp-server-url"
                  value={url}
                  placeholder="https://mcp.example.com/mcp"
                  className="font-mono"
                  onChange={(e) => setUrl(e.target.value)}
                />
                {transport === "sse" && <p className="text-muted-foreground text-xs">{t("sseUrlHint")}</p>}
              </div>
              <div className="flex flex-col gap-1.5">
                <Label>
                  <FieldLabel label={t("fieldHeaders")} tooltip={t("varNote")} />
                </Label>
                <KVEditor rows={headerRows} onChange={setHeaderRows} valueTooltip={t("varNote")} />
              </div>
              <div className="flex items-center gap-2 text-sm">
                <Checkbox
                  id="mcp-server-insecure"
                  checked={insecure}
                  onCheckedChange={(v) => setInsecure(v === true)}
                />
                <Label htmlFor="mcp-server-insecure">{t("fieldInsecure")}</Label>
              </div>
            </>
          )}

          <div className="flex flex-col gap-1.5">
            <Label>{t("fieldRoles")}</Label>
            <div className="flex gap-4">
              {ROLES.map((role) => (
                <div key={role} className="flex items-center gap-1.5">
                  <Checkbox
                    id={`mcp-role-${role}`}
                    checked={roles.includes(role)}
                    onCheckedChange={() => toggleRole(role)}
                  />
                  <Label htmlFor={`mcp-role-${role}`} className="font-mono">
                    {role}
                  </Label>
                </div>
              ))}
            </div>
            <p className="text-muted-foreground text-xs">{t("rolesHint")}</p>
          </div>

          <div className="flex items-center gap-2 text-sm">
            <Switch id="mcp-server-enabled" checked={enabled} onCheckedChange={setEnabled} />
            <Label htmlFor="mcp-server-enabled">{t("colEnabled")}</Label>
          </div>

          {formError && <p className="text-destructive text-sm">{formError}</p>}
        </div>

        <DialogFooter>
          <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
            {tc("cancel")}
          </Button>
          <Button type="button" disabled={submitting} onClick={() => void submit()}>
            {tc("save")}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
