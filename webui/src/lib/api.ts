// Real backend client, ported from ARTEX's web/src/lib/api.ts (http<T> wrapper,
// sseUrl helper) and rewritten against the ARTEX-anything CP3 contract
// (docs/design/03-server-api.md). /api/* is proxied to the Go backend in dev
// (next.config rewrites) and served same-origin in production (static export
// embedded in `artex serve`).

import { MOCK } from "@/lib/mock/enabled";
import { mockHandle } from "@/lib/mock/handler";
import type {
  ActivityResponse,
  ApprovalDecisionInput,
  ApprovalDecisionResponse,
  ApprovalsResponse,
  AuthInitResponse,
  AuthLoginResponse,
  AuthMe,
  AuthState,
  ChatAccepted,
  ChatChannel,
  ChatSendInput,
  Conversation,
  ConversationActivityResponse,
  ConversationCreateInput,
  ConversationMessageAccepted,
  ConversationPatch,
  ConversationsResponse,
  EntitiesResponse,
  GlobalUsageResponse,
  GraphData,
  GraphNode,
  GraphOverview,
  Health,
  Intent,
  IntentControlResult,
  IntentMessageInput,
  IntentMessageResult,
  IntentsResponse,
  Job,
  JobAnswerInput,
  JobAnswerResult,
  JobCreated,
  JobCreateInput,
  JobsResponse,
  LlmConfig,
  MCPHealthCheck,
  MCPRegistryResponse,
  MCPToolsResponse,
  MCPUserServer,
  MCPUserServersResponse,
  PacksResponse,
  PasswordChange,
  Settings,
  SideQuestionCreated,
  SideQuestionCreateInput,
  Task,
  TaskCreateInput,
  TaskUsageResponse,
  Version,
} from "@/lib/types";

function getToken(): string | null {
  if (typeof window === "undefined") return null;
  return localStorage.getItem("artex_token");
}

export async function http<T>(path: string, init?: RequestInit): Promise<T> {
  if (MOCK) return mockHandle<T>(init?.method ?? "GET", path, init?.body ?? null);
  const token = getToken();
  // credentials:"include" carries the artex_token cookie on same-origin and
  // reverse-proxy deployments; the Bearer header is the fallback for clients
  // that hold only the localStorage token (server accepts either).
  const r = await fetch(`/api${path}`, {
    ...init,
    credentials: "include",
    headers: {
      ...(init?.body ? { "Content-Type": "application/json" } : {}),
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
      ...(init?.headers as Record<string, string> | undefined),
    },
  });
  if (r.status === 401) {
    if (typeof window !== "undefined") {
      localStorage.removeItem("artex_token");
      // biome-ignore lint/suspicious/noDocumentCookie: clearing the mirrored auth cookie on logout, same as ARTEX.
      document.cookie = "artex_token=; path=/; max-age=0";
      window.location.href = "/login";
    }
    throw new Error("unauthorized");
  }
  if (!r.ok) {
    const fallback = `${init?.method ?? "GET"} ${path}: ${r.status}`;
    let message = fallback;
    try {
      const payload = (await r.json()) as { error?: unknown };
      if (typeof payload.error === "string" && payload.error.trim()) {
        message = payload.error.trim();
      }
    } catch {
      // Keep the status-based fallback for empty or non-JSON error responses.
    }
    throw new Error(message);
  }
  if (r.status === 204) return undefined as T;
  return r.json();
}

// sseUrl builds a URL for Server-Sent Events streams.
//
// Production (static export embedded in `artex serve`): the Go backend serves
// the web UI *and* the SSE streams on the same port, so we default to a
// same-origin (relative) URL — reverse-proxy deploys keep working.
//
// Dev (next dev): SSE must NOT go through the Next.js `/api` rewrite — that
// proxy buffers the streamed response, so event frames never reach the browser.
// In dev only we connect straight to the Go backend on :8787, whose CORS is
// open. Override either default with NEXT_PUBLIC_SSE_BASE (set it to "" to
// force same-origin). Token is appended as ?token= because EventSource cannot
// set headers (server logs it as deprecated; cookies still win on resolution).
export function sseUrl(path: string): string {
  const base =
    process.env.NEXT_PUBLIC_SSE_BASE ??
    (process.env.NODE_ENV !== "production" && typeof window !== "undefined"
      ? `${window.location.protocol}//${window.location.hostname}:8787`
      : "");
  const token = getToken();
  const sep = path.includes("?") ? "&" : "?";
  return token ? `${base}${path}${sep}token=${encodeURIComponent(token)}` : `${base}${path}`;
}

const get = <T>(p: string) => http<T>(p);
const post = <T>(p: string, body?: unknown) =>
  http<T>(p, { method: "POST", body: body ? JSON.stringify(body) : undefined });
const put = <T>(p: string, body?: unknown) =>
  http<T>(p, { method: "PUT", body: body ? JSON.stringify(body) : undefined });
const patchHttp = <T>(p: string, body?: unknown) =>
  http<T>(p, { method: "PATCH", body: body ? JSON.stringify(body) : undefined });
const del = <T>(p: string, body?: unknown) =>
  http<T>(p, { method: "DELETE", body: body ? JSON.stringify(body) : undefined });

// streamQuery joins the SSE stream path's ?after= cursor with optional filter
// params (chat channel, intent node_id) in a stable order.
function streamQuery(after?: number, params?: Record<string, string>): string {
  const p = new URLSearchParams(params);
  if (after != null) p.set("after", String(after));
  const s = p.toString();
  return s ? `?${s}` : "";
}

// Go serializes nil slices as JSON null — coerce to [].
const arr = <T>(x: T[] | null | undefined): T[] => x ?? [];

export interface ActivityQuery {
  after?: number;
  kind?: string;
  limit?: number;
  worker?: string;
  detail?: boolean;
}

function activityQuery(q?: ActivityQuery): string {
  const p = new URLSearchParams();
  if (q?.after != null) p.set("after", String(q.after));
  if (q?.kind) p.set("kind", q.kind);
  if (q?.limit != null) p.set("limit", String(q.limit));
  if (q?.worker) p.set("worker", q.worker);
  if (q?.detail) p.set("detail", "1");
  const s = p.toString();
  return s ? `?${s}` : "";
}

export const api = {
  // ---- meta ----
  health: () => get<Health>("/health"),
  version: () => get<Version>("/version"),

  // ---- auth ----
  authInit: (password: string) => post<AuthInitResponse>("/auth/init", { password }),
  authLogin: (password: string) => post<AuthLoginResponse>("/auth/login", { password }),
  authPassword: (input: PasswordChange) => post<{ ok: boolean }>("/auth/password", input),
  authState: () => get<AuthState>("/auth/state"),
  authMe: () => get<AuthMe>("/auth/me"),

  // ---- tasks ----
  tasks: (query?: { status?: string; limit?: number }) => {
    const p = new URLSearchParams();
    if (query?.status) p.set("status", query.status);
    if (query?.limit != null) p.set("limit", String(query.limit));
    const s = p.toString();
    return get<{ tasks: Task[] }>(`/tasks${s ? `?${s}` : ""}`).then((r) => ({ tasks: arr(r.tasks) }));
  },
  task: (id: number) => get<Task>(`/tasks/${id}`),
  taskCreate: (input: TaskCreateInput) => post<Task>("/tasks", input),
  taskDelete: (id: number) => del<{ deleted: number }>(`/tasks/${id}`),
  taskCancel: (id: number) => post<{ canceling: number }>(`/tasks/${id}/cancel`),

  // ---- graph / data ----
  // Node/edge/entity ids are int64 on the wire (the server serializes Go
  // int64s as JSON numbers) — normalize to opaque strings at this boundary:
  // JS numbers lose precision above 2^53 and every consumer keys nodes by
  // string id (React Flow, the digest-collapse maps, ?node= deep links).
  taskGraph: (id: number) =>
    get<GraphData>(`/tasks/${id}/graph`).then((r) => ({
      nodes: arr(r.nodes).map((n) => ({ ...n, id: String(n.id) })),
      edges: arr(r.edges).map((e) => ({ ...e, from: String(e.from), to: String(e.to) })),
    })),
  taskNode: (id: number, nodeID: string) =>
    get<GraphNode>(`/tasks/${id}/nodes/${encodeURIComponent(nodeID)}`).then((n) => ({
      ...n,
      id: String(n.id),
    })),
  taskEntities: (id: number) =>
    get<EntitiesResponse>(`/tasks/${id}/entities`).then((r) => ({
      entities: arr(r.entities).map((e) => ({ ...e, id: String(e.id) })),
    })),
  taskOverview: (id: number) => get<GraphOverview>(`/tasks/${id}/overview`),

  // ---- activity ----
  taskActivity: (id: number, query?: ActivityQuery) =>
    get<ActivityResponse>(`/tasks/${id}/activity${activityQuery(query)}`).then((r) => ({
      activity: arr(r.activity).map((e) => (e.node_id == null ? e : { ...e, node_id: String(e.node_id) })),
    })),
  // SSE stream paths (open via sseUrl() — EventSource can't set headers).
  taskActivityStreamPath: (id: number, after?: number, nodeID?: string) =>
    `/api/tasks/${id}/activity/stream${streamQuery(after, nodeID ? { node_id: nodeID } : undefined)}`,
  taskChatStreamPath: (id: number, channel: ChatChannel = "main", after?: number) =>
    `/api/tasks/${id}/chat/stream${streamQuery(after, { channel })}`,

  // ---- usage ----
  taskUsage: (id: number) => get<TaskUsageResponse>(`/tasks/${id}/usage`),
  usage: () => get<GlobalUsageResponse>("/usage"),

  // ---- approvals ----
  approvalsPending: () => get<ApprovalsResponse>("/approvals/pending").then((r) => ({ approvals: arr(r.approvals) })),
  approvalDecide: (id: number, input: ApprovalDecisionInput) =>
    post<ApprovalDecisionResponse>(`/approvals/${id}/decide`, input),

  // ---- packs ----
  packs: (validate?: boolean) =>
    get<PacksResponse>(`/packs${validate ? "?validate=1" : ""}`).then((r) => ({ packs: arr(r.packs) })),

  // ---- jobs ----
  jobCreate: (input: JobCreateInput) => post<JobCreated>("/jobs", input),
  jobsList: () => get<JobsResponse>("/jobs").then((r) => ({ jobs: arr(r.jobs) })),
  job: (id: string) => get<Job>(`/jobs/${encodeURIComponent(id)}`),
  // Answer one interactive interview question (surveyor blocks on it). 200 =
  // accepted, the interview continues; answering the same index again is a 409.
  jobAnswer: (id: string, input: JobAnswerInput) =>
    post<JobAnswerResult>(`/jobs/${encodeURIComponent(id)}/answers`, input),

  // ---- chat ----
  chatSend: (input: ChatSendInput) => post<ChatAccepted>("/chat", input),

  // ---- settings ----
  settingsGet: () => get<Settings>("/settings"),
  settingsPut: (workers: number) => put<Settings>("/settings", { workers }),

  // ---- intent supervision ----
  // GET /tasks/:id/intents → intent ids are int64 on the wire; node ids are
  // also int64 but arrive as decimal strings in activity rows — the sessions
  // view bridges them with String(intent.id). Keep the numeric id here.
  taskIntents: (id: number) => get<IntentsResponse>(`/tasks/${id}/intents`).then((r) => ({ intents: arr(r.intents) })),
  intentPause: (id: number, intentID: number) => post<IntentControlResult>(`/tasks/${id}/intents/${intentID}/pause`),
  intentResume: (id: number, intentID: number) => post<IntentControlResult>(`/tasks/${id}/intents/${intentID}/resume`),
  intentMessage: (id: number, intentID: number, input: IntentMessageInput) =>
    post<IntentMessageResult>(`/tasks/${id}/intents/${intentID}/messages`, input),

  // ---- conversations (standalone chats with the builtin agent identities) ----
  conversations: (agentKey?: string) =>
    get<ConversationsResponse>(`/conversations${agentKey ? `?agent_key=${encodeURIComponent(agentKey)}` : ""}`).then(
      (r) => ({ conversations: arr(r.conversations) }),
    ),
  conversation: (id: number) => get<Conversation>(`/conversations/${id}`),
  conversationCreate: (input: ConversationCreateInput) => post<Conversation>("/conversations", input),
  conversationPatch: (id: number, patch: ConversationPatch) => patchHttp<Conversation>(`/conversations/${id}`, patch),
  conversationDelete: (id: number) => del<{ deleted: number }>(`/conversations/${id}`),
  conversationMessage: (id: number, text: string) =>
    post<ConversationMessageAccepted>(`/conversations/${id}/messages`, { text }),
  conversationStop: (id: number) => post<{ stopped: boolean }>(`/conversations/${id}/stop`),
  // Paged replay; detail blobs lazy via ?detail=1 (mirrors the task activity
  // endpoint's lazy-detail pattern).
  conversationActivity: (id: number, query?: { after?: number; before?: number; detail?: boolean }) => {
    const p = new URLSearchParams();
    if (query?.after != null) p.set("after", String(query.after));
    if (query?.before != null) p.set("before", String(query.before));
    if (query?.detail) p.set("detail", "1");
    const s = p.toString();
    return get<ConversationActivityResponse>(`/conversations/${id}/activity${s ? `?${s}` : ""}`).then((r) => ({
      activity: arr(r.activity),
      has_more: r.has_more ?? false,
    }));
  },
  // SSE stream path (open via sseUrl()).
  conversationStreamPath: (id: number) => `/api/conversations/${id}/stream`,

  // ---- side questions ----
  sideQuestionCreate: (input: SideQuestionCreateInput) => post<SideQuestionCreated>("/side-questions", input),
  sideQuestionCancel: (id: string) => post<{ cancelled: boolean }>(`/side-questions/${id}/cancel`),
  // SSE stream path (open via sseUrl()).
  sideQuestionStreamPath: (id: string) => `/api/side-questions/${id}/stream`,

  // ---- llm config ----
  llmGet: () => get<LlmConfig>("/llm"),
  llmPut: (input: LlmConfig) => http<LlmConfig>("/llm", { method: "PUT", body: JSON.stringify(input) }),

  // ---- mcp registry ----
  // `pack` accepts the canonical pack.yaml name or the bundle directory (the
  // server's dual resolution, same as POST /api/tasks).
  mcpRegistry: () => get<MCPRegistryResponse>("/mcp").then((r) => ({ servers: arr(r.servers) })),
  mcpTools: (pack: string, server: string) =>
    get<MCPToolsResponse>(`/mcp/tools?pack=${encodeURIComponent(pack)}&server=${encodeURIComponent(server)}`),
  mcpRefresh: (pack: string, server: string) =>
    post<MCPToolsResponse>(`/mcp/${encodeURIComponent(pack)}/${encodeURIComponent(server)}/refresh`),
  mcpHealth: (pack: string, server: string) =>
    get<MCPHealthCheck>(`/mcp/${encodeURIComponent(pack)}/${encodeURIComponent(server)}/health`),

  // ---- mcp user servers ----
  // User-level declarations live outside any pack; the name is the identity
  // (in the URL), the body is the full spec (upsert). ${VAR} templates go over
  // the wire verbatim — interpolation is server-side at connect time.
  mcpUserList: () => get<MCPUserServersResponse>("/mcp/user").then((r) => ({ servers: arr(r.servers) })),
  mcpUserPut: (name: string, spec: MCPUserServer) =>
    http<MCPUserServer>(`/mcp/user/${encodeURIComponent(name)}`, {
      method: "PUT",
      body: JSON.stringify(spec),
    }),
  mcpUserDelete: (name: string) => del<void>(`/mcp/user/${encodeURIComponent(name)}`),

  // ---- server logs ----
  // SSE stream path (open via sseUrl() — EventSource can't set headers). The
  // browser re-sends Last-Event-ID on auto-reconnect; the server lets it win
  // over ?since=.
  logsStreamPath: (since?: number) => `/api/logs/stream${since != null ? `?since=${since}` : ""}`,
};

export const MOCK_ENABLED = MOCK;
