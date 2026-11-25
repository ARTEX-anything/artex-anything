// Mock router: maps (method, path) to the fixtures in lib/mock/data — a light,
// msw-free port of ARTEX's lib/mock pattern. Only the CP3 routes are handled;
// an unmatched route throws so callers surface bugs instead of silently
// rendering empty states. Reached via api.ts's http() when ?mock=1 (or
// NEXT_PUBLIC_MOCK=1); component tests import mockHandle directly.

import type { Event, StreamEvent } from "@/lib/types";

import * as D from "./data";

const delay = (ms = 80) => new Promise((r) => setTimeout(r, ms));

type Body = unknown;

function parseBody(body: Body): Record<string, unknown> {
  if (typeof body !== "string" || !body) return {};
  try {
    return JSON.parse(body) as Record<string, unknown>;
  } catch {
    return {};
  }
}

function notFound(path: string): never {
  throw new Error(`mock: no route for ${path}`);
}

export async function mockHandle<T>(method: string, path: string, body: Body): Promise<T> {
  await delay();
  const [rawPath, queryString] = path.split("?");
  const query = new URLSearchParams(queryString ?? "");
  const seg = rawPath.split("/").filter(Boolean);

  // GET /health | /version
  if (method === "GET" && path === "/health") return D.health as T;
  if (method === "GET" && path === "/version") return D.version as T;

  // ---- auth ----
  if (method === "POST" && path === "/auth/init") {
    const { password } = parseBody(body);
    if (typeof password !== "string" || password.length < 8) throw new Error("password too short");
    return { initialized: true, token: "mock-token", expires_at: "2026-12-26T00:00:00Z" } as T;
  }
  if (method === "POST" && path === "/auth/login") {
    const { password } = parseBody(body);
    if (password !== "hunter2hunter2") throw new Error("bad password");
    return { token: "mock-token", expires_at: "2026-12-26T00:00:00Z" } as T;
  }
  if (method === "POST" && path === "/auth/password") return { ok: true } as T;
  if (method === "GET" && path === "/auth/state") return { initialized: true } as T;
  if (method === "GET" && path === "/auth/me") return { authenticated: true } as T;

  // ---- tasks ----
  if (method === "POST" && path === "/tasks") {
    const input = parseBody(body);
    const task = {
      id: 43,
      pack: String(input.pack ?? ""),
      goal: String(input.goal ?? ""),
      description: String(input.description ?? ""),
      status: "created",
      created_at: new Date().toISOString(),
      running: true,
    };
    D.tasks.unshift(task as (typeof D.tasks)[number]);
    return task as T;
  }
  if (method === "GET" && path === "/tasks") {
    const status = query.get("status");
    const limit = Number(query.get("limit") ?? 0);
    let list = [...D.tasks];
    if (status) list = list.filter((t) => t.status === status);
    if (limit > 0) list = list.slice(0, limit);
    return { tasks: list } as T;
  }
  if (method === "GET" && seg[0] === "tasks" && seg.length === 2) {
    const id = Number(seg[1]);
    const task = D.tasks.find((t) => t.id === id);
    if (!task) notFound(path);
    return task as T;
  }
  if (method === "DELETE" && seg[0] === "tasks" && seg.length === 2) {
    const id = Number(seg[1]);
    const task = D.tasks.find((t) => t.id === id);
    if (!task) notFound(path);
    if (task.running) throw new Error("task is running; cancel it first");
    D.tasks.splice(D.tasks.indexOf(task), 1);
    return { deleted: id } as T;
  }
  if (method === "POST" && seg[0] === "tasks" && seg[2] === "cancel") {
    const id = Number(seg[1]);
    const task = D.tasks.find((t) => t.id === id);
    if (!task?.running) throw new Error("no live run");
    task.running = false;
    task.status = "stopped";
    return { canceling: id } as T;
  }

  // ---- graph / data ----
  if (method === "GET" && path === `/tasks/${seg[1]}/graph`) return D.graph41 as T;
  if (method === "GET" && seg[2] === "nodes" && seg.length === 4) {
    const node = D.graph41.nodes.find((n) => n.id === seg[3]);
    if (!node) notFound(path);
    return node as T;
  }
  if (method === "GET" && path === `/tasks/${seg[1]}/entities`) return { entities: [] } as T;
  if (method === "GET" && path === `/tasks/${seg[1]}/overview`) return D.overview41 as T;

  // ---- activity ----
  if (method === "GET" && seg[0] === "tasks" && seg[2] === "activity" && seg.length === 3) {
    const id = Number(seg[1]);
    const source = id === 41 ? D.activity41 : D.activity41.map((e) => ({ ...e, task_id: id }));
    const after = Number(query.get("after") ?? 0);
    const kind = query.get("kind");
    const worker = query.get("worker");
    const limit = Number(query.get("limit") ?? 0);
    const withDetail = query.get("detail") === "1";
    let rows = source.filter((e) => e.id > after);
    if (kind) rows = rows.filter((e) => e.kind === kind);
    if (worker) rows = rows.filter((e) => e.worker === worker);
    if (limit > 0) rows = rows.slice(0, limit);
    const activity: Event[] = rows.map((e) => {
      if (!withDetail) {
        const { detail: _detail, ...rest } = e;
        return rest as Event;
      }
      return { ...e, detail: D.details41[e.id] ?? e.detail };
    });
    return { activity } as T;
  }

  // ---- usage ----
  if (method === "GET" && seg[2] === "usage") return D.usage41 as T;
  if (method === "GET" && path === "/usage") return D.globalUsage as T;

  // ---- approvals ----
  if (method === "GET" && path === "/approvals/pending") {
    return { approvals: D.approvals.filter((a) => a.status === "pending") } as T;
  }
  if (method === "POST" && seg[0] === "approvals" && seg[2] === "decide") {
    const id = Number(seg[1]);
    const approval = D.approvals.find((a) => a.id === id);
    if (approval?.status !== "pending") throw new Error("unknown or already decided");
    const { approve } = parseBody(body);
    approval.status = approve === true ? "approved" : "denied";
    return { decided: id, approved: approve === true } as T;
  }

  // ---- packs ----
  if (method === "GET" && path === "/packs") return { packs: D.packs } as T;
  if (method === "GET" && path === "/packs?validate=1") return { packs: D.packs } as T;

  // ---- jobs ----
  if (method === "POST" && path === "/jobs") {
    const input = parseBody(body);
    if (!["wizard", "interview", "verify"].includes(String(input.kind))) throw new Error("unknown kind");
    return { id: "job-1", kind: input.kind, status: "running" } as T;
  }
  if (method === "GET" && seg[0] === "jobs" && seg.length === 2) {
    return {
      id: seg[1],
      kind: "verify",
      status: "done",
      log: ["07:12:00 structural scan ok", "07:12:03 provers build ok"],
      result: { pack: "research", level: 1, pass: true, level_reached: 1, problems: [] },
    } as T;
  }

  // ---- chat ----
  if (method === "POST" && path === "/chat") {
    const { taskID, text } = parseBody(body);
    if (!text) throw new Error("empty text");
    if (!D.tasks.some((t) => t.id === Number(taskID))) throw new Error("unknown task");
    return { accepted: true, taskID: Number(taskID) } as T;
  }

  notFound(`${method} ${path}`);
}

// ---- mock SSE stream ---------------------------------------------------------
// EventSource can't be faked cheaply; use-activity-stream detects MOCK and
// subscribes here instead. Replays the backlog (like the server does), then
// emits a synthetic live tail on a timer so "streaming" UI is observable, and
// delivers an __overflow__ sentinel once to exercise the reconnect path.

export interface MockStreamHandle {
  close(): void;
}

const liveVerbs: Array<(id: number, tick: number) => StreamEvent> = [
  (id, tick) => ({
    id,
    task_id: 41,
    worker: "work-2",
    kind: "tool_use",
    tool: "grep",
    summary: `grep("timeout", "ci") #${tick}`,
    ts: new Date().toISOString(),
  }),
  (id, tick) => ({
    id,
    task_id: 41,
    worker: "work-2",
    kind: "tool_result",
    tool: "grep",
    summary: `1 match in the test job #${tick}`,
    ts: new Date().toISOString(),
  }),
  (id, tick) => ({
    id,
    task_id: 41,
    worker: "main",
    kind: "result",
    summary: `Interim summary #${tick}: the flakiness clusters in the shard runner.`,
    ts: new Date().toISOString(),
  }),
];

export function mockStreamSubscribe(
  taskID: number,
  after: number,
  onEvent: (e: StreamEvent) => void,
  onLive?: () => void,
): MockStreamHandle {
  const backlog = D.activity41.filter((e) => e.id > after);
  let nextId = D.activity41.length ? Math.max(...D.activity41.map((e) => e.id)) + 1 : 1;
  let tick = 0;
  let closed = false;
  const timers: ReturnType<typeof setTimeout>[] = [];

  // Replay the backlog in small batches, then flow the live tail.
  const timers2: ReturnType<typeof setTimeout>[] = [];
  backlog.forEach((e, i) => {
    timers.push(setTimeout(() => !closed && onEvent({ ...e, task_id: taskID }), 20 * (i + 1)));
  });
  const startLive = Math.max(60, 20 * (backlog.length + 1));
  for (let i = 0; i < 6; i++) {
    timers2.push(
      setTimeout(
        () => {
          if (closed) return;
          onLive?.();
          onEvent(liveVerbs[tick % liveVerbs.length](nextId++, tick++));
        },
        startLive + i * 900,
      ),
    );
  }
  // One overflow sentinel mid-stream so consumers exercise reconnect-with-gap.
  timers2.push(
    setTimeout(
      () => {
        if (!closed)
          onEvent({
            id: nextId++,
            task_id: taskID,
            worker: "engine",
            kind: "__overflow__",
            summary: "",
            ts: new Date().toISOString(),
          });
      },
      startLive + 3 * 900,
    ),
  );

  return {
    close() {
      closed = true;
      for (const t of [...timers, ...timers2]) clearTimeout(t);
    },
  };
}
