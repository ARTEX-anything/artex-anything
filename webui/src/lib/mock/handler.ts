// Mock router: maps (method, path) to the fixtures in lib/mock/data — a light,
// msw-free port of ARTEX's lib/mock pattern. Only the CP3 routes are handled;
// an unmatched route throws so callers surface bugs instead of silently
// rendering empty states. Reached via api.ts's http() when ?mock=1 (or
// NEXT_PUBLIC_MOCK=1); component tests import mockHandle directly.

import type {
  ConversationEvent,
  Event,
  LogLine,
  MCPUserServer,
  SideQuestionStreamEvent,
  StreamEvent,
  Task,
} from "@/lib/types";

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

// allTasks is every fixture task — GET /tasks merges both stages (D.tasks2 is
// the C3 story), so the per-id routes must resolve from the same union or
// task-detail 404s for tasks that only exist there.
const allTasks = (): Task[] => [...D.tasks2, ...D.tasks];

export async function mockHandle<T>(method: string, rawPath: string, body: Body): Promise<T> {
  await delay();
  const [path, queryString] = rawPath.split("?");
  const query = new URLSearchParams(queryString ?? "");
  const seg = path.split("/").filter(Boolean);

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
    // Same total comparator as the server's manager.Tasks (task ids restart
    // per pack, so id alone ties across packs): created_at desc → pack asc →
    // id desc. Consumers (dashboard newest = tasks[0]) rely on the order.
    list.sort((a, b) => {
      const ta = Date.parse(a.created_at);
      const tb = Date.parse(b.created_at);
      if (ta !== tb) return tb - ta;
      if (a.pack !== b.pack) return a.pack < b.pack ? -1 : 1;
      return b.id - a.id;
    });
    if (limit > 0) list = list.slice(0, limit);
    return { tasks: list } as T;
  }
  if (method === "GET" && seg[0] === "tasks" && seg.length === 2) {
    const id = Number(seg[1]);
    const task = allTasks().find((t) => t.id === id);
    if (!task) notFound(path);
    return task as T;
  }
  if (method === "DELETE" && seg[0] === "tasks" && seg.length === 2) {
    const id = Number(seg[1]);
    const task = allTasks().find((t) => t.id === id);
    if (!task) notFound(path);
    if (task.running) throw new Error("task is running; cancel it first");
    D.tasks.splice(D.tasks.indexOf(task), 1);
    return { deleted: id } as T;
  }
  if (method === "POST" && seg[0] === "tasks" && seg[2] === "cancel") {
    const id = Number(seg[1]);
    const task = allTasks().find((t) => t.id === id);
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
  // POST /jobs/{id}/answers — record one interactive interview answer (the
  // surveyor continues with it). Repeat answers for the same index throw,
  // which api.ts surfaces as the contract's 409 text.
  if (method === "POST" && seg[0] === "jobs" && seg[2] === "answers" && seg.length === 3) {
    const input = parseBody(body);
    const index = Number(input.index);
    if (!Number.isInteger(index) || index < 1) throw new Error("index must be a positive integer");
    const answer = String(input.answer ?? "").trim();
    if (!answer) throw new Error("answer must not be empty");
    D.jobAnswer(seg[1], index, answer);
    return { accepted: true } as T;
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

  // ---- chat (HITL channels: main | planner) ----
  if (method === "POST" && path === "/chat") {
    const { taskID, text, channel } = parseBody(body);
    if (!text) throw new Error("empty text");
    const id = Number(taskID);
    if (![...D.tasks, ...D.tasks2].some((t) => t.id === id)) throw new Error("unknown task");
    const ch = channel === "planner" ? "planner" : "main";
    if (ch === "planner" && !D.tasks.find((t) => t.id === id)?.running) {
      throw new Error("planner channel requires a live run; start the task first");
    }
    // Journal the human turn immediately (worker "main" or "planner"), then
    // land a mocked reply ~1.2s later — mockStreamSubscribe tails chatTails,
    // so both reach the UI through the same merge path as real SSE frames.
    D.chatTails.push({
      id: D.chatEventID(),
      task_id: id,
      worker: ch,
      kind: "user",
      summary: String(text),
      ts: new Date().toISOString(),
    });
    const replyText = String(text);
    setTimeout(() => {
      D.chatTails.push({
        id: D.chatEventID(),
        task_id: id,
        worker: ch,
        kind: "result",
        summary: `Mock reply (${ch} channel) for task #${id}. You asked: "${replyText.slice(0, 80)}"`,
        ts: new Date().toISOString(),
      });
    }, 1200);
    return { accepted: true, taskID: id, channel: ch } as T;
  }

  // ---- settings ----
  if (method === "GET" && path === "/settings") return { ...D.settings } as T;
  if (method === "PUT" && path === "/settings") {
    const input = parseBody(body);
    const workers = Number(input.workers);
    if (!Number.isInteger(workers) || workers < 0) throw new Error("workers must be >= 0 (0 = follow pack tuning)");
    D.settings.workers = workers;
    return { ...D.settings } as T;
  }

  // ---- intent supervision ----
  if (method === "GET" && seg[0] === "tasks" && seg[2] === "intents" && seg.length === 3) {
    return { intents: D.intentsFor(Number(seg[1])) } as T;
  }
  if (method === "POST" && seg[0] === "tasks" && seg[2] === "intents" && seg.length === 5 && seg[4] === "pause") {
    const taskID = Number(seg[1]);
    const intent = D.findIntent(taskID, seg[3]);
    if (!intent.live) throw new Error("intent holds no live work (pause refused)");
    D.intentSetState(taskID, intent.id, { state: "paused", live: false });
    return { id: seg[3], state: "paused" } as T;
  }
  if (method === "POST" && seg[0] === "tasks" && seg[2] === "intents" && seg.length === 5 && seg[4] === "resume") {
    const taskID = Number(seg[1]);
    const intent = D.findIntent(taskID, seg[3]);
    if (intent.state !== "paused") throw new Error("intent is not paused (resume refused)");
    D.intentSetState(taskID, intent.id, { state: "open", live: false });
    return { id: seg[3], state: "open" } as T;
  }
  if (method === "POST" && seg[0] === "tasks" && seg[2] === "intents" && seg.length === 5 && seg[4] === "messages") {
    const taskID = Number(seg[1]);
    const intent = D.findIntent(taskID, seg[3]);
    const input = parseBody(body);
    const message = String(input.message ?? "").trim();
    if (!message) throw new Error("message must not be empty");
    if (!input.request_id) throw new Error("request_id is required");
    // The contract: messages are valid ONLY while paused (409 otherwise).
    if (intent.state !== "paused") throw new Error("only a paused intent accepts messages; pause it first");
    D.intentSetState(taskID, intent.id, { state: "running", live: true });
    D.intentJournal(taskID, intent.id, message);
    return { id: seg[3], state: "running", accepted: true, request_id: String(input.request_id) } as T;
  }

  // ---- conversations (standalone chats with the builtin agent identities) ----
  if (method === "GET" && path === "/conversations") {
    const agentKey = query.get("agent_key");
    const list = agentKey ? D.conversations.filter((c) => c.agent_key === agentKey) : D.conversations;
    return { conversations: list } as T;
  }
  if (method === "POST" && path === "/conversations") {
    const input = parseBody(body);
    const agentKey = String(input.agent_key ?? "");
    if (!["planner", "mainagent", "worker"].includes(agentKey)) throw new Error(`unknown agent_key ${agentKey}`);
    // Blank titles default server-side (conversations.go defaultConversationTitle).
    const title = String(input.title ?? "").trim() || "New conversation";
    return D.conversationCreate(agentKey, title) as T;
  }
  if (method === "GET" && seg[0] === "conversations" && seg.length === 2) {
    const conv = D.conversations.find((c) => c.id === Number(seg[1]));
    if (!conv) notFound(path);
    return conv as T;
  }
  if (method === "PATCH" && seg[0] === "conversations" && seg.length === 2) {
    const conv = D.conversations.find((c) => c.id === Number(seg[1]));
    if (!conv) notFound(path);
    const input = parseBody(body);
    if (typeof input.title === "string") {
      if (!input.title.trim()) throw new Error("title must not be empty");
      conv.title = input.title.trim();
    }
    if (typeof input.pinned === "boolean") {
      conv.pinned = input.pinned;
      if (conv.pinned) conv.pinned_at = new Date().toISOString();
      else delete conv.pinned_at;
    }
    conv.updated_at = new Date().toISOString();
    return conv as T;
  }
  if (method === "DELETE" && seg[0] === "conversations" && seg.length === 2) {
    const conv = D.conversations.find((c) => c.id === Number(seg[1]));
    if (!conv) notFound(path);
    D.conversations.splice(D.conversations.indexOf(conv), 1);
    D.convActivity.delete(conv.id);
    return { deleted: conv.id } as T;
  }
  if (method === "POST" && seg[0] === "conversations" && seg[2] === "messages" && seg.length === 3) {
    const conv = D.conversations.find((c) => c.id === Number(seg[1]));
    if (!conv) notFound(path);
    const input = parseBody(body);
    const text = String(input.text ?? "").trim();
    if (!text) throw new Error("text is required");
    if (conv.running) throw new Error("a turn is already in flight for this conversation");
    D.conversationReply(conv.id, text);
    return { accepted: true, id: conv.id } as T;
  }
  if (method === "POST" && seg[0] === "conversations" && seg[2] === "stop" && seg.length === 3) {
    const conv = D.conversations.find((c) => c.id === Number(seg[1]));
    if (!conv) notFound(path);
    D.conversationStop(conv.id);
    return { stopped: true } as T;
  }
  if (method === "GET" && seg[0] === "conversations" && seg[2] === "activity" && seg.length === 3) {
    const id = Number(seg[1]);
    if (!D.conversations.some((c) => c.id === id) && !D.convActivity.has(id)) notFound(path);
    const rows = D.convActivity.get(id) ?? [];
    const after = Number(query.get("after") ?? 0);
    const before = Number(query.get("before") ?? 0);
    let page = rows.filter((e) => e.id > after);
    if (before > 0) page = page.filter((e) => e.id < before);
    const withDetail = query.get("detail") === "1";
    const activity = page.map((e) => (withDetail ? e : { ...e, detail: undefined }));
    return { activity, has_more: false } as T;
  }

  // ---- side questions ----
  if (method === "POST" && path === "/side-questions") {
    const input = parseBody(body);
    const question = String(input.question ?? "").trim();
    if (!question) throw new Error("question is required");
    const parent = (input.parent ?? {}) as Record<string, unknown>;
    const type = String(parent.type ?? "");
    const id = Number(parent.id ?? 0);
    const parentKey = `${type}:${parent.task_id ?? ""}:${id}`;
    const req = D.sideQuestionCreate(parentKey, question);
    return {
      request: {
        id: req.id,
        parent: { type, id },
        question,
        state: "running",
        created_at: new Date(req.createdAt).toISOString(),
      },
    } as T;
  }
  if (method === "POST" && seg[0] === "side-questions" && seg[2] === "cancel" && seg.length === 3) {
    D.sideQuestionCancel(seg[1]);
    return { cancelled: true } as T;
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

// StreamFilter mirrors the sessions view's per-channel narrowing (the server's
// chat stream filter / ?node_id= filter).
export interface MockStreamFilter {
  channel?: "main" | "planner";
  nodeID?: string;
}

// liveVerbsFor: the synthetic engine-loop verbs, shaped to survive the
// subscriber's filter — a channel subscriber must receive rows on its own
// worker, a node subscriber rows on its own node (the real server filters
// server-side; the mock just emits matching rows).
function liveVerbsFor(filter: MockStreamFilter | undefined): Array<(id: number, tick: number) => StreamEvent> {
  const worker = filter?.channel ?? "worker-2";
  const nodeID = filter?.nodeID;
  const base = nodeID != null ? { node_id: nodeID } : {};
  return [
    (id, tick) => ({
      id,
      task_id: 41,
      ...base,
      worker,
      kind: "tool_use",
      tool: "grep",
      summary: `grep("timeout", "ci") #${tick}`,
      ts: new Date().toISOString(),
    }),
    (id, tick) => ({
      id,
      task_id: 41,
      ...base,
      worker,
      kind: "tool_result",
      tool: "grep",
      summary: `1 match in the test job #${tick}`,
      ts: new Date().toISOString(),
    }),
    (id, tick) => ({
      id,
      task_id: 41,
      ...base,
      worker,
      kind: "result",
      summary: `Interim summary #${tick}: the flakiness clusters in the shard runner.`,
      ts: new Date().toISOString(),
    }),
  ];
}

// streamFilterMatches applies the subscriber's filter to one row (backlog and
// chat-tail frames alike), mirroring the server-side WHERE clauses: a channel
// is an exact worker match (server/chat.go), a node filter an exact node_id
// match (server/activity.go).
function streamFilterMatches(e: Event, filter: MockStreamFilter | undefined): boolean {
  if (filter?.channel) return e.worker === filter.channel;
  if (filter?.nodeID != null) return e.node_id === filter.nodeID;
  return true;
}

export function mockStreamSubscribe(
  taskID: number,
  after: number,
  onEvent: (e: StreamEvent) => void,
  onLive?: () => void,
  filter?: MockStreamFilter,
): MockStreamHandle {
  // Backlog = the task's scripted transcript PLUS any chat rows already in the
  // tail (activityFor is the same source the REST backlog serves, so the SSE
  // replay and a late subscriber can never diverge), narrowed by the filter
  // exactly like the server-side stream would.
  const backlog = D.activityFor(taskID).filter((e) => e.id > after && streamFilterMatches(e, filter));
  let cursor = Math.max(after, ...backlog.map((e) => e.id));
  const liveVerbs = liveVerbsFor(filter);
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

  // Chat tail poll: POST /chat and the intent-message flow append rows to
  // D.chatTails; emit anything the subscriber has not seen yet (and the filter
  // admits), mirroring the server's live fan-out.
  const poll = setInterval(() => {
    if (closed) return;
    const fresh = D.chatTails.filter((e) => e.task_id === taskID && e.id > cursor && streamFilterMatches(e, filter));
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

// mockConversationSubscribe: the conversation stream's mock twin — replay the
// conversation's rows after `after`, then poll convActivity for new rows (POST
// .../messages appends through conversationReply) so the transcript updates
// through the same merge path as real SSE frames.
export function mockConversationSubscribe(
  conversationID: number,
  after: number,
  onEvent: (e: ConversationEvent) => void,
  onLive?: () => void,
): MockStreamHandle {
  let cursor = after;
  let closed = false;
  const timers: ReturnType<typeof setTimeout>[] = [];

  const replay = (D.convActivity.get(conversationID) ?? []).filter((e) => e.id > after);
  replay.forEach((e, i) => {
    timers.push(
      setTimeout(
        () => {
          if (closed) return;
          cursor = Math.max(cursor, e.id);
          onLive?.();
          onEvent({ ...e });
        },
        15 * (i + 1),
      ),
    );
  });

  const poll = setInterval(() => {
    if (closed) return;
    const fresh = (D.convActivity.get(conversationID) ?? []).filter((e) => e.id > cursor);
    for (const e of fresh) {
      cursor = Math.max(cursor, e.id);
      onLive?.();
      onEvent({ ...e });
    }
  }, 500);

  return {
    close() {
      closed = true;
      clearInterval(poll);
      for (const t of timers) clearTimeout(t);
    },
  };
}

// mockSideQuestionSubscribe: replays the lifecycle events already recorded on
// the request, then flows the remaining ones live (started → snapshot_taken →
// answered, or a terminal cancel/timeout). Frames mirror the server's
// sideq.Event JSON: {seq, kind, answer?, error?, at}.
export function mockSideQuestionSubscribe(id: string, onEvent: (e: SideQuestionStreamEvent) => void): MockStreamHandle {
  let closed = false;
  let seq = 0;
  const timers: ReturnType<typeof setTimeout>[] = [];

  const emit = (req: D.MockSideQuestion) => {
    seq += 1;
    onEvent({
      seq,
      kind: req.status === "answered" ? "answer_done" : req.status,
      ...(req.status === "answered" ? { answer: req.answer } : {}),
      ...(req.error ? { error: req.error } : {}),
      at: new Date().toISOString(),
    });
  };

  let lastEmitted: D.MockSideQuestion["status"] | null = null;
  const poll = setInterval(() => {
    if (closed) return;
    const req = D.sideQuestions.get(id);
    if (!req) return;
    if (req.status !== lastEmitted) {
      lastEmitted = req.status;
      emit(req);
    }
  }, 250);
  timers.push(poll);

  return {
    close() {
      closed = true;
      clearInterval(poll);
      for (const t of timers) clearTimeout(t);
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
