// Mock router: maps (method, path) to the fixtures in lib/mock/data — a light,
// msw-free port of ARTEX's lib/mock pattern. Only the CP3 routes are handled;
// an unmatched route throws so callers surface bugs instead of silently
// rendering empty states. Reached via api.ts's http() when ?mock=1 (or
// NEXT_PUBLIC_MOCK=1); component tests import mockHandle directly.

import type { Event, LogLine, MCPUserServer, StreamEvent } from "@/lib/types";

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

  // GET /health | /version | /llm
  if (method === "GET" && path === "/health") return D.health as T;
  if (method === "GET" && path === "/version") return D.version as T;
  if (method === "GET" && path === "/llm") return { ...D.llm } as T;
  if (method === "PUT" && path === "/llm") {
    const input = parseBody(body);
    if (typeof input.model !== "string" || !input.model.trim()) throw new Error("model is required");
    D.llm.model = String(input.model);
    D.llm.base_url = String(input.base_url ?? "");
    return { ...D.llm } as T;
  }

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
      id: 99,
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
    let list = [...D.tasks2, ...D.tasks];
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
  if (method === "GET" && seg[0] === "tasks" && seg[2] === "graph" && seg.length === 3) {
    return D.graphFor(Number(seg[1])) as T;
  }
  if (method === "GET" && seg[0] === "tasks" && seg[2] === "nodes" && seg.length === 4) {
    const node = D.graphFor(Number(seg[1])).nodes.find((n) => n.id === seg[3]);
    if (!node) notFound(path);
    return node as T;
  }
  if (method === "GET" && path === `/tasks/${seg[1]}/entities`) return D.entitiesFor(Number(seg[1])) as T;
  if (method === "GET" && path === `/tasks/${seg[1]}/overview`) return D.overviewFor(Number(seg[1])) as T;

  // ---- activity ----
  if (method === "GET" && seg[0] === "tasks" && seg[2] === "activity" && seg.length === 3) {
    const id = Number(seg[1]);
    const source = D.activityFor(id);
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
  if (method === "GET" && seg[0] === "tasks" && seg[2] === "usage" && seg.length === 3) {
    return D.usageFor(Number(seg[1])) as T;
  }
  if (method === "GET" && path === "/usage") return D.globalUsage as T;

  // ---- approvals ----
  if (method === "GET" && path === "/approvals/pending") {
    return { approvals: [...D.approvals, ...D.approvals2].filter((a) => a.status === "pending") } as T;
  }
  if (method === "POST" && seg[0] === "approvals" && seg[2] === "decide") {
    const id = Number(seg[1]);
    const approval = [...D.approvals, ...D.approvals2].find((a) => a.id === id);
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
    const kind = String(input.kind ?? "");
    if (!["wizard", "interview", "verify"].includes(kind)) throw new Error("unknown kind");
    const params = input.params && typeof input.params === "object" ? (input.params as Record<string, unknown>) : {};
    return D.jobCreate(kind, params) as T;
  }
  if (method === "GET" && path === "/jobs") return { jobs: D.jobsList() } as T;
  if (method === "GET" && seg[0] === "jobs" && seg.length === 2) {
    const job = D.jobGet(seg[1]);
    if (!job) notFound(path);
    return job as T;
  }

  // ---- mcp registry ----
  if (method === "GET" && path === "/mcp") return { servers: D.mcpRegistryAll() } as T;
  // ---- mcp user servers (add/edit/delete demo) ----
  // The name in the URL is the identity; PUT upserts the full spec verbatim
  // (${VAR} templates included), DELETE removes it. Registry rows re-derive
  // on the next GET /mcp via mcpRegistryAll().
  if (method === "GET" && path === "/mcp/user") return { servers: D.mcpUserServers } as T;
  if (method === "PUT" && seg[0] === "mcp" && seg[1] === "user" && seg.length === 3) {
    const input = parseBody(body);
    const name = decodeURIComponent(seg[2]);
    if (name !== String(input.name ?? "")) throw new Error("body name must match the URL name");
    const transport = String(input.transport ?? "");
    if (!["stdio", "http", "sse"].includes(transport)) throw new Error(`unknown transport ${transport}`);
    if (transport === "stdio" && !String(input.command ?? "").trim()) throw new Error("command is required");
    if (transport !== "stdio" && !String(input.url ?? "").trim()) throw new Error("url is required");
    const spec: Record<string, unknown> = { name, transport, enabled: input.enabled !== false };
    if (typeof input.command === "string" && input.command.trim()) spec.command = input.command.trim();
    if (typeof input.url === "string" && input.url.trim()) spec.url = input.url.trim();
    if (Array.isArray(input.args) && input.args.length > 0) spec.args = input.args.map(String);
    if (input.env && typeof input.env === "object") spec.env = input.env;
    if (input.headers && typeof input.headers === "object") spec.headers = input.headers;
    if (input.insecure === true) spec.insecure = true;
    if (Array.isArray(input.roles) && input.roles.length > 0) spec.roles = input.roles.map(String);
    return D.mcpUserPut(spec as unknown as MCPUserServer) as T;
  }
  if (method === "DELETE" && seg[0] === "mcp" && seg[1] === "user" && seg.length === 3) {
    D.mcpUserDelete(decodeURIComponent(seg[2]));
    return { ok: true } as T;
  }
  if (method === "GET" && seg[0] === "mcp" && seg[1] === "tools" && seg.length === 2) {
    const pack = query.get("pack");
    const server = query.get("server");
    if (!pack || !server) throw new Error("missing pack/server query params");
    const tools = D.mcpToolsFor(pack, server);
    if (!tools) notFound(path);
    return tools as T;
  }
  if (method === "POST" && seg[0] === "mcp" && seg[3] === "refresh" && seg.length === 4) {
    return D.mcpRefresh(decodeURIComponent(seg[1]), decodeURIComponent(seg[2])) as T;
  }
  if (method === "GET" && seg[0] === "mcp" && seg[3] === "health" && seg.length === 4) {
    return D.mcpHealthFor(decodeURIComponent(seg[1]), decodeURIComponent(seg[2])) as T;
  }

  // ---- chat ----
  if (method === "POST" && path === "/chat") {
    const { taskID, text } = parseBody(body);
    if (!text) throw new Error("empty text");
    const id = Number(taskID);
    if (![...D.tasks, ...D.tasks2].some((t) => t.id === id)) throw new Error("unknown task");
    // Journal the human turn immediately (worker "main"), then land a mocked
    // assistant reply ~1.2s later — mockStreamSubscribe tails chatTails, so
    // both reach the UI through the same merge path as real SSE frames.
    D.chatTails.push({
      id: D.chatEventID(),
      task_id: id,
      worker: "main",
      kind: "user",
      summary: String(text),
      ts: new Date().toISOString(),
    });
    const replyText = String(text);
    setTimeout(() => {
      D.chatTails.push({
        id: D.chatEventID(),
        task_id: id,
        worker: "main",
        kind: "result",
        summary: `Mock reply: graph tools are wired for task #${id}. You asked: "${replyText.slice(0, 80)}"`,
        ts: new Date().toISOString(),
      });
    }, 1200);
    return { accepted: true, taskID: id } as T;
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
    worker: "worker-2",
    kind: "tool_use",
    tool: "grep",
    summary: `grep("timeout", "ci") #${tick}`,
    ts: new Date().toISOString(),
  }),
  (id, tick) => ({
    id,
    task_id: 41,
    worker: "worker-2",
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
  // Backlog = the task's scripted transcript PLUS any chat rows already in the
  // tail (activityFor is the same source the REST backlog serves, so the SSE
  // replay and a late subscriber can never diverge).
  const backlog = D.activityFor(taskID).filter((e) => e.id > after);
  let cursor = Math.max(after, ...backlog.map((e) => e.id));
  let tick = 0;
  let closed = false;
  const timers: ReturnType<typeof setTimeout>[] = [];

  // Replay the backlog in small batches, then flow the live tail.
  const timers2: ReturnType<typeof setTimeout>[] = [];
  backlog.forEach((e, i) => {
    timers.push(setTimeout(() => !closed && onEvent({ ...e, task_id: taskID }), 20 * (i + 1)));
  });

  const task = [...D.tasks, ...D.tasks2].find((t) => t.id === taskID);
  const startLive = Math.max(60, 20 * (backlog.length + 1));
  if (task?.running) {
    // Only RUNNING tasks emit the synthetic engine-loop verbs (a settled task's
    // stream stays quiet, like the real server's).
    for (let i = 0; i < 6; i++) {
      timers2.push(
        setTimeout(
          () => {
            if (closed) return;
            onLive?.();
            onEvent(liveVerbs[tick % liveVerbs.length](D.chatEventID(), tick++));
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
              id: D.chatEventID(),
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
  }

  // Chat tail poll: POST /chat appends rows to D.chatTails; emit anything the
  // subscriber has not seen yet, mirroring the server's live fan-out.
  const poll = setInterval(() => {
    if (closed) return;
    const fresh = D.chatTails.filter((e) => e.task_id === taskID && e.id > cursor);
    for (const e of fresh) {
      cursor = Math.max(cursor, e.id);
      onLive?.();
      onEvent({ ...e, task_id: taskID });
    }
  }, 600);
  timers2.push(poll);

  return {
    close() {
      closed = true;
      for (const t of [...timers, ...timers2]) clearTimeout(t);
    },
  };
}

// mockLogsSubscribe tails the mock log ring the way the server's SSE handler
// does: replay entries with seq > since, then flow a synthetic live tail. It
// fires onOverflow once mid-stream so the logs page exercises the
// slow-consumer drop → reconnect-with-since → replay-the-gap path.
export function mockLogsSubscribe(
  since: number,
  onLine: (e: LogLine) => void,
  onLive?: () => void,
  onOverflow?: () => void,
): MockStreamHandle {
  let cursor = since;
  let closed = false;
  const timers: ReturnType<typeof setTimeout>[] = [];

  // Replay the backlog in small batches (mirrors the server's flush-per-frame).
  const backlog = D.logRing.filter((e) => e.seq > since);
  backlog.forEach((e, i) => {
    timers.push(
      setTimeout(
        () => {
          if (closed) return;
          cursor = Math.max(cursor, e.seq);
          onLine({ ...e });
        },
        12 * (i + 1),
      ),
    );
  });

  const startLive = Math.max(400, 12 * (backlog.length + 1));
  for (let i = 0; i < 60; i++) {
    timers.push(
      setTimeout(
        () => {
          if (closed) return;
          const entry = D.logAppend();
          cursor = Math.max(cursor, entry.seq);
          onLive?.();
          onLine({ ...entry });
          // One slow-consumer sentinel at ~1/3 through the live burst.
          if (i === 20) onOverflow?.();
        },
        startLive + i * 700,
      ),
    );
  }

  return {
    close() {
      closed = true;
      for (const t of timers) clearTimeout(t);
    },
  };
}
