# 03 — Server API contract (CP3 snapshot)

Status: **implemented** — this document is the contract the frontend builds
against. A route-list test (`internal/server/routes_contract_test.go`) pins
every route below to a registered mux pattern; drift fails `go test`.

This API is the HITL surface of a campaign orchestration engine: tasks, chat
channels, supervision, approvals, and the per-task usage ledger. See
[../positioning.md](../positioning.md) for why those endpoints are the
product's core, and [../fit-guide.md](../fit-guide.md) for when to use them.

Implementation: `internal/server` (handlers) over `internal/manager`
(per-pack stores, per-task engine runs, event fan-out, chat). The engine's
event surface is `engine/loop.Event` with `Event.ID == activity row id`.

## Conventions

- JSON bodies; `Content-Type: application/json; charset=utf-8`.
- Errors are `{"error": "<message>"}` with a 4xx/5xx status.
- Task/ids are decimal integers (int64) in paths and bodies.
- Times are RFC 3339 (`time.Time` JSON).
- Unknown `/api/*` paths → **404 JSON**, never the SPA fallback.

### Auth semantics

- First run: exactly one `POST /api/auth/init` writes `<DataDir>/auth.json`
  (bcrypt password hash + random JWT secret). Afterwards it returns **409**.
- Sessions: **HMAC-SHA256 JWT**, 24h expiry. Token resolution order:
  1. `artex_token` cookie,
  2. `Authorization: Bearer <token>`,
  3. `?token=<token>` query — exists for the SSE `EventSource` (which cannot
     set headers); accepted but logged as deprecated.
- Unauthenticated access to a protected route → `401 {"error":"unauthorized"}`.
- Password minimum length: 8.
- Password change keeps the JWT secret, so outstanding tokens survive it.
- Public routes: `/api/health`, `/api/version`, `/api/auth/state`,
  `/api/auth/init`, `/api/auth/login`. Everything else requires auth.

## Auth

| Method | Path | Request | Response | Errors |
|---|---|---|---|---|
| POST | `/api/auth/init` | `{"password":"≥8 chars"}` | `{"initialized":true,"token":"…","expires_at":"…"}` | 400 short password; **409 already initialized** |
| POST | `/api/auth/login` | `{"password":"…"}` | `{"token":"…","expires_at":"…"}` | 401 bad password |
| POST | `/api/auth/password` | `{"current":"…","new":"≥8 chars"}` | `{"ok":true}` | 400 short; 403 wrong current |
| GET | `/api/auth/state` | — | `{"initialized":bool}` | — (public) |
| GET | `/api/auth/me` | — | `{"authenticated":true}` | 401 |

## Tasks

A task is `{"id","pack","goal","description","status","created_at","running","result"?}`.
`running` is the live truth (a persisted `running` status can be a boot
orphan awaiting the sweep). `pack` is the pack's **canonical identity** (the
pack.yaml `name` — see [Packs](#packs)). `result` (when present) is the last
run's engine summary **in this server process** — the manager retains it
past the run's settle, so a settled task keeps reporting it; a task settled
by a *previous* process has no recoverable result (boot reconciliation
cannot rebuild it — the durable state lives in the graph and the activity
ledger):
`{"reason","goals_met","goals_total","intents_done","intents_failed","facts","findings","duration_ms"}`
(`reason` ∈ `goal_met|max_turns|timeout|error|stopped`).

| Method | Path | Request | Response | Errors |
|---|---|---|---|---|
| POST | `/api/tasks` | `{"pack","goal","description","workdir"?}` (`goal` or `description` required; `pack` accepts the pack.yaml `name` — canonical — or a bundle directory name) | task (200) | 400 missing fields; 404 unknown pack (the message lists every available pack by name and dir); 409 **concurrency cap**; 422 pack fails to load |
| GET | `/api/tasks?status=&limit=` | — | `{"tasks":[task…]}` (newest first) | — |
| GET | `/api/tasks/:id` | — | task (+`result` when settled) | 400 bad id; 404 unknown |
| DELETE | `/api/tasks/:id` | — | `{"deleted":id}` | 404; **409 while running** (cancel first) |
| POST | `/api/tasks/:id/cancel` | — | 202 `{"canceling":id}` | 404 no live run |

Cancel semantics: named cancel cause → the task settles to status
`stopped` (never `done`), running intents are swept, and a `sweep` activity
row plus a final engine `result` row land on the transcript. A timed-out
approval keeps its pending row — the UI can still decide, but the decision
is a no-op for the (already denied) run.

## Graph / data

Node shape: `{"id","kind","state","priority","owner"?,"origin"?,"payload","created_at","updated_at"}`
(kind ∈ `goal|intent|fact|finding|hint|digest` + pack extras; edge shape
`{"from","rel","to"}`).

| Method | Path | Response | Errors |
|---|---|---|---|
| GET | `/api/tasks/:id/graph` | `{"nodes":[node…],"edges":[edge…]}` — the six reserved kinds only; edges between those ids (entities are provenance, not lineage) | 404 |
| GET | `/api/tasks/:id/nodes/:nodeID` | one node (full payload) | 400/404 |
| GET | `/api/tasks/:id/entities` | `{"entities":[{"id","type","payload"}]}` — entities in the task's scope | 404 |
| GET | `/api/tasks/:id/overview` | graphtools `graph_overview` payload (windows with honest totals, `metrics` coverage) | 404/500 |

## Activity & SSE

Activity row DTO:
`{"id","task_id","node_id"?,"worker","kind","tool"?,"summary","detail"?,"is_error"?,"ts"}`.
Kinds: `round|intent|tool_use|tool_result|usage|result|sweep|hint|error|approval|user`.
`detail` is **omitted from SSE frames**; include it on the REST endpoint with
`?detail=1` (bounded at 8k chars by the engine).

| Method | Path | Response | Errors |
|---|---|---|---|
| GET | `/api/tasks/:id/activity?after=&kind=&limit=&worker=&detail=1` | `{"activity":[row…]}` — rows with `id > after` ascending (TailActivity replay; `after=0` = from the start) | 404 |
| GET | `/api/tasks/:id/activity/stream?kind=&worker=&node_id=` | **SSE** (see below); optional `node_id=` narrows to exact `node_id` matches (task-level rows are `node_id=0`) | 401/400/404 |
| GET | `/api/tasks/:id/chat/stream?channel=` | Same SSE filtered to one chat channel: `channel=main` (default) → `worker=main`; `channel=planner` → `worker=planner` (planner round rows + the planner-channel user rows) | 400 bad channel; 401/404 |

### SSE frame format

```
id: <activity id>\n
data: <activity row JSON>\n
\n
```

- `id` equals the persisted activity row id — SSE ids never diverge from the
  ledger.
- **Resume**: `Last-Event-ID` header (browser auto-reconnect) wins over the
  `?after=` query. Subscribe happens BEFORE replay; overlap is deduped by
  skipping ids ≤ the cursor.
- Replay is batched (500 rows at a time) until caught up, then the live
  tail flows from the manager fan-out.
- Keep-alive: `: ping\n\n` comment frame every **20s**; one `Flush` per
  frame; headers include `Content-Type: text/event-stream`,
  `Cache-Control: no-cache`, `X-Accel-Buffering: no`.
- A slow consumer is dropped with a sentinel event (kind `__overflow__`)
  and a closed stream: reconnect with `Last-Event-ID` and the store replays
  the gap (the DB, not the broadcast, is the source of truth).

## Intents (worker supervision)

Per-intent supervision over a **live** run (the engine's per-intent worker
supervision handle). Intent DTO:
`{"id","summary","state","owner"?,"priority","live"}` — `live` is the
authoritative "a worker holds this intent right now" signal from the current
run (the persisted `state` can lag it). All routes require auth.

The intended UI flow mirrors ARTEX: **pause first, then send**. Pause
cancels the worker's in-flight run under a named cause and settles the
intent `paused` (recoverable); resume CASes `paused→open` so the pool
re-claims it (with transcripts configured the worker continues its prior
conversation); a message to a paused intent CASes `paused→running`,
re-attributes the intent to owner `"chat"`, journals the user turn as an
activity row (`worker:"user"`, `kind:"user"`) **before** the run starts, and
runs the intent OUTSIDE the worker pool in a dedicated goroutine (the
message is picked up immediately even when every pool slot is busy).

| Method | Path | Request | Response | Errors |
|---|---|---|---|---|
| GET | `/api/tasks/:id/intents` | — | `{"intents":[intent…]}` | 404 |
| POST | `/api/tasks/:id/intents/:intentID/pause` | — | `{"id","state":"paused"}` (returns once the paused state is durable, bounded by the engine's settle grace) | 400 bad id; 404 unknown task/intent; 409 not an intent / no live run / intent holds no live work / another control action in flight |
| POST | `/api/tasks/:id/intents/:intentID/resume` | — | `{"id","state":"open"}` | 400/404 as above; 409 intent not paused / no live run |
| POST | `/api/tasks/:id/intents/:intentID/messages` | `{"message","request_id"}` (body capped at **64 KiB**; `X-Request-ID` header accepted as a fallback) | **202** `{"id","state":"running","accepted":true,"request_id"}` — the user row lands before the detached run starts | 400 empty message / **>4000 runes** / bad `request_id` (1-128 chars of `[A-Za-z0-9\-_.:]`); **413** body over 64 KiB; 404 unknown task/intent; 409 not an intent / no live run / **intent not paused** / **duplicate `request_id`** |

`request_id` dedup is **in-memory per intent**: a duplicate id returns 409
`duplicate request_id` (honest replay refusal — ARTEX returns the original
result; this server deliberately does not fake a replay). A server restart
forgets the seen set. Refused deliveries do not consume the id.

## Usage

`by_worker` / `by_model` are always JSON objects (never null, even when
empty) — on per-task totals and on the global sum alike.

| Method | Path | Response |
|---|---|---|
| GET | `/api/tasks/:id/usage` | `{"input_tokens","output_tokens","cache_read_tokens","by_worker":{...},"by_model":{...},"by_worker_split":{"<worker>":{"input","output","cache_read"}},"input_unreported":<rows whose provider reported no input count — their input is UNKNOWN, not free>}` |
| GET | `/api/usage` | `{"tasks":{"<taskID>":{…totals…}},"total":{…same shape…}}` (sum across every task in every pack store) |

## Approvals

Approval DTO: `{"id","task_id","tool","input","status","reason"?,"created_at","timeout_at"}`
(`status` ∈ `pending|approved|denied`).

| Method | Path | Request | Response | Errors |
|---|---|---|---|---|
| GET | `/api/approvals/pending` | — | `{"approvals":[approval…]}` (across all pack stores, oldest first) | — |
| POST | `/api/approvals/:id/decide` | `{"approve":bool,"reason"?}` | `{"decided":id,"approved":bool}` | 400 bad id; 409 unknown or already decided (CAS) |

A decision unblocks the engine's guard ask-poll (it polls every 500ms) and
is persisted in the owning pack's DB.

## Packs

**Identity**: a pack's identity is the `name` field of its pack.yaml;
directories are storage locations only. The seeded layout makes the
distinction load-bearing — `artex init` seeds `packs/dev` whose manifest
says `name: software-dev`. Every pack reference on this API (`POST
/api/tasks` `pack`, the verify job's `pack` param) accepts **either** the
manifest `name` (canonical — what the packs list surfaces) or the bundle
directory name (back-compat, e.g. `artex run -pack dev`). The per-pack
database is keyed by the canonical name. Unknown references fail with an
error listing every available pack by both name and directory.

| Method | Path | Response |
|---|---|---|
| GET | `/api/packs?validate=1` | `{"packs":[{"dir","name","version","description"?,"keywords"?,"valid"?,"problems"?}]}` |

`name` is the canonical identity; `dir` is the PacksDir entry name
(storage). Without `?validate=1`, `valid`/`problems` are absent (on-demand
validation; never cached). Validation failures still list the pack with
`valid:false` and one-line problems.

## MCP registry

The read-side view over every pack's `mcp.json` (see 01-pack-spec.md
§MCP servers). The registry **never connects to servers on read** — it
merges the declarations with the on-disk cache mirror at
`<packdir>/.cache/mcp/<server>.json` (written by refresh/health), so a page
load never spawns a stdio subprocess or hits a remote endpoint. Connects
happen on demand only (refresh / health), bounded by a 45s timeout.

Server DTO: `{"name","pack","dir","transport","enabled","url"?,"command"?,"source","roles"?,"tool_count","updated_at"?,"last_health"?}` —
`pack` is the canonical pack.yaml name, `dir` the bundle directory;
`source` is `"pack"` (mcp.json) or `"user"` (`<DataDir>/mcp_servers.json`,
`pack:"user"`, `dir:""`); `tool_count`/`updated_at`/`last_health` come from
the cache mirror (0 / absent = never refreshed). `last_health` is
`{"ok","checked_at","error"?}`. `url`/`command` are **stored templates** —
`${VAR}` expansion happens at connect time only. `roles` (user rows) is the
role scoping (absent/empty = all roles).

**Merge**: user servers appear alongside pack rows (each tagged with its
`source`). A name declared by BOTH a pack and the user registry lists TWICE
— the pack row is what every engine/chat pool actually connects (pack
wins; the shadowed user row stays visible so the UI can flag it).

| Method | Path | Request | Response | Errors |
|---|---|---|---|---|
| GET | `/api/mcp` | — | `{"servers":[server…]}` (every loadable pack + the user registry, `source`-tagged) | — |
| GET | `/api/mcp/tools?pack=&server=` | — | `{"pack","server","transport","updated_at","tools":[tool…],"count"}` — the cached list from the last refresh | 400 missing params; 404 unknown pack/server or no cache yet |
| POST | `/api/mcp/{pack}/{server}/refresh` | — | 200 same shape as tools (freshly fetched; mirror written) | 404 unknown pack/server; **409 disabled server**; 502 connect/list failure (error message names the transport fault) |
| GET | `/api/mcp/{pack}/{server}/health` | — | 200 `{"pack","server","ok","error"?,"checked_at","latency_ms"}` — **failures are data, not errors**: a dead server is `ok:false` with a structured `error`, never a 5xx | 404 unknown pack/server |

## MCP user registry

The user-level servers (across all packs; see 01-pack-spec.md §User-level
MCP servers). Separate `/api/mcp/user/…` routes — chosen over overloading
`{pack}` with a sentinel — so a user server resolves without a pack
parameter and the two namespaces never collide (`user` would otherwise be a
legal pack directory name). Tool mirrors live at
`<DataDir>/.cache/mcp/<server>.json` (`"pack": "user"`).

Registry DTO (values **as stored** — templates, never expanded):
`{"name","transport","url"?,"command"?,"args"?,"env"?,"insecure"?,"roles"?,"enabled"}`
(`env` is the merged env+headers set; `roles` absent/empty = all roles).

| Method | Path | Request | Response | Errors |
|---|---|---|---|---|
| GET | `/api/mcp/user` | — | `{"servers":[registry-DTO…]}` — the whole registry as stored | 500 unreadable registry |
| PUT | `/api/mcp/user/{server}` | registry DTO (`headers` merges over `env`; `enabled` default true; `transport`/`type` both accepted) | 200 the stored DTO (transport inference applied) | 400 validation failure (name regex `^[A-Za-z][A-Za-z0-9_.-]*$`, command xor url, transport enum, absolute http/https url, 64-server cap) |
| DELETE | `/api/mcp/user/{server}` | — | `{"ok":true,"name"}` | 404 unknown name |
| POST | `/api/mcp/user/{server}/refresh` | — | same shape as the pack refresh response (`"pack":"user"`) | 404 unknown; **409 disabled**; **409 unset `${VAR}`** (error names the variable — a config fault, distinct from connect failures); 502 connect/list failure |
| GET | `/api/mcp/user/{server}/health` | — | 200 same shape as the pack health response (`"pack":"user"`) — connect failures are `ok:false` data | 404 unknown; **409 unset `${VAR}`** |

`${VAR}` semantics: PUT passes templates through untouched; expansion uses
the serve process environment at connect time only (pool + probes). The
registry file on disk always contains the raw template — verified by test
(`TestMCPUserZaiExampleTemplateOnDisk`). Raw-secret detection is
deliberately NOT attempted: the documented contract is "reference secrets
as `${VAR}`". A name conflict with a pack server is accepted (stored) but
shadowed at connect time (pack wins) — the UI should surface it via the
merged `/api/mcp` rows.

`pack` accepts the canonical name or the bundle directory (the same dual
resolution as `POST /api/tasks`). Cached tool rows are
`{"name","description"?,"schema"?}` — `name` is the full `mcp__<server>__<tool>`
identifier for http/sse tools, the remote tool name for stdio (the
`mcp__` prefix is applied at engine assembly time).

## Server logs

Every `s.logf` line lands in a bounded in-memory ring (1000 entries,
monotonic `seq` starting at 1) — the ring is a tail, evicted entries are
gone (server logs have no durable ledger behind them, unlike activity rows).

| Method | Path | Response |
|---|---|---|
| GET | `/api/logs/stream?since=<seq>` | **SSE**, frame shape `id: <seq>\ndata: {"seq","ts","line"}\n\n` |

Same stream discipline as the activity stream: `Last-Event-ID` wins over
`?since=` (auto-reconnect resumes exactly after it), subscribe-before-replay
with seq-based dedup, `: ping` keep-alives, per-frame flush,
`X-Accel-Buffering: no`. A slow consumer drops live entries (the ring is the
source of truth — reconnect with the last `seq` to replay the gap it still
holds).

## Jobs (wizard / interview / verify)
Jobs persist: each job mirrors its full state to
`<DataDir>/jobs/<id>.json` (`{id, kind, status, created_at, params, log,
questions, result, error}`), so history survives a page refresh and a server restart.
At boot the server replays the state dir and marks any job found in a
non-terminal state `failed` with error `"interrupted by server restart"`
(the process that ran it is gone). Job DTO:
`{"id","kind","status","created_at","params"?,"log":["15:04:05 line",…],"result"?,"error"?}`
(`status` ∈ `pending|running|done|failed`; `log` is a tail capped at 400
lines; interview jobs always carry `questions` — the ask_user queue, see
below — other kinds omit it).

| Method | Path | Request | Response | Errors |
|---|---|---|---|---|
| POST | `/api/jobs` | `{"kind":"wizard"\|"interview"\|"verify","params":{…}}` | 202 `{"id","kind","status"}` | 400 unknown kind |
| GET | `/api/jobs` | — | `{"jobs":[job…]}` newest first, capped at 100 | — |
| GET | `/api/jobs/:id` | — | job | 404 |
| POST | `/api/jobs/:id/answers` | `{"index":1,"answer":"text"}` | 200 `{"question":{…}}` | 404 unknown job; 409 no pending question with that index (already answered/abstained or unknown index); 400 empty answer or bad JSON |

- **wizard** — `params: {"answers":"<survey YAML string>","overwrite"?:
  bool}`. Parses YAML, validates the survey, generates the pack under
  `PacksDir/<domain.name>`, runs the packfest validation.
  `result: {"packName","packDir","validation":{"pass","problems":[]}}`
  (`pack`/`dir` remain as back-compat aliases; empty `problems` = valid).
  Validation failure ⇒ job `done` with `validation.pass:false`; YAML/schema
  errors ⇒ job `failed`.
- **interview** — `params: {"description":"…","overwrite"?: bool,
  "answerTimeoutSeconds"?: int}`. Builds the real LLM provider
  (`engine.ProviderFromEnv(model)`), runs the surveyor with the description
  as seed (the survey transcript, including `ask_user` questions and
  NOT_AVAILABLE abstentions, streams into the job `log`), then the wizard
  path above. The pack name comes from the answers' `domain.name` (a slug
  of the description is the fallback if the surveyor returned none).
- **Interview question queue** — each `ask_user` question is appended to
  the job's persisted `questions` list and the surveyor blocks until it is
  answered from the UI (or the answer timeout/cancellation abstains). The
  question entry shape:
  `{"index":1,"question":"…","why":"…","status":"pending"|"answered"|"abstained","answer":"","answered_at":null}`
  (`index` is the surveyor's 1-based ask counter, matching its
  `[question N/M]` narration in the log; `why` is its why-it-matters line;
  `answered_at` is null until answered). `POST /api/jobs/:id/answers` with
  `{"index":N,"answer":"text"}` sets the entry `answered` (with
  `answered_at`) and the interview proceeds with the answer verbatim; a
  duplicate or unknown index is a 409, and an empty `answer` is a 400
  (questions abstain via the timeout, never via a blank reply). With no
  answer within `answerTimeoutSeconds` (default **900**) — or if the
  interview's context is cancelled — the entry is marked `abstained` and
  the surveyor receives a `NOT_AVAILABLE` reply, so it defaults for itself
  and notes the assumption; the job still finishes. Questions and answers
  are also journalled into the job `log`. The UI discovers pending
  questions by polling GET `/api/jobs/:id` (jobs have no SSE fanout).
- **Overwrite safety (wizard + interview)**: if the target directory under
  PacksDir already exists and holds files, the job fails cleanly (status
  `failed`; `result` carries `packDir` and a `reason`, `error` repeats it)
  unless the directory is wizard-generated (carries the
  `.generated-by-wizard` marker) AND the request passed
  `overwrite:true` — only that combination regenerates via
  `wizard.AllowRegenerate()`. Human-created directories are never
  overwritten, with or without `overwrite`.
- **verify** — `params: {"pack","level":0|1,"workdir"?}`. Thin L0/L1 gate
  (structural + provers build; reimplemented over pack/wizard/provers —
  `cmd/verify-pack` is package main and not importable). L2 (golden run) is
  intentionally a manager task (`POST /api/tasks`), not a job.
  `pack` is a pack reference (pack.yaml `name` canonical, bundle directory
  back-compat); `workdir` is accepted and reserved for a future L2-over-jobs
  path — L0/L1 do not use it. An unresolvable `pack` is a `done` job with
  `pass:false` and the resolver's problem line (not a job error).
  `result: {"pack","level","pass","level_reached","problems":[]}`.

## LLM config

The effective LLM endpoint selection. GET reports what the server is
running with; PUT validates the model non-empty and persists **both**
values to `<DataDir>/config.json` (unknown config fields preserved). The
persisted values take full effect on the next process start — the shared
LLM provider is built once per process — and env vars still beat the file
on that read (`ARTEX_MODEL` / `ARTEX_BASE_URL` per internal/config's
precedence).

| Method | Path | Request | Response | Errors |
|---|---|---|---|---|
| GET | `/api/llm` | — | `{"model","base_url"}` | 401 |
| PUT | `/api/llm` | `{"model","base_url"?}` (model required; empty `base_url` clears the override) | 200 `{"model","base_url"}` (the updated values; subsequent GETs reflect them) | 400 empty model; 500 persistence failure |

## Settings (runtime)

Persisted in the app database (`<DataDir>/app.db`, opened once per server
process, closed on shutdown). Requires auth.

| Method | Path | Request | Response | Errors |
|---|---|---|---|---|
| GET | `/api/settings` | — | `{"workers":n}` | 500 persistence failure |
| PUT | `/api/settings` | `{"workers":n}` | 200 `{"workers":n}` (the stored value) | 400 `workers` missing or **negative**; 500 persistence failure |

**`workers` semantics** — the concurrent work-agent count:

- `n > 0`: override every pack's `tuning.workers` with exactly `n`.
- `n = 0`: **accepted and stored** — "follow the pack's `tuning.workers`"
  (each pack runs with whatever it declares; the engine default applies
  when the pack declares none).
- `n < 0`: rejected (400).

A fresh app.db has no row: the effective setting **starts at 3**
(`DefaultWorkers`). The value is read **per task start** (`POST /api/tasks`
→ `manager.StartTask`), so a change applies to tasks started afterwards;
running tasks keep the count they started with.

## Chat (HITL channels)

| Method | Path | Request | Response | Errors |
|---|---|---|---|---|
| POST | `/api/chat` | `{"taskID":id,"text":"…","channel"?:"main"\|"planner"}` (`channel` optional, default `"main"`) | 202 `{"accepted":true,"taskID":id,"channel"}` | 400 empty/missing text, unknown channel; 404 unknown task; **409 `channel:"planner"` with no live run** |

Two channels:

- **`main`** (default) — the HITL main role. One turn = a fresh main-role
  session assembled by the **same** engine assembly pass the planner and
  worker sessions use: graph tools, pack cli/mcp tools over a per-turn MCP
  pool, deferred disclosure + skills (a skill invoked on a prior turn
  re-unlocks its MCP tools via transcript replay), the norma built-ins
  wrapped in the pack's guard policy (ask rules queue on the shared
  approval ledger), and token-usage tracking into the same usage ledger
  engine runs write (`by_worker` attribution `worker:"main"`). The human
  turn lands as an activity row (`worker:"main"`, `kind:"user"`)
  immediately; the assistant reply lands as `kind:"result"` when the
  session settles; session failures land as `kind:"error"`. Tool traffic is
  journalled as `tool_use`/`tool_result` rows too — the transcript has full
  parity with engine sessions. While a run is **live**, the session also
  holds the supervision tools (`steer_work`/`kill_work` over the run's
  running intents — the human's proxy can course-correct a worker
  mid-intent); without a live run they are absent.
- **`planner`** — a human hint to the live run's planner: the turn is
  journalled on the planner transcript (`worker:"planner"`, `kind:"user"`,
  `node_id:0` — the hint ledger mirrors the main channel's) and delivered
  as a hint; a hint is itself a planner wake trigger and the texts are
  injected into the next planner wake as `HUMAN HINT: …` lines. Requires a
  live run (409 otherwise) — a hint with no planner to wake is refused,
  never queued forever. Watch the ledger on
  `/api/tasks/:id/chat/stream?channel=planner`.

Conversation continuity rides the persisted transcript: the next main
turn's input carries the last **20** main-transcript turns; durable context
lives in the reasoning graph, which the main tools read.

## Conversations (standalone chat threads)

ChatGPT-style chat threads bound to an agent key (`planner` | `mainagent` |
`worker`), independent of any task/pack (S4b). One **in-flight turn per
conversation**: a second `POST …/messages` while a turn runs is **409**; the
turn's cancel is registered before the 202, so `POST …/stop` can never miss
it. Rows land in `conversation_activities` and stream on the conversation
SSE. Row shape (same family as the task activity DTO, minus `task_id`/
`node_id`):
`{"id","worker"?,"kind"?,"tool"?,"is_error"?,"summary"?,"detail"?,"created_at"}`
— `detail` is omitted from stream payloads and included on the REST endpoint
only with `?detail=1` (lazy-loaded per row). Kinds: `user` (worker `user`),
`result` / `tool_use` / `tool_result` (worker = the agent key), `error`.
Turns run with the norma built-in tools under a dedicated conversation guard
policy (no pack guard rules, no graph tools — conversations are pack-free;
documented deviation) and persist real multi-turn context via transcripts at
`<DataDir>/transcripts/conversations/conv-<id>.jsonl`, which **live forever**
(deleting a conversation does not delete its transcript).

| Method | Path | Request | Response | Errors |
|---|---|---|---|---|
| GET | `/api/conversations?agent_key=` | — | `{"conversations":[{…conversation fields, "running":bool}]}` — pinned first, then most-recently-updated | 401; 503 no store |
| POST | `/api/conversations` | `{"agent_key","title"?}` (title defaults to "New conversation"; ≤200 chars) | `{"conversation":{…}}` | 400 unknown `agent_key` (must be `planner`\|`mainagent`\|`worker`) / bad title; 503 |
| GET | `/api/conversations/:id` | — | `{"conversation":{…,"running":bool}}` | 400 bad id; 404 |
| PATCH | `/api/conversations/:id` | `{"title"?,"pinned"?}` (at least one; any update bumps `updated_at`) | `{"conversation":{…}}` | 400 empty/missing patch or bad title; 404 |
| DELETE | `/api/conversations/:id` | — | `{"deleted":id}` — the in-flight turn (if any) is cancelled first; activities cascade | 400/404 |
| POST | `/api/conversations/:id/messages` | `{"text"}` (≤64 KiB body) | **202** `{"accepted":true,"id","running":true}` — user row (`worker:"user"`) lands before the background turn starts | 400 empty text / **413** body; 404; **409 turn in flight**; 503 |
| POST | `/api/conversations/:id/stop` | — | `{"status":"stopping"}` or `{"status":"idle"}` (nothing running) | 400/404 |
| GET | `/api/conversations/:id/stream?after=` | — | **SSE** (task-stream format): frames `id: <row id>` / `data: <row JSON>`; `Last-Event-ID` wins over `?after=`; subscribe before replay; `: ping` every 20s; a slow consumer is dropped (kind `__overflow__`, closed stream → reconnect + replay) | 400/404 |
| GET | `/api/conversations/:id/activity?after=&before=&limit=&detail=1` | — | `{"items":[row…],"cursor","running","hasMore"}` — `?after=N` = forward cursor replay (rows with `id > N`, ASC; `hasMore:false`); otherwise the reverse history page (latest page, or ending before `?before=N`; ASC; `hasMore` says whether older rows remain) | 400/404 |

## Side questions

A side question is a one-shot, **read-only** aside about a parent channel
that keeps running (S5b). Admission freezes a **snapshot** of the parent
synchronously (`intent` → the worker's norma transcript JSONL plus the pack's
graph overview; `task-chat` → the task ledger's main-channel rows
(`worker:"main"`, kinds `user`\|`result`, last 40); `conversation` → the
conversation ledger's last 40 rows), then answers in the background with a
no-tools single-turn session bounded by a **120s** timeout. Limits: question
1–4000 runes, **one running request per parent** (409), **4 running
process-wide** (429). All side-question state is in-memory: a restart drops
the request log (documented deviation). A successful answer is journalled on
the parent channel (task ledger row `worker:"sideq"`, `kind:"side"`,
`node_id` = the intent id for intent parents; conversation row
`worker:"sideq"`, `kind:"result"`).

| Method | Path | Request | Response | Errors |
|---|---|---|---|---|
| POST | `/api/side-questions` | `{"parent":{"type":"intent"\|"task-chat"\|"conversation","id":n,"task_id":n},"question","request_id"?}` (`request_id` dedups: identical finished question replays idempotently; a different question on the same id is 409) | **202** `{"request":{"id","client_request_id"?,"parent","question","state","created_at",…}}` | 400 bad question/parent shape; 404 unknown parent; 409 not an intent / parent busy / `request_id` conflict; **429** concurrent cap |
| GET | `/api/side-questions/:id/stream` | — | **SSE** over the per-request event log: `id: <seq>` / `data: {"seq","kind","answer"?,"error"?,"at"}` — kinds `started`, `snapshot_taken`, then one terminal `answer_done`\|`failed`\|`timed_out`\|`cancelled` (the terminal event ends the stream); replay covers events missed before connect | 404 unknown id |
| POST | `/api/side-questions/:id/cancel` | — | `{"cancelled":true}` | 404 unknown id; **409 already finished** |

## Meta

| Method | Path | Response |
|---|---|---|
| GET | `/api/health` | `{"ok":true,"version"}` (public) |
| GET | `/api/version` | `{"name":"artex-anything","version","model","base_url"}` (public) |

## Static UI (non-API)

Mounted at `/` after every API route; ARTEX resolution order:
exact file (`_next/*`, favicon) → route dir `index.html` → `<p>.html` → SPA
fallback (`index.html`). The `/api/` catch-all 404 guarantees the fallback
never swallows an API or SSE path (unit-tested). Builds without
`-tags embedui` ship no UI: non-API paths 404.
