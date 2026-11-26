"use client";
"use no memo";

import * as React from "react";

import {
  Background,
  BackgroundVariant,
  Controls,
  Handle,
  MarkerType,
  MiniMap,
  type NodeProps,
  Panel,
  Position,
  ReactFlow,
  ReactFlowProvider,
  type Edge as RFEdge,
  type Node as RFNode,
  useEdgesState,
  useNodesState,
} from "@xyflow/react";
import "@xyflow/react/dist/style.css";

import { Bug, Compass, FlaskConical, Layers, Lightbulb, type LucideIcon, Puzzle, Target } from "lucide-react";
import { useTranslations } from "next-intl";

import { StatusBadge } from "@/components/status-badge";
import { ScrollArea } from "@/components/ui/scroll-area";
import { Sheet, SheetContent, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { type Tone, toneClasses } from "@/lib/status";
import type { EdgeRel, GraphEdge, GraphNode, NodeKind } from "@/lib/types";
import { cn } from "@/lib/utils";

// Adapted from ARTEX's exploration-graph.tsx: same layered layout + digest
// collapse, retargeted at the CP3 graph DTO ({nodes:[{id,kind,state,priority,
// payload}], edges:[{from,rel,to}]}) served by GET /tasks/:id/graph.

export const relColor: Record<string, string> = {
  spawns: "#10b981",
  derived_from: "#6366f1",
  yields: "#f59e0b",
  proves: "#ef4444",
  covers: "#64748b",
};

type TypeMeta = {
  icon: LucideIcon;
  iconBg: string;
  hex: string;
};

// Reserved kinds; pack extras fall back to a generic meta (Puzzle icon).
const typeMeta: Record<string, TypeMeta> = {
  goal: { icon: Target, iconBg: "bg-emerald-500", hex: "#10b981" },
  hint: { icon: Lightbulb, iconBg: "bg-violet-500", hex: "#8b5cf6" },
  intent: { icon: Compass, iconBg: "bg-blue-500", hex: "#3b82f6" },
  fact: { icon: FlaskConical, iconBg: "bg-amber-500", hex: "#f59e0b" },
  finding: { icon: Bug, iconBg: "bg-rose-500", hex: "#f43f5e" },
  digest: { icon: Layers, iconBg: "bg-teal-500", hex: "#14b8a6" },
};

function metaFor(kind: NodeKind): TypeMeta {
  return typeMeta[kind] ?? { icon: Puzzle, iconBg: "bg-slate-500", hex: "#94a3b8" };
}

function prioTone(p: number): Tone {
  if (p >= 8) return "red";
  if (p >= 5) return "amber";
  return "slate";
}

// Payload is pack-defined JSON (object or string). Pull a human summary out of
// the common fields, falling back to the raw string form.
const summaryFields = ["text", "name", "summary", "description", "body"];

function nodeSummary(n: GraphNode): string {
  const raw = n.payload;
  if (raw == null) return "";
  if (typeof raw === "string") {
    if (!raw.trim()) return "";
    try {
      const obj: unknown = JSON.parse(raw);
      if (obj && typeof obj === "object") return fieldsOf(obj as Record<string, unknown>);
    } catch {
      /* not JSON: show as-is */
    }
    return raw;
  }
  if (typeof raw === "object") return fieldsOf(raw as Record<string, unknown>);
  return String(raw);
}

function fieldsOf(obj: Record<string, unknown>): string {
  for (const f of summaryFields) {
    const v = obj[f];
    if (typeof v === "string" && v.trim()) return v;
  }
  return JSON.stringify(obj);
}

// digestMemberIds reads the fact/intent ids a digest folds from its payload
// (member_ids.{facts,intents}); node ids are strings.
function digestMemberIds(n: GraphNode): string[] {
  if (n.kind !== "digest") return [];
  const raw: unknown = n.payload;
  let p: { member_ids?: { facts?: Array<string | number>; intents?: Array<string | number> } } | undefined;
  if (typeof raw === "string") {
    try {
      p = JSON.parse(raw) as typeof p;
    } catch {
      return [];
    }
  } else if (raw && typeof raw === "object") {
    p = raw as typeof p;
  }
  return [...(p?.member_ids?.facts ?? []), ...(p?.member_ids?.intents ?? [])].map(String);
}

// collapseDigestGraph contracts each active digest's covered members into the
// digest super-node: members are dropped from the rendered set and every edge
// touching a member is rewired onto its digest (covers edges are structural
// and never drawn). Inverse yields/derived_from pairs collapse to the
// production direction. Ported from ARTEX verbatim (src/dst → from/to).
function collapseDigestGraph(
  nodes: GraphNode[],
  edges: GraphEdge[],
): { viewNodes: GraphNode[]; viewEdges: GraphEdge[] } {
  const activeDigests = new Set(nodes.filter((n) => n.kind === "digest" && n.state === "active").map((n) => n.id));
  const memberToDigest = new Map<string, string>();
  for (const e of edges) {
    if (e.rel === "covers" && activeDigests.has(e.from)) memberToDigest.set(e.to, e.from);
  }
  const viewNodes = nodes.filter((n) => (n.kind === "digest" ? n.state === "active" : !memberToDigest.has(n.id)));
  const remap = (id: string) => memberToDigest.get(id) ?? id;
  const seen = new Set<string>();
  const rewired: GraphEdge[] = [];
  const produced = new Set<string>();
  for (const e of edges) {
    if (e.rel === "covers") continue;
    const src = remap(e.from);
    const dst = remap(e.to);
    if (src === dst) continue;
    const key = `${src} ${e.rel} ${dst}`;
    if (seen.has(key)) continue;
    seen.add(key);
    if (e.rel === "yields") produced.add(`${src} ${dst}`);
    rewired.push(src === e.from && dst === e.to ? e : { ...e, from: src, to: dst });
  }
  const viewEdges = rewired.filter((e) => !(e.rel === "derived_from" && produced.has(`${e.to} ${e.from}`)));
  return { viewNodes, viewEdges };
}

const COL_W = 360;
const ROW_H = 140;

type ExploreNodeData = { node: GraphNode };
type ExploreRFNode = RFNode<ExploreNodeData, "explore">;

function pushMap(m: Map<string, string[]>, k: string, v: string) {
  const a = m.get(k);
  if (a) a.push(v);
  else m.set(k, [v]);
}

// computeLayout auto-layers nodes by longest path along edges (cycle-safe DFS
// break + barycenter ordering), so goal → … → finding reads left-to-right.
// Ported from ARTEX verbatim.
function computeLayout(nodes: GraphNode[], edges: GraphEdge[]): Map<string, { x: number; y: number }> {
  const order = nodes.map((n) => n.id);
  const idset = new Set(order);
  const valid = edges.filter((e) => idset.has(e.from) && idset.has(e.to));
  const key = (s: string, d: string) => `${s}->${d}`;

  const out = new Map<string, string[]>();
  for (const e of valid) pushMap(out, e.from, e.to);

  const seen = new Map<string, 0 | 1 | 2>();
  const back = new Set<string>();
  for (const root of order) {
    if ((seen.get(root) ?? 0) !== 0) continue;
    const stack: Array<{ u: string; i: number }> = [{ u: root, i: 0 }];
    seen.set(root, 1);
    while (stack.length) {
      const top = stack[stack.length - 1];
      const nbrs = out.get(top.u) ?? [];
      if (top.i >= nbrs.length) {
        seen.set(top.u, 2);
        stack.pop();
        continue;
      }
      const v = nbrs[top.i++];
      const s = seen.get(v) ?? 0;
      if (s === 1) back.add(key(top.u, v));
      else if (s === 0) {
        seen.set(v, 1);
        stack.push({ u: v, i: 0 });
      }
    }
  }

  const dagSucc = new Map<string, string[]>();
  const indeg = new Map<string, number>(order.map((id) => [id, 0]));
  for (const e of valid) {
    if (back.has(key(e.from, e.to))) continue;
    pushMap(dagSucc, e.from, e.to);
    indeg.set(e.to, (indeg.get(e.to) ?? 0) + 1);
  }
  const layer = new Map<string, number>(order.map((id) => [id, 0]));
  const queue = order.filter((id) => (indeg.get(id) ?? 0) === 0);
  for (let qi = 0; qi < queue.length; qi++) {
    const u = queue[qi];
    for (const v of dagSucc.get(u) ?? []) {
      layer.set(v, Math.max(layer.get(v) ?? 0, (layer.get(u) ?? 0) + 1));
      const d = (indeg.get(v) ?? 0) - 1;
      indeg.set(v, d);
      if (d === 0) queue.push(v);
    }
  }

  const maxLayer = Math.max(0, ...layer.values());
  const columns: string[][] = Array.from({ length: maxLayer + 1 }, () => []);
  for (const id of order) columns[layer.get(id) ?? 0].push(id);

  const colIndexOf = new Map<string, number>();
  columns.forEach((ids, c) => {
    for (const id of ids) colIndexOf.set(id, c);
  });
  const neighbors = new Map<string, string[]>();
  for (const e of valid) {
    const cs = colIndexOf.get(e.from);
    const cd = colIndexOf.get(e.to);
    if (cs === undefined || cd === undefined || Math.abs(cs - cd) !== 1) continue;
    pushMap(neighbors, e.from, e.to);
    pushMap(neighbors, e.to, e.from);
  }
  const sweep = (dir: 1 | -1) => {
    const start = dir === 1 ? 1 : columns.length - 2;
    const end = dir === 1 ? columns.length : -1;
    for (let c = start; c !== end; c += dir) {
      const ref = c - dir;
      const refIndex = new Map(columns[ref].map((id, i) => [id, i]));
      const scored = columns[c].map((id, i) => {
        const ns = (neighbors.get(id) ?? [])
          .map((nid) => refIndex.get(nid))
          .filter((v): v is number => v !== undefined);
        const bary = ns.length ? ns.reduce((a, b) => a + b, 0) / ns.length : i;
        return { id, bary, i };
      });
      scored.sort((a, b) => a.bary - b.bary || a.i - b.i);
      columns[c] = scored.map((s) => s.id);
    }
  };
  for (let iter = 0; iter < 4; iter++) {
    sweep(1);
    sweep(-1);
  }

  const maxCount = Math.max(1, ...columns.map((c) => c.length));
  const midline = ((maxCount - 1) * ROW_H) / 2;
  const pos = new Map<string, { x: number; y: number }>();
  columns.forEach((ids, c) => {
    const startY = midline - ((ids.length - 1) * ROW_H) / 2;
    ids.forEach((id, i) => {
      pos.set(id, { x: c * COL_W, y: startY + i * ROW_H });
    });
  });
  return pos;
}

// Dify-style node card (adapted: kind instead of type, no inherited/source_task).
function ExploreNode({ data, selected }: NodeProps<ExploreRFNode>) {
  const t = useTranslations("graph");
  const n = data.node;
  const meta = metaFor(n.kind);
  const Icon = meta.icon;
  const showState = n.kind === "goal" || n.kind === "intent";
  const showPriority = (n.kind === "goal" || n.kind === "intent") && n.priority > 0;
  const isLive = n.kind === "intent" && n.state === "running";
  let borderTone = "border-transparent";
  if (selected) borderTone = "border-blue-500";
  else if (isLive) borderTone = "border-blue-400/70";

  return (
    <div className={cn("w-[240px] cursor-pointer rounded-2xl border-2 transition-colors", borderTone)}>
      <div className="group relative rounded-[14px] border border-black/[0.06] bg-white shadow-sm transition-shadow hover:shadow-lg dark:border-white/10 dark:bg-neutral-900">
        <Handle
          type="target"
          position={Position.Left}
          className="!size-2 !border-2 !border-neutral-300 !bg-white dark:!border-neutral-600 dark:!bg-neutral-800 opacity-0 transition-opacity group-hover:opacity-100"
        />
        <div className="flex items-center gap-2 px-3 pt-3 pb-1.5">
          <span className={cn("flex size-6 shrink-0 items-center justify-center rounded-lg shadow-sm", meta.iconBg)}>
            <Icon className="size-3.5 text-white" />
          </span>
          <span className="grow truncate font-semibold text-[13px] text-neutral-700 dark:text-neutral-100">
            {t(`kinds.${n.kind}`)}
          </span>
          {isLive && (
            <span className="relative flex size-2 shrink-0">
              <span className="absolute inline-flex size-full animate-ping rounded-full bg-blue-400 opacity-70" />
              <span className="relative inline-flex size-2 rounded-full bg-blue-500" />
            </span>
          )}
          {showPriority && (
            <span
              className={cn(
                "shrink-0 rounded-md px-1.5 py-0.5 font-semibold text-[10px] tabular-nums",
                toneClasses[prioTone(n.priority)],
              )}
            >
              P{n.priority}
            </span>
          )}
        </div>
        <div className="line-clamp-3 px-3 pb-2 text-[13px] text-neutral-500 leading-snug dark:text-neutral-400">
          {nodeSummary(n) || t(`kinds.${n.kind}`)}
        </div>
        <div className="flex items-center justify-between gap-2 px-3 pb-2.5">
          {showState ? (
            <StatusBadge
              domain={n.kind === "goal" ? "goal" : "intent"}
              value={n.state}
              dot
              className="px-1.5 py-0 text-[10px]"
            />
          ) : (
            <span className="text-[10px] text-neutral-400 dark:text-neutral-500">{t(`kinds.${n.kind}`)}</span>
          )}
          <span className="shrink-0 font-mono text-[10px] text-neutral-400 dark:text-neutral-500">#{n.id}</span>
        </div>
        <Handle
          type="source"
          position={Position.Right}
          className="!size-2 !border-2 !border-neutral-300 !bg-white dark:!border-neutral-600 dark:!bg-neutral-800 opacity-0 transition-opacity group-hover:opacity-100"
        />
      </div>
    </div>
  );
}

const nodeTypes = { explore: ExploreNode };

function DetailRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <div className="flex items-start gap-3 py-1.5 text-sm">
      <span className="w-14 shrink-0 text-muted-foreground">{label}</span>
      <span className="min-w-0 flex-1 break-words text-foreground">{children}</span>
    </div>
  );
}

function NodeDetailSheet({
  node,
  nodesById,
  onSelect,
  onOpenChange,
}: {
  node: GraphNode | null;
  nodesById: Map<string, GraphNode>;
  onSelect: (n: GraphNode) => void;
  onOpenChange: (open: boolean) => void;
}) {
  const t = useTranslations("graph");
  const [copied, setCopied] = React.useState(false);
  const meta = node ? metaFor(node.kind) : null;
  const Icon = meta?.icon;
  const raw = node ? JSON.stringify(node, null, 2) : "";
  const memberIds = node ? digestMemberIds(node) : [];
  const members = memberIds.map((id) => nodesById.get(id)).filter((m): m is GraphNode => !!m);

  const copy = () => {
    void navigator.clipboard?.writeText(raw).then(() => {
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1500);
    });
  };

  return (
    <Sheet open={node !== null} onOpenChange={onOpenChange}>
      <SheetContent side="right" className="flex w-full flex-col gap-0 p-0 data-[side=right]:sm:max-w-md">
        {node && meta && Icon && (
          <>
            <SheetHeader className="border-b p-4">
              <div className="flex items-center gap-2.5 pr-8">
                <span
                  className={cn("flex size-8 shrink-0 items-center justify-center rounded-lg shadow-sm", meta.iconBg)}
                >
                  <Icon className="size-4 text-white" />
                </span>
                <div className="min-w-0">
                  <SheetTitle className="leading-tight">{t(`kinds.${node.kind}`)}</SheetTitle>
                  <span className="font-mono text-muted-foreground text-xs">{node.id}</span>
                </div>
              </div>
            </SheetHeader>

            <ScrollArea className="min-h-0 flex-1">
              <div className="flex w-full min-w-0 flex-col gap-4 p-4">
                <section>
                  <h4 className="mb-1 font-medium text-muted-foreground text-xs">{t("detail.attributes")}</h4>
                  <DetailRow label={t("detail.kind")}>{t(`kinds.${node.kind}`)}</DetailRow>
                  <DetailRow label={t("detail.state")}>
                    {node.kind === "goal" || node.kind === "intent" ? (
                      <StatusBadge
                        domain={node.kind === "goal" ? "goal" : "intent"}
                        value={node.state}
                        dot
                        className="px-1.5 py-0 text-[10px]"
                      />
                    ) : (
                      <span className="font-mono text-xs">{node.state}</span>
                    )}
                  </DetailRow>
                  <DetailRow label={t("detail.priority")}>
                    <span className="tabular-nums">{node.priority}</span>
                  </DetailRow>
                  {node.origin && (
                    <DetailRow label={t("detail.origin")}>
                      <span className="font-mono text-xs">{node.origin}</span>
                    </DetailRow>
                  )}
                  <DetailRow label={t("detail.updated")}>{new Date(node.updated_at).toLocaleString()}</DetailRow>
                </section>

                {node.kind === "digest" && (
                  <>
                    {nodeSummary(node) && (
                      <section className="border-t pt-3">
                        <h4 className="mb-1.5 font-medium text-muted-foreground text-xs">{t("detail.digestBody")}</h4>
                        <p className="whitespace-pre-wrap break-words text-foreground text-sm leading-relaxed">
                          {nodeSummary(node)}
                        </p>
                      </section>
                    )}
                    <section className="border-t pt-3">
                      <h4 className="mb-1.5 font-medium text-muted-foreground text-xs">
                        {t("detail.digestMembers", { count: memberIds.length })}
                      </h4>
                      <div className="flex flex-col gap-1.5">
                        {members.map((m) => {
                          const mMeta = metaFor(m.kind);
                          const MIcon = mMeta.icon;
                          return (
                            <button
                              key={m.id}
                              type="button"
                              onClick={() => onSelect(m)}
                              className="flex items-start gap-2 rounded-md border p-2 text-left transition-colors hover:bg-accent"
                            >
                              <span
                                className={cn(
                                  "mt-0.5 flex size-5 shrink-0 items-center justify-center rounded",
                                  mMeta.iconBg,
                                )}
                              >
                                <MIcon className="size-3 text-white" />
                              </span>
                              <span className="min-w-0 flex-1">
                                <span className="line-clamp-2 text-foreground text-xs leading-snug">
                                  {nodeSummary(m) || t(`kinds.${m.kind}`)}
                                </span>
                                <span className="block font-mono text-[10px] text-muted-foreground">
                                  {t(`kinds.${m.kind}`)} · #{m.id}
                                </span>
                              </span>
                            </button>
                          );
                        })}
                        {members.length < memberIds.length && (
                          <span className="text-[10px] text-muted-foreground">
                            {t("detail.membersMissing", { count: memberIds.length - members.length })}
                          </span>
                        )}
                      </div>
                    </section>
                  </>
                )}

                <section className="border-t pt-3">
                  <div className="mb-1.5 flex items-center justify-between">
                    <h4 className="font-medium text-muted-foreground text-xs">{t("detail.raw")}</h4>
                    <button
                      type="button"
                      onClick={copy}
                      className="text-muted-foreground text-xs transition-colors hover:text-foreground"
                    >
                      {copied ? t("detail.copied") : t("detail.copy")}
                    </button>
                  </div>
                  <pre className="max-w-full overflow-hidden whitespace-pre-wrap break-all rounded-md border bg-muted/50 p-3 font-mono text-foreground text-xs leading-relaxed">
                    {raw}
                  </pre>
                </section>
              </div>
            </ScrollArea>
          </>
        )}
      </SheetContent>
    </Sheet>
  );
}

// ExplorationGraphInner renders the given nodes/edges as a React Flow canvas.
// Positions are auto-laid-out and preserved across prop updates (so a polling
// caller's graph doesn't jump); click a node to open its detail drawer.
function ExplorationGraphInner({
  nodes,
  edges,
  emptyHint,
}: {
  nodes: GraphNode[];
  edges: GraphEdge[];
  emptyHint?: string;
}) {
  const t = useTranslations("graph");
  const [rfNodes, setRfNodes, onNodesChange] = useNodesState<ExploreRFNode>([]);
  const [rfEdges, setRfEdges, onEdgesChange] = useEdgesState<RFEdge>([]);
  const [selected, setSelected] = React.useState<GraphNode | null>(null);
  // Full node index (incl. folded members) so the digest drawer can resolve
  // covered members even though they are not rendered on the canvas.
  const nodesById = React.useMemo(() => new Map(nodes.map((n) => [n.id, n])), [nodes]);
  const { viewNodes, viewEdges } = React.useMemo(() => collapseDigestGraph(nodes, edges), [nodes, edges]);
  const isEmpty = viewNodes.length === 0;

  const presentKinds = React.useMemo(() => {
    const set = new Set<NodeKind>();
    for (const n of nodes) set.add(n.kind);
    return set;
  }, [nodes]);
  const presentRels = React.useMemo(() => {
    const set = new Set<EdgeRel>();
    for (const e of edges) set.add(e.rel);
    return set;
  }, [edges]);

  React.useEffect(() => {
    setSelected((cur) => (cur ? (nodesById.get(cur.id) ?? cur) : cur));
    const liveTargets = new Set(viewNodes.filter((n) => n.kind === "intent" && n.state === "running").map((n) => n.id));
    const layout = computeLayout(viewNodes, viewEdges);
    setRfNodes((prev) => {
      const prevPos = new Map(prev.map((p) => [p.id, p.position]));
      return viewNodes.map((n) => ({
        id: n.id,
        type: "explore" as const,
        position: prevPos.get(n.id) ?? layout.get(n.id) ?? { x: 0, y: 0 },
        data: { node: n },
        sourcePosition: Position.Right,
        targetPosition: Position.Left,
      }));
    });
    setRfEdges(
      viewEdges.map((e, i) => {
        const color = relColor[e.rel] ?? "#94a3b8"; // pack-extra rels: generic gray
        const animated = liveTargets.has(e.to);
        return {
          id: `e${i}-${e.from}-${e.to}`,
          source: e.from,
          target: e.to,
          label: t(`rels.${e.rel}`),
          type: "default",
          animated,
          labelShowBg: false,
          labelStyle: { fontSize: 10, fontWeight: 600, fill: color },
          style: { stroke: color, strokeWidth: 2, strokeOpacity: animated ? 0.9 : 0.55 },
          markerEnd: { type: MarkerType.ArrowClosed, color, width: 14, height: 14 },
        } satisfies RFEdge;
      }),
    );
  }, [viewNodes, viewEdges, nodesById, setRfNodes, setRfEdges, t]);

  return (
    <>
      <ReactFlow
        nodes={rfNodes}
        edges={rfEdges}
        onNodesChange={onNodesChange}
        onEdgesChange={onEdgesChange}
        onNodeClick={(_, node) => setSelected(node.data.node)}
        nodeTypes={nodeTypes}
        fitView
        fitViewOptions={{ padding: 0.2 }}
        proOptions={{ hideAttribution: true }}
        onlyRenderVisibleElements
        minZoom={0.1}
        className="!bg-[#f0f2f7] dark:!bg-neutral-950"
      >
        <Background
          variant={BackgroundVariant.Dots}
          gap={16}
          size={1}
          className="text-neutral-400/50 dark:text-neutral-700/60"
        />
        <Controls
          showInteractive={false}
          className="!rounded-lg !border !shadow-sm [&>button]:!border-border [&>button]:!bg-card [&>button:hover]:!bg-accent [&_svg]:!fill-foreground"
        />
        <MiniMap
          pannable
          zoomable
          className="!rounded-lg !border !bg-card !shadow-sm"
          maskColor="rgb(148 163 184 / 0.18)"
          nodeColor={(node) => {
            const data = node.data as ExploreNodeData | undefined;
            return data?.node ? metaFor(data.node.kind).hex : "#94a3b8";
          }}
          nodeStrokeWidth={0}
          nodeBorderRadius={4}
        />
        <Panel position="top-left">
          <div className="flex flex-col gap-2.5 rounded-lg border bg-card/95 p-3 text-xs shadow-sm backdrop-blur">
            {isEmpty && <span className="text-muted-foreground">{emptyHint ?? t("empty")}</span>}
            <div className="flex flex-wrap gap-x-3 gap-y-1.5">
              {[...presentKinds].map((k) => {
                const m = metaFor(k);
                const Icon = m.icon;
                return (
                  <span key={k} className="inline-flex items-center gap-1.5 text-foreground">
                    <span className={cn("flex size-4 items-center justify-center rounded", m.iconBg)}>
                      <Icon className="size-2.5 text-white" />
                    </span>
                    {t(`kinds.${k}`)}
                  </span>
                );
              })}
            </div>
            <div className="flex flex-wrap gap-x-3 gap-y-1.5 border-border/60 border-t pt-2 text-muted-foreground">
              {[...presentRels].map((k) => (
                <span key={k} className="inline-flex items-center gap-1.5">
                  <span className="h-0.5 w-4 rounded-full" style={{ backgroundColor: relColor[k] ?? "#94a3b8" }} />
                  {t(`rels.${k}`)}
                </span>
              ))}
            </div>
          </div>
        </Panel>
      </ReactFlow>
      <NodeDetailSheet
        node={selected}
        nodesById={nodesById}
        onSelect={setSelected}
        onOpenChange={(o) => !o && setSelected(null)}
      />
    </>
  );
}

// ExplorationGraph is the shared exploration graph canvas — fed by
// GET /tasks/:id/graph ({nodes, edges}); C2/C3 pages poll and pass the data.
export function ExplorationGraph({
  nodes,
  edges,
  className,
  emptyHint,
}: {
  nodes: GraphNode[];
  edges: GraphEdge[];
  className?: string;
  emptyHint?: string;
}) {
  return (
    <div className={cn("w-full overflow-hidden rounded-xl", className)}>
      <ReactFlowProvider>
        <ExplorationGraphInner nodes={nodes} edges={edges} emptyHint={emptyHint} />
      </ReactFlowProvider>
    </div>
  );
}
