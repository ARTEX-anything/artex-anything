// Domain types for the ARTEX-anything server API (CP3 contract).
//
// Field names mirror the server's JSON exactly (docs/design/03-server-api.md) —
// snake_case as serialized by Go. Do not rename to camelCase; the api client
// passes these through verbatim.

// ── Auth ──────────────────────────────────────────────────────────────────────

export interface AuthInitResponse {
  initialized: boolean;
  token: string;
  expires_at: string;
}

export interface AuthLoginResponse {
  token: string;
  expires_at: string;
}

export interface AuthState {
  initialized: boolean;
}

export interface AuthMe {
  authenticated: boolean;
}

export interface PasswordChange {
  current: string;
  new: string;
}

// ── Tasks ─────────────────────────────────────────────────────────────────────

export type TaskStatus = string; // pack-defined; engine-settled values include done/error/stopped

export type TaskResultReason =
  | "goal_met"
  | "max_turns"
  | "timeout"
  | "error"
  | "stopped"
  | "budget_exhausted"
  | "interrupted";

export interface TaskResult {
  reason: TaskResultReason;
  goals_met: number;
  goals_total: number;
  intents_done: number;
  intents_failed: number;
  facts: number;
  findings: number;
  duration_ms: number;
}

export interface Task {
  id: number;
  pack: string;
  goal: string;
  description: string;
  status: TaskStatus;
  created_at: string;
  running: boolean;
  result?: TaskResult;
}

export interface TaskCreateInput {
  pack: string;
  goal?: string;
  description?: string;
  workdir?: string;
}

// ── Graph / data ──────────────────────────────────────────────────────────────

// Reserved node kinds; packs may add extras — treat `kind` as open.
export type NodeKind = "goal" | "intent" | "fact" | "finding" | "hint" | "digest" | (string & {});

// Node/edge ids are int64 on the wire (decimal integers); api.ts normalizes
// them to opaque strings at the client boundary (JS numbers lose precision
// above 2^53, and every consumer — React Flow, the digest-collapse maps —
// keys nodes by string id).
export interface GraphNode {
  id: string;
  kind: NodeKind;
  state: string;
  priority: number;
  owner?: string;
  origin?: string;
  // Payload is pack-defined JSON — kept open. Historically a JSON string or an
  // object; consumers parse defensively (see exploration-graph nodeSummary).
  payload: unknown;
  created_at: string;
  updated_at: string;
}

export type EdgeRel = "spawns" | "derived_from" | "yields" | "proves" | "covers" | (string & {});

export interface GraphEdge {
  from: string;
  rel: EdgeRel;
  to: string;
}

export interface GraphData {
  nodes: GraphNode[];
  edges: GraphEdge[];
}

export interface Entity {
  // int64 on the wire, normalized to a string like node ids (see GraphNode).
  id: string;
  type: string;
  payload: unknown;
}

export interface EntitiesResponse {
  entities: Entity[];
}

// graphtools graph_overview payload (windows with honest totals, metrics
// coverage) — pack-defined shape, kept open.
export type GraphOverview = Record<string, unknown>;

// ── Activity & SSE ────────────────────────────────────────────────────────────

export type EventKind =
  | "round"
  | "intent"
  | "claim"
  | "tool_use"
  | "tool_result"
  | "usage"
  | "result"
  | "sweep"
  | "hint"
  | "error"
  | "approval"
  | "user";

// Worker values: planner | main | worker-N | engine (pack extras possible).
export type Worker = "planner" | "main" | "engine" | (string & {});

// One engine-loop event == one persisted activity row. `detail` is omitted
// from SSE frames; request it via GET /tasks/:id/activity?detail=1.
export interface Event {
  id: number;
  task_id: number;
  // int64 on the wire, normalized to a string like GraphNode.id.
  node_id?: string;
  worker: Worker;
  kind: EventKind;
  tool?: string;
  summary: string;
  detail?: string;
  is_error?: boolean;
  ts: string;
}

export interface ActivityResponse {
  activity: Event[];
}

// A slow SSE consumer is dropped with a sentinel frame whose kind is
// "__overflow__" — not a persisted activity row. The transport layer (hook)
// reconnects on it; consumers never store it.
export type OverflowKind = "__overflow__";

export interface StreamEvent extends Omit<Event, "kind"> {
  kind: EventKind | OverflowKind;
}

// ── Usage ─────────────────────────────────────────────────────────────────────

// One by_worker_split bucket (store.TokenSplit on the wire). The Go struct
// carries NO json tags today, so encoding/json emits the field names verbatim —
// "Input"/"Output"/"CacheRead" — while docs/design/03-server-api.md specifies
// lowercase "input"/"output"/"cache_read". Read both key styles through
// tokenSplitOf() (format.ts); never index a raw style directly, so the UI
// keeps working whichever way the server settles.
export interface TokenSplit {
  input?: number;
  output?: number;
  cache_read?: number;
  Input?: number;
  Output?: number;
  CacheRead?: number;
}

export interface UsageTotals {
  input_tokens: number;
  output_tokens: number;
  cache_read_tokens: number;
  by_worker: Record<string, number>;
  by_model: Record<string, number>;
  // Per-role input/output/cache-read breakdown (landed with honest
  // metering). The server marshals it on every usage response today
  // (usageDTO has no omitempty), but keep it optional so ledgers predating
  // the split stay typable.
  by_worker_split?: Record<string, TokenSplit>;
  // Rows whose provider never reported input tokens (unknown, not free).
  input_unreported?: number;
}

export interface TaskUsageResponse extends UsageTotals {}

export interface GlobalUsageResponse {
  tasks: Record<string, UsageTotals>;
  total: UsageTotals;
}

// ── Approvals ─────────────────────────────────────────────────────────────────

export type ApprovalStatus = "pending" | "approved" | "denied";

export interface Approval {
  id: number;
  task_id: number;
  tool: string;
  // The server serializes a JSON-encoded STRING here (approvalDTO.Input is a
  // Go string), the mock an object — render defensively (stringify only when
  // it is not already a string, see approvalsInputText in the approvals page).
  input: unknown;
  status: ApprovalStatus;
  reason?: string;
  created_at: string;
  timeout_at: string;
}

export interface ApprovalsResponse {
  approvals: Approval[];
}

export interface ApprovalDecisionInput {
  approve: boolean;
  reason?: string;
}

export interface ApprovalDecisionResponse {
  decided: number;
  approved: boolean;
}

// ── Packs ─────────────────────────────────────────────────────────────────────

export interface PackInfo {
  // `name` is the pack.yaml identity (canonical for POST /api/tasks and the
  // verify job); `dir` is the PacksDir entry name it was loaded from.
  dir: string;
  name: string;
  version: string;
  description?: string;
  keywords?: string[];
  // Present only on GET /api/packs?validate=1 (on-demand validation).
  valid?: boolean;
  problems?: string[];
}

export interface PacksResponse {
  packs: PackInfo[];
}

// ── Jobs (wizard / interview / verify) ────────────────────────────────────────

// GET /api/jobs serves the whole table newest-first, so the packs page can
// restore job history after a refresh instead of holding a single in-memory
// selection (the old single-job poll lost everything but the current job).
export type JobKind = "wizard" | "interview" | "verify";
export type JobStatus = "pending" | "running" | "done" | "failed";

// One interactive interview question (POST /api/jobs/{id}/answers answers it).
// The surveyor BLOCKS on a "pending" question — the job stays running (and the
// packs page keeps its 3s poll) until the surveyor's answer arrives. `why` is
// the surveyor's rationale for asking; `answered_at` is null until answered.
export type JobQuestionStatus = "pending" | "answered" | "abstained";

export interface JobQuestion {
  index: number;
  question: string;
  why: string;
  status: JobQuestionStatus;
  answer: string;
  answered_at: string | null;
}

export interface Job {
  id: string;
  kind: JobKind;
  status: JobStatus;
  created_at: string;
  params?: Record<string, unknown>;
  error?: string;
  log: string[];
  result?: unknown;
  // Interactive interview questions; present on interview jobs once the LLM
  // surveyor starts asking (pending entries appear while the job runs).
  questions?: JobQuestion[];
}

// Body of POST /api/jobs/{id}/answers — 200 means the surveyor accepted the
// answer and continues; a repeat answer for the same index is a 409.
export interface JobAnswerInput {
  index: number;
  answer: string;
}

export interface JobAnswerResult {
  accepted: boolean;
}

export interface JobsResponse {
  jobs: Job[];
}

// `overwrite: true` regenerates a pack that already exists in PacksDir
// (wizard/interview); absent/false fails the generation instead.
export interface JobCreateInput {
  kind: JobKind;
  params: Record<string, unknown>;
}

export interface JobCreated {
  id: string;
  kind: JobKind;
  status: JobStatus;
}

// ── Chat (HITL channels) ──────────────────────────────────────────────────────

// Channel picks which live channel a human turn goes to: "main" (default) is
// the HITL main-role conversation; "planner" talks to the task planner
// (journalled as worker="planner", delivered as a hint to the live run).
export type ChatChannel = "main" | "planner";

export interface ChatSendInput {
  taskID: number;
  text: string;
  channel?: ChatChannel;
}

export interface ChatAccepted {
  accepted: boolean;
  taskID: number;
  channel?: ChatChannel;
}

// ── Settings (GET/PUT /api/settings) ──────────────────────────────────────────

// Workers is the concurrent worker count applied to tasks started after the
// change. 0 = "follow the pack's tuning.workers" (the stored sentinel).
export interface Settings {
  workers: number;
}

// ── Intent supervision (GET /tasks/:id/intents, pause/resume/messages) ───────

// One superviseable intent. `state` is the graph node state (open/running/
// paused/done/…); `live` is the authoritative "a worker holds live registered
// work on this right now" flag from the current run. id is int64 on the wire —
// kept as a number like other activity ids; the node_id stream filter takes
// its decimal string form.
export interface Intent {
  id: number;
  summary: string;
  state: string;
  owner?: string;
  priority: number;
  live: boolean;
}

export interface IntentsResponse {
  intents: Intent[];
}

export interface IntentControlResult {
  id: number;
  state: string;
}

// POST .../intents/:iid/messages — valid ONLY while the intent is paused; the
// detached run resumes it with the message. request_id dedups retries (409 on
// a duplicate).
export interface IntentMessageInput {
  message: string;
  request_id: string;
}

export interface IntentMessageResult extends IntentControlResult {
  accepted: boolean;
  request_id: string;
}

// ── Conversations (standalone chats with the builtin agent identities) ───────

// AgentKey is one of the three builtin identities a standalone conversation
// may bind to — the conversation runs the generic chat agent with that role's
// prompts, not the autonomous loop.
export type AgentKey = "planner" | "mainagent" | "worker";

export interface Conversation {
  id: number;
  agent_key: AgentKey | (string & {});
  title: string;
  pinned: boolean;
  pinned_at?: string;
  created_at: string;
  updated_at: string;
  // Present while a turn is in flight (best-effort; the UI also tracks its
  // own optimistic in-flight state after POST messages).
  running?: boolean;
}

export interface ConversationsResponse {
  conversations: Conversation[];
}

export interface ConversationCreateInput {
  agent_key: AgentKey;
  title?: string;
}

export interface ConversationPatch {
  title?: string;
  pinned?: boolean;
}

// One recorded conversation step (human message or an agent execution step).
// Same shape family as the task activity Event but conversation-scoped: no
// task_id, and the timestamp column is created_at. Detail is omitted from
// stream frames; requested with the activity endpoint (?detail=1).
export interface ConversationEvent {
  id: number;
  worker?: Worker;
  kind?: EventKind | (string & {});
  tool?: string;
  is_error?: boolean;
  summary: string;
  detail?: string;
  created_at: string;
}

export interface ConversationActivityResponse {
  activity: ConversationEvent[];
  // Present when older pages remain above the requested window (paged replay
  // with ?before=).
  has_more?: boolean;
}

export interface ConversationMessageAccepted {
  accepted: boolean;
  id: number;
}

// ── Side questions (one-shot Q&A over a frozen parent snapshot) ──────────────

export type SideQuestionParentType = "intent" | "task-chat" | "conversation";

export interface SideQuestionParent {
  type: SideQuestionParentType;
  id: number;
  task_id?: number;
}

export interface SideQuestionCreateInput {
  parent: SideQuestionParent;
  question: string;
  request_id?: string;
}

// Wire shape of one side-question request (the server's sideq.Request):
// the canonical `id` is a service-generated string used by the stream and
// cancel paths; `request_id` is the caller's dedup key echoed back.
export interface SideQuestionRequest {
  id: string;
  client_request_id?: string;
  parent: SideQuestionParent;
  question: string;
  state: "running" | "done" | "failed" | "timed_out" | "cancelled";
  answer?: string;
  error?: string;
  created_at: string;
  finished_at?: string;
}

export interface SideQuestionCreated {
  request: SideQuestionRequest;
}

// One SSE lifecycle frame from GET /api/side-questions/:id/stream, in order:
// started → snapshot_taken → answer_done | failed | timed_out | cancelled
// (terminal; the answer text rides answer_done, failure detail rides error).
// Frame fields mirror the server's sideq.Event JSON.
export interface SideQuestionStreamEvent {
  seq: number;
  kind: "started" | "snapshot_taken" | "answer_done" | "failed" | "timed_out" | "cancelled";
  answer?: string;
  error?: string;
  at: string;
}

// ── Meta ──────────────────────────────────────────────────────────────────────

export interface Health {
  ok: boolean;
  version: string;
}

export interface Version {
  name: string;
  version: string;
  model: string;
  base_url: string;
}

// ── LLM config (GET/PUT /api/llm) ─────────────────────────────────────────────

export interface LlmConfig {
  model: string;
  base_url: string;
}

// ── MCP registry (GET /api/mcp, /api/mcp/tools, refresh/health) ──────────────

// Last probe outcome recorded on the server's cache mirror.
export interface MCPHealthInfo {
  ok: boolean;
  checked_at: string;
  error?: string;
}

// Wire transport of an MCP server declaration.
export type MCPTransport = "stdio" | "http" | "sse";

// One user-level MCP server (GET/PUT/DELETE /api/mcp/user). Values are stored
// verbatim: ${VAR} templates stay exactly as written — the server interpolates
// them from its own process environment at connect time, so the UI must show
// them as-is (never expand, never mask).
export interface MCPUserServer {
  name: string;
  transport: MCPTransport;
  url?: string;
  command?: string;
  args?: string[];
  env?: Record<string, string>;
  headers?: Record<string, string>;
  insecure?: boolean;
  // Restrict the server's tools to these roles (planner|worker|main);
  // absent/empty = every role.
  roles?: string[];
  enabled: boolean;
}

export interface MCPUserServersResponse {
  servers: MCPUserServer[];
}

// One registry entry: an mcp.json declaration merged with the pack's cache
// mirror, or (source "user") a user-level declaration from /api/mcp/user.
// tool_count 0 / absent updated_at = never refreshed.
export interface MCPServer {
  name: string;
  // Canonical pack.yaml name; `dir` is the bundle directory under PacksDir.
  // User-level rows (source "user") have no pack — both are absent.
  pack?: string;
  dir?: string;
  // "pack" rows are read-only pack declarations; "user" rows are editable.
  source?: "user" | "pack";
  transport: string; // stdio | http | sse
  enabled: boolean;
  url?: string;
  command?: string;
  args?: string[];
  env?: Record<string, string>;
  headers?: Record<string, string>;
  insecure?: boolean;
  roles?: string[];
  tool_count: number;
  updated_at?: string;
  last_health?: MCPHealthInfo;
}

export interface MCPRegistryResponse {
  servers: MCPServer[];
}

// One cached tool row. `name` is the full `mcp__<server>__<tool>` identifier
// for http/sse servers, the remote name for stdio (prefix applied at assembly).
export interface MCPTool {
  name: string;
  description?: string;
  schema?: Record<string, unknown>;
}

export interface MCPToolsResponse {
  pack: string;
  server: string;
  transport: string;
  updated_at: string;
  tools: MCPTool[];
  count: number;
}

// GET /api/mcp/{pack}/{server}/health — failures are data (ok:false + error),
// never a 5xx.
export interface MCPHealthCheck {
  pack: string;
  server: string;
  ok: boolean;
  error?: string;
  checked_at: string;
  latency_ms: number;
}

// ── Server logs (GET /api/logs/stream, SSE) ──────────────────────────────────

// One ring entry; the SSE frame carries `id: <seq>` so Last-Event-ID resumes
// exactly after the last seen line.
export interface LogLine {
  seq: number;
  ts: string;
  line: string;
}
