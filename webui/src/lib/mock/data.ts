// Static fixtures for the mock backend (CP3 shapes). Seeded deterministic data
// — enough to render the dashboard, transcript, graph, approvals and packs
// pages without the Go server. Written for this project (not copied from
// ARTEX); ARTEX's mock suite was order-of-magnitude larger than this needs.

import type {
  Approval,
  ConversationEvent,
  Event,
  GraphData,
  Health,
  Job,
  JobQuestion,
  LlmConfig,
  MCPHealthCheck,
  MCPServer,
  MCPTool,
  MCPToolsResponse,
  MCPUserServer,
  PackInfo,
  Task,
  TokenSplit,
  UsageTotals,
  Version,
} from "@/lib/types";

export const health: Health = { ok: true, version: "0.1.0-mock" };
export const version: Version = {
  name: "artex-anything",
  version: "0.1.0-mock",
  model: "mock-model",
  base_url: "http://localhost:11434",
};
export const llm: LlmConfig = { model: "mock-model", base_url: "http://localhost:11434" };

export const tasks: Task[] = [
  {
    id: 42,
    pack: "research",
    goal: "Map the event-driven architecture of repo X and produce a migration brief",
    description: "Survey the codebase, identify loop/scheduler patterns, summarize risks.",
    status: "done",
    created_at: "2026-11-26T06:00:00Z",
    running: false,
    result: {
      reason: "goal_met",
      goals_met: 3,
      goals_total: 3,
      intents_done: 9,
      intents_failed: 1,
      facts: 24,
      findings: 4,
      duration_ms: 512000,
    },
  },
  {
    id: 41,
    pack: "research",
    goal: "Audit CI pipeline for flaky tests",
    description: "",
    status: "running",
    created_at: "2026-11-26T07:12:00Z",
    running: true,
  },
  {
    id: 40,
    pack: "refactor",
    goal: "Split monolithic parser module",
    description: "Prep work tracked in issue #512.",
    status: "stopped",
    created_at: "2026-11-25T18:30:00Z",
    running: false,
  },
];

// A short believable transcript for task 41 (the live one on the dashboard).
export const activity41: Event[] = [
  {
    // Seeded main-channel opener: the server journals the task goal as the
    // FIRST main-chat row at task creation (worker "main", kind "user").
    id: 896,
    task_id: 41,
    worker: "main",
    kind: "user",
    summary: "Audit CI pipeline for flaky tests",
    ts: "2026-11-26T07:12:01Z",
  },
  {
    // Run-start marker journalled by the engine when the worker pool spins up.
    id: 897,
    task_id: 41,
    worker: "engine",
    kind: "result",
    summary: "worker pool started: 3 workers",
    ts: "2026-11-26T07:12:02Z",
  },
  {
    // Workers claim frontier intents in parallel — same timestamp, one claim
    // row per intent (node_id = the intent id, so intent channels pick it up).
    id: 898,
    task_id: 41,
    node_id: "i1",
    worker: "worker-1",
    kind: "claim",
    summary: "claimed intent #i1: Enumerate package.json scripts and CI config",
    ts: "2026-11-26T07:12:03Z",
  },
  {
    id: 899,
    task_id: 41,
    node_id: "i2",
    worker: "worker-2",
    kind: "claim",
    summary: "claimed intent #i2: Check test sharding config for race windows",
    ts: "2026-11-26T07:12:03Z",
  },
  {
    id: 900,
    task_id: 41,
    worker: "planner",
    kind: "round",
    summary: "Round 1 — survey entrypoints",
    ts: "2026-11-26T07:12:05Z",
  },
  {
    id: 901,
    task_id: 41,
    node_id: "i1",
    worker: "worker-1",
    kind: "intent",
    summary: "Enumerate package.json scripts and CI config",
    ts: "2026-11-26T07:12:06Z",
  },
  {
    id: 902,
    task_id: 41,
    node_id: "i1",
    worker: "worker-1",
    kind: "tool_use",
    tool: "read",
    summary: 'read(".github/workflows/ci.yml")',
    ts: "2026-11-26T07:12:07Z",
  },
  {
    id: 903,
    task_id: 41,
    node_id: "i1",
    worker: "worker-1",
    kind: "tool_result",
    tool: "read",
    summary: "128 lines — 3 jobs (lint, test, build)",
    ts: "2026-11-26T07:12:08Z",
  },
  {
    id: 904,
    task_id: 41,
    node_id: "i1",
    worker: "worker-1",
    kind: "tool_use",
    tool: "grep",
    summary: 'grep("flake|retry", "ci")',
    ts: "2026-11-26T07:12:09Z",
  },
  {
    id: 905,
    task_id: 41,
    node_id: "i1",
    worker: "worker-1",
    kind: "tool_result",
    tool: "grep",
    summary: "2 matches, both in the test job",
    ts: "2026-11-26T07:12:10Z",
  },
  {
    id: 906,
    task_id: 41,
    node_id: "i2",
    worker: "worker-2",
    kind: "intent",
    summary: "Check test sharding config for race windows",
    ts: "2026-11-26T07:12:11Z",
  },
  {
    id: 907,
    task_id: 41,
    worker: "engine",
    kind: "usage",
    summary: "input 12,340 · output 1,892 · cache read 4,410",
    ts: "2026-11-26T07:12:12Z",
  },
  {
    id: 908,
    task_id: 41,
    worker: "main",
    kind: "approval",
    tool: "write",
    summary: "Tool write requests approval (#7)",
    ts: "2026-11-26T07:12:13Z",
  },
  {
    id: 909,
    task_id: 41,
    worker: "engine",
    kind: "error",
    is_error: true,
    summary: "worker-3 session failed: provider timeout after 30s",
    detail: "provider timeout after 30s: context deadline exceeded",
    ts: "2026-11-26T07:12:14Z",
  },
];

// Full detail bodies for rows whose SSE frames omit `detail` (?detail=1).
export const details41: Record<number, string> = {
  902: 'read(".github/workflows/ci.yml")\n\nname: ci\non: [push, pull_request]\njobs:\n  lint: …\n  test: …\n  build: …',
  903: "jobs:\n  lint: biome check .\n  test: go test ./...\n  build: go build ./cmd/artex",
  904: 'grep("flake|retry") → 2 matches:\nL34: retry flaky tests (max 2)\nL58: QUARANTINE list',
  909: "provider timeout after 30s: context deadline exceeded\n(worker-3, session i2, attempt 2/2)",
};

export const graph41: GraphData = {
  nodes: [
    {
      id: "g1",
      kind: "goal",
      state: "open",
      priority: 9,
      payload: { text: "Audit CI pipeline for flaky tests" },
      created_at: "2026-11-26T07:12:05Z",
      updated_at: "2026-11-26T07:12:05Z",
    },
    {
      id: "i1",
      kind: "intent",
      state: "done",
      priority: 7,
      payload: { summary: "Enumerate package.json scripts and CI config" },
      created_at: "2026-11-26T07:12:06Z",
      updated_at: "2026-11-26T07:12:10Z",
    },
    {
      id: "i2",
      kind: "intent",
      state: "running",
      priority: 6,
      payload: { summary: "Check test sharding config for race windows" },
      created_at: "2026-11-26T07:12:11Z",
      updated_at: "2026-11-26T07:12:11Z",
    },
    {
      id: "f1",
      kind: "fact",
      state: "active",
      priority: 0,
      payload: { summary: "CI has 3 jobs: lint, test, build" },
      created_at: "2026-11-26T07:12:08Z",
      updated_at: "2026-11-26T07:12:08Z",
    },
    {
      id: "fd1",
      kind: "finding",
      state: "confirmed",
      priority: 0,
      payload: { name: "Quarantined tests never retried on main branch" },
      created_at: "2026-11-26T07:12:10Z",
      updated_at: "2026-11-26T07:12:10Z",
    },
    {
      id: "h1",
      kind: "hint",
      state: "open",
      priority: 3,
      payload: { text: "Check the QUARANTINE list freshness" },
      created_at: "2026-11-26T07:12:09Z",
      updated_at: "2026-11-26T07:12:09Z",
    },
    {
      id: "d1",
      kind: "digest",
      state: "active",
      priority: 0,
      payload: { body: "Round 1 folded: CI surface mapped", member_ids: { facts: ["f1"], intents: [] } },
      created_at: "2026-11-26T07:12:12Z",
      updated_at: "2026-11-26T07:12:12Z",
    },
  ],
  edges: [
    { from: "g1", rel: "spawns", to: "i1" },
    { from: "g1", rel: "spawns", to: "i2" },
    { from: "i1", rel: "yields", to: "f1" },
    { from: "i1", rel: "yields", to: "fd1" },
    { from: "i2", rel: "derived_from", to: "i1" },
    { from: "fd1", rel: "proves", to: "f1" },
    { from: "d1", rel: "covers", to: "f1" },
    { from: "h1", rel: "covers", to: "i2" },
  ],
};

export const approvals: Approval[] = [
  {
    id: 7,
    task_id: 41,
    tool: "write",
    input: { path: ".github/workflows/ci.yml", size: 2048 },
    status: "pending",
    created_at: "2026-11-26T07:12:13Z",
    timeout_at: "2026-11-26T07:42:13Z",
  },
];

export const packs: PackInfo[] = [
  {
    dir: "research",
    name: "research",
    version: "1.2.0",
    description: "Codebase survey and architecture mapping",
    keywords: ["survey", "architecture"],
    valid: true,
    problems: [],
  },
  {
    dir: "refactor",
    name: "refactor",
    version: "0.4.1",
    description: "Guided module extraction",
    valid: true,
    problems: [],
  },
  {
    dir: "broken-pack",
    name: "broken-pack",
    version: "0.0.3",
    description: "Example of a pack failing validation",
    valid: false,
    problems: ["provers: missing tool 'shell' in main tools"],
  },
];

export const usage41: UsageTotals = {
  input_tokens: 12340,
  output_tokens: 1892,
  cache_read_tokens: 4410,
  by_worker: { planner: 3210, "worker-1": 6112, "worker-2": 2018, main: 1000 },
  by_model: { "mock-model": 12340 },
  // by_worker_split mirrors the REAL wire: store.TokenSplit has no json tags,
  // so the server marshals Go field names ("Input"/"Output"/"CacheRead") —
  // consumers must read both key styles (tokenSplitOf). input_unreported is
  // not omitempty server-side either.
  by_worker_split: {
    planner: { Input: 2800, Output: 410, CacheRead: 950 },
    "worker-1": { Input: 5300, Output: 812, CacheRead: 2100 },
    "worker-2": { Input: 1750, Output: 268, CacheRead: 760 },
    main: { Input: 870, Output: 130, CacheRead: 600 },
  },
  input_unreported: 2,
};

// Fixture math helpers for the global ledger fold (kept next to the fixtures
// they serve; pure so both stay honest about the totals they claim).
const sumRecords = (parts: Array<Record<string, number>>): Record<string, number> => {
  const out: Record<string, number> = {};
  for (const part of parts) for (const [k, v] of Object.entries(part)) out[k] = (out[k] ?? 0) + v;
  return out;
};

// mergeSplits folds by_worker_split maps, emitted in the real wire's key style
// ("Input"/"Output"/"CacheRead" — see usage41).
const mergeSplits = (parts: Array<Record<string, TokenSplit>>): Record<string, TokenSplit> => {
  const out: Record<string, TokenSplit> = {};
  const add = (a: number | undefined, b: number | undefined): number => (a ?? 0) + (b ?? 0);
  for (const part of parts) {
    for (const [role, s] of Object.entries(part)) {
      const cur = out[role] ?? {};
      out[role] = {
        Input: add(cur.Input, s.Input),
        Output: add(cur.Output, s.Output),
        CacheRead: add(cur.CacheRead, s.CacheRead),
      };
    }
  }
  return out;
};

export const globalUsage = {
  tasks: { "40": usage41, "41": usage41 } as Record<string, UsageTotals>,
  total: {
    input_tokens: usage41.input_tokens * 2,
    output_tokens: usage41.output_tokens * 2,
    cache_read_tokens: usage41.cache_read_tokens * 2,
    by_worker: usage41.by_worker,
    by_model: usage41.by_model,
    // Folded with task 43 right after usage43 is declared (see below).
    by_worker_split: {},
    input_unreported: 0,
  },
};

// graphtools overviewJSON shape (windows are folded into honest totals;
// coverage lives under metrics) — see engine/graphtools/overview.go.
export const overview41 = {
  task: {
    id: 41,
    pack: "software-dev",
    goal: tasks[1].goal,
    description: tasks[1].description,
    status: tasks[1].status,
  },
  goals: [{ id: "g1", state: "open", criteria: "CI green on the shard runner" }],
  open_intents: [],
  frontier_open: 2,
  running_intents: [],
  recent_done_intents: [],
  done_intents_total: 6,
  recent_facts: [],
  facts_total: 24,
  findings: [],
  findings_total: 4,
  metrics: { coverage: { scoped: 12, anchored: 8, pct: 0.66, note: "advisory coverage share" } },
};

// ── Stage C3 mock story: a bugfix task (#43) progressing to goal_met ──────────
// Adds a completed bugfix task with a full transcript (every CP3 event kind
// incl. tool_use/tool_result/usage/approval/error/sweep/hint), its own graph,
// entities and usage, a second pending approval, a job lifecycle store and a
// chat tail so the chat page round-trips against the mock. Additive to the
// fixtures above (older fixture shapes untouched).

export const tasks2: Task[] = [
  {
    id: 43,
    pack: "bugfix",
    goal: "Fix the flaky shard runner timeout in the CI test job",
    description: "Reproduce the flake, patch the runner, confirm the fix under repeated runs.",
    status: "done",
    created_at: "2026-11-26T09:05:00Z",
    running: false,
    result: {
      reason: "goal_met",
      goals_met: 2,
      goals_total: 2,
      intents_done: 4,
      intents_failed: 0,
      facts: 9,
      findings: 2,
      duration_ms: 964000,
    },
  },
  {
    // Terminal-reason coverage: the newer reasons ride status "stopped" on the
    // wire (engine statusForReason) — budget_exhausted = the pack's token
    // budget policy ended the run; interrupted = the host cancelled the run
    // context (resumable). Both must render a labeled badge, never a blank.
    id: 44,
    pack: "research",
    goal: "Survey the org's design-doc corpus for stale architecture claims",
    description: "Cut off by tuning.budgetTokens — running intents settled, no new claims taken.",
    status: "stopped",
    created_at: "2026-11-26T10:30:00Z",
    running: false,
    result: {
      reason: "budget_exhausted",
      goals_met: 1,
      goals_total: 3,
      intents_done: 5,
      intents_failed: 0,
      facts: 11,
      findings: 1,
      duration_ms: 1_502_000,
    },
  },
  {
    id: 45,
    pack: "refactor",
    goal: "Extract the reporting module behind a stable interface",
    description: "Host restart mid-campaign (bare context cancel) — resumable, not a failure.",
    status: "stopped",
    created_at: "2026-11-26T10:15:00Z",
    running: false,
    result: {
      reason: "interrupted",
      goals_met: 0,
      goals_total: 2,
      intents_done: 2,
      intents_failed: 0,
      facts: 4,
      findings: 0,
      duration_ms: 318_000,
    },
  },
];

// The bugfix story, told as a transcript: survey → reproduce → patch (approval
// gate) → verify → result (goal_met). Covers every reserved CP3 event kind.
export const activity43: Event[] = [
  {
    // Seeded main-channel opener: the task goal, journalled at creation as the
    // first main-chat row (worker "main", kind "user", detail = description).
    id: 996,
    task_id: 43,
    worker: "main",
    kind: "user",
    summary: "Fix the flaky shard runner timeout in the CI test job",
    detail: "Reproduce the flake, patch the runner, confirm the fix under repeated runs.",
    ts: "2026-11-26T09:05:01Z",
  },
  {
    // Engine run-start marker (worker "engine", kind "result").
    id: 997,
    task_id: 43,
    worker: "engine",
    kind: "result",
    summary: "worker pool started: 3 workers",
    ts: "2026-11-26T09:05:02Z",
  },
  {
    // Parallel frontier claims: worker-1 and worker-2 pick up intents b-i1 and
    // b-i2 in the same instant (node_id = the intent id → intent channels).
    id: 998,
    task_id: 43,
    node_id: "b-i1",
    worker: "worker-1",
    kind: "claim",
    summary: "claimed intent #b-i1: Read the shard runner and its retry logic",
    ts: "2026-11-26T09:05:04Z",
  },
  {
    id: 999,
    task_id: 43,
    node_id: "b-i2",
    worker: "worker-2",
    kind: "claim",
    summary: "claimed intent #b-i2: Reproduce: run the flaky shard 20x and record failures",
    ts: "2026-11-26T09:05:04Z",
  },
  {
    id: 1000,
    task_id: 43,
    worker: "planner",
    kind: "round",
    summary: "Round 1 — reproduce the flake",
    ts: "2026-11-26T09:05:04Z",
  },
  {
    id: 1001,
    task_id: 43,
    node_id: "b-i1",
    worker: "worker-1",
    kind: "intent",
    summary: "Read the shard runner and its retry logic",
    ts: "2026-11-26T09:05:05Z",
  },
  {
    id: 1002,
    task_id: 43,
    node_id: "b-i1",
    worker: "worker-1",
    kind: "tool_use",
    tool: "read",
    summary: 'read("internal/ci/shard_runner.go")',
    ts: "2026-11-26T09:05:06Z",
  },
  {
    id: 1003,
    task_id: 43,
    node_id: "b-i1",
    kind: "tool_result",
    worker: "worker-1",
    tool: "read",
    summary: "212 lines — per-shard timeout fixed at 30s, no per-attempt budget",
    detail:
      "func runShard(shard int) error {\n  ctx, cancel := context.WithTimeout(ctx, 30*time.Second)\n  defer cancel()\n  // BUG: one timeout covers ALL attempts; a single slow shard\n  // burns the whole budget and every retry inherits 0s.\n  ...",
    ts: "2026-11-26T09:05:07Z",
  },
  {
    id: 1004,
    task_id: 43,
    node_id: "b-i1",
    worker: "worker-1",
    kind: "hint",
    summary: "Timeout is allocated once per shard, not per attempt",
    ts: "2026-11-26T09:05:08Z",
  },
  {
    id: 1005,
    task_id: 43,
    node_id: "b-i2",
    worker: "worker-2",
    kind: "intent",
    summary: "Reproduce: run the flaky shard 20x and record failures",
    ts: "2026-11-26T09:05:10Z",
  },
  {
    id: 1006,
    task_id: 43,
    node_id: "b-i2",
    worker: "worker-2",
    kind: "tool_use",
    tool: "bash",
    summary: "go test ./internal/ci -run TestShardRunner -count=20",
    ts: "2026-11-26T09:05:11Z",
  },
  {
    id: 1007,
    task_id: 43,
    node_id: "b-i2",
    worker: "worker-2",
    kind: "tool_result",
    tool: "bash",
    summary: "17/20 pass, 3 timeouts — flake reproduced (15% failure rate)",
    ts: "2026-11-26T09:05:22Z",
  },
  {
    id: 1008,
    task_id: 43,
    node_id: "b-i2",
    worker: "worker-2",
    kind: "hint",
    summary: "Finding b-fd1 written: shard timeout budget shared across attempts",
    ts: "2026-11-26T09:05:23Z",
  },
  {
    id: 1009,
    task_id: 43,
    worker: "engine",
    kind: "usage",
    summary: "input 8,210 · output 1,204 · cache read 3,300",
    ts: "2026-11-26T09:05:24Z",
  },
  {
    id: 1010,
    task_id: 43,
    node_id: "b-i3",
    worker: "worker-1",
    kind: "intent",
    summary: "Patch the runner: per-attempt timeout + bounded retries",
    ts: "2026-11-26T09:05:30Z",
  },
  {
    id: 1011,
    task_id: 43,
    node_id: "b-i3",
    worker: "worker-1",
    kind: "approval",
    tool: "write",
    summary: "Tool write requests approval (#7) — internal/ci/shard_runner.go",
    ts: "2026-11-26T09:05:31Z",
  },
  {
    id: 1012,
    task_id: 43,
    node_id: "b-i3",
    worker: "worker-1",
    kind: "tool_use",
    tool: "write",
    summary: 'write("internal/ci/shard_runner.go") +18 -6',
    ts: "2026-11-26T09:05:40Z",
  },
  {
    id: 1013,
    task_id: 43,
    node_id: "b-i3",
    worker: "worker-1",
    kind: "tool_result",
    tool: "write",
    summary: "written — ctx timeout moved inside the attempt loop, retries capped at 3",
    ts: "2026-11-26T09:05:41Z",
  },
  {
    id: 1014,
    task_id: 43,
    node_id: "b-i4",
    worker: "worker-2",
    kind: "intent",
    summary: "Verify: 40 clean runs after the patch",
    ts: "2026-11-26T09:05:50Z",
  },
  {
    id: 1015,
    task_id: 43,
    node_id: "b-i4",
    worker: "worker-2",
    kind: "tool_use",
    tool: "bash",
    summary: "go test ./internal/ci -run TestShardRunner -count=40",
    ts: "2026-11-26T09:05:51Z",
  },
  {
    id: 1016,
    task_id: 43,
    node_id: "b-i4",
    worker: "worker-2",
    kind: "tool_result",
    tool: "bash",
    summary: "40/40 pass in 61s",
    ts: "2026-11-26T09:06:20Z",
  },
  {
    id: 1017,
    task_id: 43,
    worker: "engine",
    kind: "sweep",
    summary: "sweep: 2 stale facts folded into digest b-d1",
    ts: "2026-11-26T09:06:21Z",
  },
  {
    id: 1018,
    task_id: 43,
    worker: "worker-3",
    kind: "error",
    is_error: true,
    summary: "worker-3 session failed: provider timeout after 30s",
    detail: "provider timeout after 30s: context deadline exceeded\n(worker-3, session b-i4 side-check, attempt 2/2)",
    ts: "2026-11-26T09:06:22Z",
  },
  {
    id: 1019,
    task_id: 43,
    worker: "engine",
    kind: "usage",
    summary: "input 14,502 · output 2,388 · cache read 6,110",
    ts: "2026-11-26T09:06:23Z",
  },
  {
    id: 1020,
    task_id: 43,
    worker: "worker-1",
    kind: "result",
    summary:
      "Shard runner timeouts were allocated once per shard and inherited by every retry; moved the context deadline inside the attempt loop with retries capped at 3. Flake reproduced at 15% before the patch, 40/40 clean runs after. Goal met.",
    detail:
      "Shard runner timeouts were allocated once per shard and inherited by every retry; moved the context deadline inside the attempt loop with retries capped at 3.\n\n- reproduced: 17/20 pass (3 timeouts)\n- patched internal/ci/shard_runner.go (+18 -6)\n- verified: 40/40 pass\n\nGoals 2/2 met.",
    ts: "2026-11-26T09:06:30Z",
  },
];

export const details43: Record<number, string> = {
  1003: 'read("internal/ci/shard_runner.go")\n\nfunc runShard(shard int) error {\n  ctx, cancel := context.WithTimeout(ctx, 30*time.Second) // BUG: shared across attempts\n  defer cancel()\n  ...',
  1007: "--- FAIL: TestShardRunner (30.00s)\n  shard_test.go:88: shard 3 exceeded budget\n3 runs failed of 20",
  1016: "ok  \tinternal/ci\t61.24s\n40/40 pass",
};

// Task 43's graph: goal → intents → facts/findings, with a digest fold.
export const graph43: GraphData = {
  nodes: [
    {
      id: "b-g1",
      kind: "goal",
      state: "met",
      priority: 9,
      payload: { text: "Fix the flaky shard runner timeout in the CI test job" },
      created_at: "2026-11-26T09:05:04Z",
      updated_at: "2026-11-26T09:06:30Z",
    },
    {
      id: "b-i1",
      kind: "intent",
      state: "done",
      priority: 8,
      payload: { summary: "Read the shard runner and its retry logic" },
      created_at: "2026-11-26T09:05:05Z",
      updated_at: "2026-11-26T09:05:08Z",
    },
    {
      id: "b-i2",
      kind: "intent",
      state: "done",
      priority: 7,
      payload: { summary: "Reproduce: run the flaky shard 20x and record failures" },
      created_at: "2026-11-26T09:05:10Z",
      updated_at: "2026-11-26T09:05:23Z",
    },
    {
      id: "b-i3",
      kind: "intent",
      state: "done",
      priority: 8,
      payload: { summary: "Patch the runner: per-attempt timeout + bounded retries" },
      created_at: "2026-11-26T09:05:30Z",
      updated_at: "2026-11-26T09:05:41Z",
    },
    {
      id: "b-i4",
      kind: "intent",
      state: "done",
      priority: 7,
      payload: { summary: "Verify: 40 clean runs after the patch" },
      created_at: "2026-11-26T09:05:50Z",
      updated_at: "2026-11-26T09:06:20Z",
    },
    {
      id: "b-f1",
      kind: "fact",
      state: "active",
      priority: 0,
      payload: { summary: "Shard timeout is allocated once per shard, not per attempt" },
      created_at: "2026-11-26T09:05:08Z",
      updated_at: "2026-11-26T09:05:08Z",
    },
    {
      id: "b-f2",
      kind: "fact",
      state: "active",
      priority: 0,
      payload: { summary: "Post-patch: 40/40 clean runs of the flaky shard" },
      created_at: "2026-11-26T09:06:20Z",
      updated_at: "2026-11-26T09:06:20Z",
    },
    {
      id: "b-fd1",
      kind: "finding",
      state: "confirmed",
      priority: 6,
      payload: {
        title: "Shard timeout budget shared across retry attempts",
        severity: "high",
        summary: "One context deadline covers every retry; a single slow shard starves all attempts.",
        evidence: "17/20 runs time out; deadline inherits 0s remaining on attempt 2+",
        file: "internal/ci/shard_runner.go",
      },
      created_at: "2026-11-26T09:05:23Z",
      updated_at: "2026-11-26T09:05:41Z",
    },
    {
      id: "b-fd2",
      kind: "finding",
      state: "resolved",
      priority: 4,
      payload: {
        title: "Retry cap absent on shard attempts",
        severity: "medium",
        summary: "Retries were unbounded; now capped at 3 per attempt.",
        file: "internal/ci/shard_runner.go",
      },
      created_at: "2026-11-26T09:05:41Z",
      updated_at: "2026-11-26T09:06:20Z",
    },
    {
      id: "b-h1",
      kind: "hint",
      state: "open",
      priority: 3,
      payload: { text: "Consider a per-shard jitter to avoid thundering restarts" },
      created_at: "2026-11-26T09:05:09Z",
      updated_at: "2026-11-26T09:05:09Z",
    },
    {
      id: "b-d1",
      kind: "digest",
      state: "active",
      priority: 0,
      payload: {
        body: "Reproduction round folded: flake confirmed as a shared timeout budget (15% failure rate).",
        member_ids: { facts: ["b-f1"], intents: ["b-i2"] },
      },
      created_at: "2026-11-26T09:05:24Z",
      updated_at: "2026-11-26T09:05:24Z",
    },
  ],
  edges: [
    { from: "b-g1", rel: "spawns", to: "b-i1" },
    { from: "b-g1", rel: "spawns", to: "b-i2" },
    { from: "b-g1", rel: "spawns", to: "b-i3" },
    { from: "b-g1", rel: "spawns", to: "b-i4" },
    { from: "b-i1", rel: "yields", to: "b-f1" },
    { from: "b-i2", rel: "yields", to: "b-fd1" },
    { from: "b-i2", rel: "derived_from", to: "b-i1" },
    { from: "b-fd1", rel: "proves", to: "b-f1" },
    { from: "b-i3", rel: "derived_from", to: "b-fd1" },
    { from: "b-i3", rel: "yields", to: "b-fd2" },
    { from: "b-i4", rel: "yields", to: "b-f2" },
    { from: "b-f2", rel: "proves", to: "b-fd2" },
    { from: "b-d1", rel: "covers", to: "b-f1" },
    { from: "b-d1", rel: "covers", to: "b-i2" },
    { from: "b-h1", rel: "covers", to: "b-i4" },
  ],
};

export const entities43 = {
  entities: [
    {
      id: "file:internal/ci/shard_runner.go",
      type: "file",
      payload: { path: "internal/ci/shard_runner.go", lines: 224, changed: true },
    },
    {
      id: "func:runShard",
      type: "function",
      payload: { name: "runShard", file: "internal/ci/shard_runner.go", signature: "func runShard(shard int) error" },
    },
    {
      id: "func:TestShardRunner",
      type: "function",
      payload: { name: "TestShardRunner", file: "internal/ci/shard_runner_test.go", coverage: 0.87 },
    },
    {
      id: "module:internal/ci",
      type: "module",
      payload: { name: "internal/ci", files: 6, go_mod: "github.com/Autumn-27/artex-anything" },
    },
    { id: "job:ci-test", type: "ci_job", payload: { name: "test", runs_on: "ubuntu-latest", timeout_minutes: 20 } },
  ],
};

export const usage43: UsageTotals = {
  input_tokens: 14502,
  output_tokens: 2388,
  cache_read_tokens: 6110,
  by_worker: { planner: 1840, "worker-1": 6210, "worker-2": 4992, "worker-3": 1460, engine: 0 },
  by_model: { "mock-model": 16890 },
  // Same dual-key rule as usage41 (the real wire's untagged Go field names).
  by_worker_split: {
    planner: { Input: 1500, Output: 340, CacheRead: 500 },
    "worker-1": { Input: 5240, Output: 970, CacheRead: 2800 },
    "worker-2": { Input: 4100, Output: 892, CacheRead: 2100 },
    "worker-3": { Input: 1180, Output: 280, CacheRead: 710 },
    engine: { Input: 0, Output: 0, CacheRead: 0 },
  },
  input_unreported: 1,
};

export const overview43 = {
  windows: { facts: { total: 9, recent: 2 }, findings: { total: 2, recent: 0 }, intents: { total: 4, recent: 0 } },
  metrics: { coverage: 0.91, intents_open: 0, goals_met: 2, goals_total: 2 },
};

// A second pending approval (running task 41) so the queue page has two rows.
export const approvals2: Approval[] = [
  {
    id: 8,
    task_id: 41,
    tool: "bash",
    input: { command: "go test ./... -count=1", cwd: "/workspace", timeout_secs: 600 },
    status: "pending",
    created_at: "2026-11-26T07:20:00Z",
    timeout_at: "2026-11-26T07:50:00Z",
  },
];

// ── job lifecycle (wizard / interview / verify) ──────────────────────────────
// Mirrors the server contract: GET /jobs serves the table newest-first with
// created_at and params; statuses are pending | running | done | failed.
// Jobs advance pending → running → done/failed over ~6s so the poll shows
// progress; the log tail grows one line per tick, and a settled generation
// job materializes its pack into D.packs — mirroring the server writing it
// into PacksDir, so GET /packs reflects it after a refresh.

export interface MockJobState {
  kind: string;
  createdAt: string;
  params: Record<string, unknown>;
  startedAt: number;
  lines: string[];
  result: unknown;
  error?: string;
  materialized: boolean;
  // Interactive interview questions (the surveyor blocks on them): index →
  // the accepted answer + its timestamp. Unanswered indexes stay "pending"
  // and GATE the job's script (see jobGet) until answered.
  answers: Record<number, { answer: string; answeredAt: string }>;
}

export const jobs = new Map<string, MockJobState>();
// Registration order (newest appended first); jobsList sorts by created_at.
export const jobOrder: string[] = [];

let jobSeq = 0;

const JOB_SCRIPTS: Record<string, string[]> = {
  wizard: [
    "parsing answers YAML…",
    "survey schema validated (14 fields)",
    "generating pack skeleton…",
    "writing pack.yaml, tools, provers",
    "packfest validation…",
    "pack generated",
  ],
  interview: [
    "interviewing over the description (LLM surveyor)…",
    "llm: drafting survey…",
    "llm: 12 questions settled",
    "falling through to wizard…",
    "parsing answers YAML…",
    "pack generated",
  ],
  verify: ["structural scan (L0)…", "structure ok", "provers build (L1)…", "provers ok", "verify complete"],
};

const JOB_RESULTS: Record<string, unknown> = {
  wizard: {
    pack: "generated-flake-hunter",
    dir: "packs/generated-flake-hunter",
    packName: "generated-flake-hunter",
    packDir: "packs/generated-flake-hunter",
    validation: { pass: true, problems: [] },
  },
  interview: {
    pack: "generated-surveyor-pack",
    dir: "packs/generated-surveyor-pack",
    packName: "generated-surveyor-pack",
    packDir: "packs/generated-surveyor-pack",
    validation: { pass: true, problems: [] },
  },
  verify: { pack: "research", level: 1, pass: true, level_reached: 1, problems: [] },
};

// materializePack lands a settled wizard/interview pack into the packs list
// (upsert by identity — overwrite regenerates in place), the mock stand-in for
// the server writing the bundle under PacksDir.
function materializePack(state: MockJobState) {
  if (state.materialized || state.error) return;
  if (state.kind !== "wizard" && state.kind !== "interview") return;
  const r = state.result as { packName?: unknown; pack?: unknown } | null;
  const name = typeof r?.packName === "string" ? r.packName : r?.pack;
  if (!r || typeof name !== "string") return;
  state.materialized = true;
  const entry: PackInfo = {
    dir: name,
    name,
    version: "0.1.0",
    description: `Generated by ${state.kind} job`,
    keywords: [],
    valid: true,
    problems: [],
  };
  const existing = packs.findIndex((p) => p.name === entry.name || p.dir === entry.name);
  if (existing >= 0) {
    packs[existing] = entry;
  } else {
    packs.push(entry);
  }
}

function registerJob(
  id: string,
  kind: string,
  params: Record<string, unknown>,
  startedAt: number,
  error?: string,
): MockJobState {
  const state: MockJobState = {
    kind,
    createdAt: new Date(Math.min(startedAt, Date.now())).toISOString(),
    params,
    startedAt,
    lines: JOB_SCRIPTS[kind] ?? ["…"],
    result: JOB_RESULTS[kind] ?? null,
    error,
    materialized: false,
    answers: {},
  };
  jobs.set(id, state);
  jobOrder.unshift(id);
  return state;
}

export function jobCreate(
  kind: string,
  params: Record<string, unknown> = {},
): { id: string; kind: string; status: string } {
  jobSeq += 1;
  const id = `job-${jobSeq}`;
  registerJob(id, kind, params, Date.now());
  return { id, kind, status: "running" };
}

// Seeded history in various states: a wizard job from 2h ago whose pack is in
// the packs list, a failed interview (no LLM configured), a passed verify, and
// an interview that starts a few seconds after load — pending → running →
// done is watchable across a refresh.
registerJob(
  "job-seed-wizard",
  "wizard",
  { answers: "domain:\n  name: generated-flake-hunter\n" },
  Date.now() - 2 * 3600_000,
);
const seedLive = registerJob(
  "job-seed-live",
  "interview",
  { description: "A pack that audits TypeScript repos for unsafe casts.", maxQuestions: 10 },
  Date.now() + 4000,
);
registerJob(
  "job-seed-interview",
  "interview",
  { description: "A pack that reviews Python PRs for test coverage gaps." },
  Date.now() - 3600_000,
  "interview: LLM provider unavailable (no provider configured)",
);
registerJob("job-seed-verify", "verify", { pack: "research", level: 1 }, Date.now() - 1800_000);
materializePack(jobs.get("job-seed-wizard") ?? seedLive);

// jobGet derives the live status/log from the elapsed time (900ms per line;
// a future startedAt ⇒ still pending, a state error ⇒ failed at the end).
const JOB_MS_PER_LINE = 900;

// ── Interactive interview question ───────────────────────────────────────────
// Interview jobs ask ONE clarifying question mid-run (index 1). While it is
// unanswered the script GATES after QUESTION_GATE_LINE lines — the surveyor
// is blocked, so the job stays running (and the packs page keeps polling)
// until POST /api/jobs/{id}/answers records the answer. The pending question
// also surfaces as a log line (transcript completeness, same as the server).
const INTERVIEW_QUESTION_INDEX = 1;
const QUESTION_GATE_LINE = 2;

const interviewQuestionText = (state: MockJobState): string => {
  const description = typeof state.params.description === "string" ? state.params.description.trim() : "";
  const topic = description ? ` for "${description.slice(0, 80)}"` : "";
  return `Which repositories and output formats should the survey scope to${topic}?`;
};

const INTERVIEW_QUESTION_WHY = "The surveyor drafts the survey from this scope — it cannot continue until you answer.";

// jobQuestionsFor projects the answer store onto the wire shape. A job that
// settled without ever asking (e.g. the failed no-provider seed) carries no
// questions; answered questions stay visible for the history Q→A collapse.
function jobQuestionsFor(state: MockJobState, status: Job["status"]): JobQuestion[] | undefined {
  if (state.kind !== "interview") return undefined;
  const answered = state.answers[INTERVIEW_QUESTION_INDEX];
  if (!answered && (status === "done" || status === "failed")) return undefined;
  return [
    {
      index: INTERVIEW_QUESTION_INDEX,
      question: interviewQuestionText(state),
      why: INTERVIEW_QUESTION_WHY,
      status: answered ? "answered" : "pending",
      answer: answered?.answer ?? "",
      answered_at: answered?.answeredAt ?? null,
    },
  ];
}

// jobAnswer records the surveyor's accepted answer (409 upstream on a repeat).
export function jobAnswer(id: string, index: number, answer: string): void {
  const state = jobs.get(id);
  if (!state) throw new Error(`job not found: ${id}`);
  if (state.kind !== "interview") throw new Error(`job ${id} holds no interview questions`);
  if (state.answers[index]) throw new Error(`question #${index} is already answered`);
  state.answers[index] = { answer, answeredAt: new Date().toISOString() };
}

export function jobGet(id: string): Job | null {
  const state = jobs.get(id);
  if (!state) return null;
  const elapsed = Date.now() - state.startedAt;
  let status: Job["status"];
  let shown: number;
  if (elapsed < 0) {
    status = "pending";
    shown = 0;
  } else {
    shown = Math.min(state.lines.length, Math.max(1, Math.floor(elapsed / JOB_MS_PER_LINE)));
    const doneAll = shown >= state.lines.length;
    if (!doneAll) {
      status = "running";
    } else {
      materializePack(state);
      status = state.error ? "failed" : "done";
    }
  }
  // The question gate: an unanswered interview question freezes the script
  // after QUESTION_GATE_LINE lines and appends the ask-line to the log, so
  // the log tail shows the surveyor waiting (mirrors the server transcript).
  const pendingQuestion =
    state.kind === "interview" && status === "running" && !state.answers[INTERVIEW_QUESTION_INDEX];
  if (pendingQuestion && shown > QUESTION_GATE_LINE) shown = QUESTION_GATE_LINE;
  const stamp = (at: number) => {
    const t = new Date(at);
    const p = (n: number) => String(n).padStart(2, "0");
    return `${p(t.getHours())}:${p(t.getMinutes())}:${p(t.getSeconds())}`;
  };
  const log = state.lines.slice(0, shown).map((line, i) => `${stamp(state.startedAt + i * JOB_MS_PER_LINE)} ${line}`);
  if (pendingQuestion && shown >= QUESTION_GATE_LINE) {
    log.push(
      `${stamp(state.startedAt + shown * JOB_MS_PER_LINE)} surveyor question #1 (interview blocked): "${interviewQuestionText(state)}"`,
    );
  }
  return {
    id,
    kind: state.kind as Job["kind"],
    status,
    created_at: state.createdAt,
    params: state.params,
    log,
    ...(state.kind === "interview" ? { questions: jobQuestionsFor(state, status) } : {}),
    result: status === "done" ? state.result : undefined,
    error: status === "failed" ? state.error : undefined,
  };
}

// jobsList — the newest-first table GET /api/jobs serves (sorted by
// created_at, so seed registration order never skews the contract).
export function jobsList(): Job[] {
  return jobOrder
    .map((id) => jobGet(id))
    .filter((j): j is Job => j !== null)
    .sort((a, b) => Date.parse(b.created_at) - Date.parse(a.created_at));
}

// ── chat tail ────────────────────────────────────────────────────────────────
// POST /chat appends rows here (worker "main"); mockStreamSubscribe polls and
// emits them so the chat page round-trips against the mock exactly like it
// does against the real SSE stream.
export const chatTails: Event[] = [];
let chatSeq = 2000;

export function chatEventID(): number {
  chatSeq += 1;
  return chatSeq;
}

// activityFor merges a task's scripted backlog with any live chat rows for it.
export function activityFor(taskID: number): Event[] {
  let base: Event[];
  if (taskID === 43) {
    base = activity43;
  } else if (taskID === 41) {
    base = activity41;
  } else {
    base = activity41.map((e) => ({ ...e, task_id: taskID }));
  }
  const tail = chatTails.filter((e) => e.task_id === taskID);
  return tail.length ? [...base, ...tail] : base;
}

// graphFor / entitiesFor / overviewFor / usageFor: per-task fixture lookup
// with the task-41 fixtures as the fallback (matches the pre-C3 handler).
export function graphFor(taskID: number): GraphData {
  return taskID === 43 ? graph43 : graph41;
}

export function entitiesFor(taskID: number): { entities: Array<{ id: string; type: string; payload: unknown }> } {
  return taskID === 43 ? entities43 : { entities: [] };
}

// Fold task 43 into the global ledger (declared above before usage43 existed).
// Tasks "40" and "41" both map to usage41, so every total below counts
// usage41 twice plus usage43 — the splits stay consistent with the token sums.
globalUsage.tasks["43"] = usage43;
globalUsage.total.input_tokens += usage43.input_tokens;
globalUsage.total.output_tokens += usage43.output_tokens;
globalUsage.total.cache_read_tokens += usage43.cache_read_tokens;
globalUsage.total.by_worker = sumRecords([usage41.by_worker, usage41.by_worker, usage43.by_worker]);
globalUsage.total.by_model = sumRecords([usage41.by_model, usage41.by_model, usage43.by_model]);
globalUsage.total.by_worker_split = mergeSplits([
  usage41.by_worker_split ?? {},
  usage41.by_worker_split ?? {},
  usage43.by_worker_split ?? {},
]);
globalUsage.total.input_unreported = (usage41.input_unreported ?? 0) * 2 + (usage43.input_unreported ?? 0);

export function overviewFor(taskID: number): Record<string, unknown> {
  return taskID === 43 ? overview43 : overview41;
}

export function usageFor(taskID: number): UsageTotals {
  return taskID === 43 ? usage43 : usage41;
}

// ── MCP registry fixtures ────────────────────────────────────────────────────
// Mirrors the server's read-side registry: declarations merged with a cache
// mirror. One enabled+cached stdio server, one disabled http server, one
// enabled-but-dead stdio server (cached tools survive the death — the mirror
// is only overwritten by a successful refresh). Pack rows carry
// source:"pack" — read-only on the registry page.

export const mcpServers: MCPServer[] = [
  {
    name: "filesystem",
    pack: "research",
    dir: "research",
    source: "pack",
    transport: "stdio",
    enabled: true,
    command: "npx -y @modelcontextprotocol/server-filesystem /data",
    tool_count: 3,
    updated_at: "2026-11-27T06:40:11Z",
    last_health: { ok: true, checked_at: "2026-11-27T06:41:02Z" },
  },
  {
    name: "websearch",
    pack: "research",
    dir: "research",
    source: "pack",
    transport: "http",
    enabled: false,
    url: "https://mcp.example.com/mcp",
    tool_count: 0,
  },
  {
    name: "dbtools",
    pack: "refactor",
    dir: "refactor",
    source: "pack",
    transport: "stdio",
    enabled: true,
    command: "dbtools-mcp --dsn postgres://localhost/metrics",
    tool_count: 2,
    updated_at: "2026-11-26T21:05:47Z",
    last_health: {
      ok: false,
      checked_at: "2026-11-27T06:41:30Z",
      error: "spawn dbtools-mcp: executable file not found in $PATH",
    },
  },
];

// ── user-level MCP servers (GET/PUT/DELETE /api/mcp/user) ────────────────────
// Mutable in-memory store behind the three user endpoints; mcpRegistryAll()
// merges them into the registry rows with source:"user". The seed carries
// ${VAR} templates verbatim on purpose — the UI must show them exactly as
// stored (never expanded, never masked).

export const mcpUserServers: MCPUserServer[] = [
  {
    name: "example-websearch",
    transport: "sse",
    // biome-ignore lint/suspicious/noTemplateCurlyInString: ${VAR} templates are stored verbatim — the server interpolates them from its environment at connect time.
    url: "https://mcp.example.com/web-search/mcp?Authorization=${WEB_SEARCH_TOKEN}",
    headers: {
      // biome-ignore lint/suspicious/noTemplateCurlyInString: ${VAR} templates are stored verbatim — the server interpolates them from its environment at connect time.
      "X-Api-Key": "${SEARCH_API_KEY}",
    },
    enabled: true,
  },
];

// Upsert by name (the URL identity); returns the stored spec.
export function mcpUserPut(spec: MCPUserServer): MCPUserServer {
  const i = mcpUserServers.findIndex((s) => s.name === spec.name);
  if (i >= 0) {
    mcpUserServers[i] = spec;
  } else {
    mcpUserServers.push(spec);
  }
  return spec;
}

export function mcpUserDelete(name: string): void {
  const i = mcpUserServers.findIndex((s) => s.name === name);
  if (i < 0) throw new Error(`unknown user server ${name}`);
  mcpUserServers.splice(i, 1);
}

// The registry view (GET /api/mcp): pack fixtures + user rows projected onto
// MCPServer. User rows have no pack/dir and never carry a cache mirror.
export function mcpRegistryAll(): MCPServer[] {
  return [
    ...mcpServers,
    ...mcpUserServers.map((s) => ({
      name: s.name,
      source: "user" as const,
      transport: s.transport,
      enabled: s.enabled,
      ...(s.url ? { url: s.url } : {}),
      ...(s.command ? { command: s.command } : {}),
      ...(s.args?.length ? { args: s.args } : {}),
      ...(s.env ? { env: s.env } : {}),
      ...(s.headers ? { headers: s.headers } : {}),
      ...(s.insecure ? { insecure: true } : {}),
      ...(s.roles?.length ? { roles: s.roles } : {}),
      tool_count: 0,
    })),
  ];
}

// Cache mirrors: key is "pack/server" (the refresh/tools routes accept the
// canonical pack name or the dir — both map to the same key here).
export const mcpToolCache: Record<string, MCPTool[]> = {
  "research/filesystem": [
    {
      name: "read_file",
      description: "Read the complete contents of a file at the given path.",
      schema: { type: "object", properties: { path: { type: "string" } }, required: ["path"] },
    },
    {
      name: "list_directory",
      description: "List the entries of a directory with file types.",
      schema: { type: "object", properties: { path: { type: "string" } }, required: ["path"] },
    },
    {
      name: "search_files",
      description: "Recursively search for files matching a pattern.",
      schema: { type: "object", properties: { path: { type: "string" }, pattern: { type: "string" } } },
    },
  ],
  "refactor/dbtools": [
    { name: "explain_query", description: "EXPLAIN (ANALYZE) a SQL query against the metrics database." },
    { name: "list_tables", description: "List tables with row estimates and sizes." },
  ],
};

function mcpKey(pack: string, server: string): MCPServer | undefined {
  return mcpServers.find((s) => s.name === server && (s.pack === pack || s.dir === pack));
}

export function mcpToolsFor(pack: string, server: string): MCPToolsResponse | null {
  const entry = mcpKey(pack, server);
  if (!entry) return null;
  const tools = mcpToolCache[`${entry.pack}/${entry.name}`];
  if (!entry.updated_at || !tools) return null; // no cache yet → 404 upstream
  return {
    pack: entry.pack ?? entry.dir ?? pack,
    server: entry.name,
    transport: entry.transport,
    updated_at: entry.updated_at,
    tools,
    count: tools.length,
  };
}

// Refresh = a live connect + tools/list. Disabled servers 409; the dead stdio
// server 502s with the transport fault; the healthy one re-caches.
export function mcpRefresh(pack: string, server: string): MCPToolsResponse {
  const entry = mcpKey(pack, server);
  if (!entry) throw new Error(`unknown pack/server ${pack}/${server}`);
  if (!entry.enabled) throw new Error(`server ${entry.name} is disabled — enable it in mcp.json first`);
  if (entry.name === "dbtools")
    throw new Error("stdio connect failed: spawn dbtools-mcp: executable file not found in $PATH");
  const fresh: MCPTool[] = mcpToolCache[`${entry.pack}/${entry.name}`] ?? [];
  entry.tool_count = fresh.length;
  entry.updated_at = new Date().toISOString();
  entry.last_health = { ok: true, checked_at: new Date().toISOString() };
  return {
    pack: entry.pack ?? entry.dir ?? pack,
    server: entry.name,
    transport: entry.transport,
    updated_at: entry.updated_at,
    tools: fresh,
    count: fresh.length,
  };
}

// Health is data, not errors: a dead server reports ok:false with the fault.
export function mcpHealthFor(pack: string, server: string): MCPHealthCheck {
  const entry = mcpKey(pack, server);
  if (!entry) throw new Error(`unknown pack/server ${pack}/${server}`);
  const latency = entry.name === "dbtools" ? 2 : 14;
  const ok = entry.name !== "dbtools";
  entry.last_health = {
    ok,
    checked_at: new Date().toISOString(),
    ...(ok ? {} : { error: entry.last_health?.error ?? "connect failed" }),
  };
  return {
    pack: entry.pack ?? entry.dir ?? pack,
    server: entry.name,
    ok,
    ...(ok ? {} : { error: entry.last_health.error }),
    checked_at: entry.last_health.checked_at,
    latency_ms: latency,
  };
}

// ── Server log ring fixtures ─────────────────────────────────────────────────
// 1000-entry ring semantics: seq starts at 1 and is monotonic; live appends
// share the ring so a reconnect with `since` replays the gap.

export interface MockLogEntry {
  seq: number;
  ts: string;
  line: string;
}

export const logRing: MockLogEntry[] = [];
let logSeq = 0;

const logTemplates = [
  () =>
    `[engine] round ${1 + Math.floor(Math.random() * 30)}: dispatching intent i-${1 + Math.floor(Math.random() * 12)}`,
  () => `[planner] plan revised: +1 intent, ${Math.floor(Math.random() * 3)} facts merged`,
  () => `[worker-1] tool_use grep("timeout", "ci")`,
  () => `[worker-2] tool_result: 1 match in workflows/ci.yml`,
  () => `[guard] allow read /etc/hostname (in scope)`,
  () => `[engine] WARN slow tool 'webfetch' completed in ${(2 + Math.random() * 4).toFixed(1)}s`,
  () => `[engine] WARN provider rate limit backoff 1.5s`,
  () => `[main] tool_use write("findings/high-sqlite.md")`,
  () => `[engine] ERROR judge retry: 429 from provider, attempt 2/3`,
  () => `[engine] sweep: compacted ${5 + Math.floor(Math.random() * 20)} digest rows`,
  () => `[usage] task #41 tokens in=1234 out=567 cache=890`,
];

export function logAppend(): MockLogEntry {
  logSeq += 1;
  const entry: MockLogEntry = {
    seq: logSeq,
    ts: new Date().toISOString(),
    line: logTemplates[Math.floor(Math.random() * logTemplates.length)](),
  };
  logRing.push(entry);
  if (logRing.length > 1000) logRing.shift(); // server ring is a 1000-entry tail
  return entry;
}

// Seed a believable backlog so the first page load has a tail to render.
for (let i = 0; i < 30; i++) logAppend();

// ── Stage 6 mock story: settings, intent supervision, conversations, side ────
// questions. Mirrors the landed Go routes (settings.go, intents.go) and the
// landing conversation/side-question surface (db/conversation.go,
// sideq/sideq.go) so every new api.ts path round-trips in ?mock=1.

// Runtime settings (GET/PUT /api/settings): workers, 0 = follow pack tuning.
export const settings = { workers: 3 };

// ── Intent supervision ───────────────────────────────────────────────────────
// GET /tasks/:id/intents derives from the task's graph intent nodes; the
// pause/resume/messages endpoints mutate overlays here. Live = intent holds
// registered work in the current run: only task 41 is running, and only i2
// still has a live worker on it.

export interface MockIntent {
  id: string;
  summary: string;
  state: string;
  owner?: string;
  priority: number;
  live: boolean;
}

// Per-task intent fixtures (id = the graph node id, as the engine's int64 node
// ids — mock uses the same string forms as the graph fixtures).
const intentSeeds: Record<number, MockIntent[]> = {
  41: [
    {
      id: "i1",
      summary: "Enumerate package.json scripts and CI config",
      state: "done",
      owner: "worker-1",
      priority: 7,
      live: false,
    },
    {
      id: "i2",
      summary: "Check test sharding config for race windows",
      state: "running",
      owner: "worker-2",
      priority: 6,
      live: true,
    },
  ],
  43: [
    {
      id: "b-i1",
      summary: "Read the shard runner and its retry logic",
      state: "done",
      owner: "worker-1",
      priority: 8,
      live: false,
    },
    {
      id: "b-i2",
      summary: "Reproduce: run the flaky shard 20x and record failures",
      state: "done",
      owner: "worker-2",
      priority: 7,
      live: false,
    },
    {
      id: "b-i3",
      summary: "Patch the runner: per-attempt timeout + bounded retries",
      state: "done",
      owner: "worker-1",
      priority: 8,
      live: false,
    },
    {
      id: "b-i4",
      summary: "Verify: 40 clean runs after the patch",
      state: "done",
      owner: "worker-2",
      priority: 7,
      live: false,
    },
  ],
};

// intentsFor: seeds (or graph-derived fallback) with the live-overlay applied.
// Only a running task can have live work, so the fallback for unknown tasks
// mirrors task 41's shapes.
export function intentsFor(taskID: number): MockIntent[] {
  const task = [...tasks, ...tasks2].find((t) => t.id === taskID);
  const seeds = intentSeeds[taskID] ?? intentSeeds[41];
  return seeds.map((i) => {
    const ov = intentOverlay.get(`${taskID}:${i.id}`);
    const live = (ov?.live ?? i.live) && (task?.running ?? false);
    return { ...i, ...(ov?.state ? { state: ov.state } : {}), live };
  });
}

// Overlay state written by pause/resume/messages. Keyed "taskID:intentID".
const intentOverlay = new Map<string, { state?: string; live?: boolean }>();

export function intentSetState(taskID: number, intentID: string, patch: { state?: string; live?: boolean }): void {
  const key = `${taskID}:${intentID}`;
  intentOverlay.set(key, { ...intentOverlay.get(key), ...patch });
}

// findIntent resolves one intent fixture or throws the contract's 404 text.
export function findIntent(taskID: number, intentID: string): MockIntent {
  const intent = intentsFor(taskID).find((i) => i.id === intentID);
  if (!intent) throw new Error(`intent not found: ${intentID}`);
  return intent;
}

// Intent messages (paused-only delivery): the engine's detached run journals
// the human turn (worker "user", kind "user") on the intent's node before the
// continuation runs — mock lands the same rows on the task's activity tail,
// then a mocked continuation result ~1.5s later.
export function intentJournal(taskID: number, intentID: string, message: string): void {
  chatTails.push({
    id: chatEventID(),
    task_id: taskID,
    node_id: intentID,
    worker: "user",
    kind: "user",
    summary: message,
    ts: new Date().toISOString(),
  });
  setTimeout(() => {
    chatTails.push({
      id: chatEventID(),
      task_id: taskID,
      node_id: intentID,
      worker: "worker-2",
      kind: "result",
      summary: `Continued with your steering: "${message.slice(0, 60)}" — narrowed the check to the shard timeout budget and resumed.`,
      ts: new Date().toISOString(),
    });
  }, 1500);
}

// ── Conversations ────────────────────────────────────────────────────────────
// Standalone chats bound to one of the three builtin agent identities
// (planner | mainagent | worker). Rows mirror db.Conversation /
// db.ConvActivity; the human turn journals worker "user" kind "user", the
// agent's answer lands as kind "result".

export interface MockConversation {
  id: number;
  agent_key: string;
  title: string;
  pinned: boolean;
  pinned_at?: string;
  created_at: string;
  updated_at: string;
  running: boolean;
}

let convSeq = 0;
function nextConvID(): number {
  convSeq += 1;
  return 500 + convSeq;
}

function convRow(
  id: number,
  worker: string,
  kind: string,
  summary: string,
  detail?: string,
  isError = false,
): ConversationEvent {
  return {
    id,
    worker,
    kind,
    ...(detail ? { detail } : {}),
    is_error: isError,
    summary,
    created_at: new Date().toISOString(),
  };
}

export const conversations: MockConversation[] = [
  {
    id: 501,
    agent_key: "planner",
    title: "Plan the CI flake follow-up",
    pinned: true,
    pinned_at: "2026-11-26T08:00:00Z",
    created_at: "2026-11-26T07:30:00Z",
    updated_at: "2026-11-26T08:05:00Z",
    running: false,
  },
  {
    id: 502,
    agent_key: "mainagent",
    title: "",
    pinned: false,
    created_at: "2026-11-26T09:00:00Z",
    updated_at: "2026-11-26T09:02:00Z",
    running: false,
  },
  {
    id: 503,
    agent_key: "worker",
    title: "Worker consult: retry caps",
    pinned: false,
    created_at: "2026-11-26T10:00:00Z",
    updated_at: "2026-11-26T10:01:00Z",
    running: false,
  },
];

export const convActivity = new Map<number, ConversationEvent[]>([
  [
    501,
    [
      convRow(1, "user", "user", "Should we re-shard the CI test job or just bump the per-shard timeout?"),
      convRow(
        2,
        "planner",
        "result",
        "Re-sharding is the safer fix: the flake clusters in shard 3, and raising the timeout masks the shared budget problem. Split the job into 4 shards and keep 30s per attempt.",
      ),
    ],
  ],
  [
    502,
    [
      convRow(3, "user", "user", "Summarize the audit result in one line."),
      convRow(
        4,
        "mainagent",
        "result",
        "The flake is a per-shard timeout budget shared across retry attempts; fixed by moving the deadline inside the attempt loop (40/40 clean runs after).",
      ),
    ],
  ],
  [
    503,
    [
      convRow(5, "user", "user", "Why cap retries at 3 instead of 5?"),
      convRow(
        6,
        "worker",
        "result",
        "Three attempts cover the observed 15% failure rate with margin; five attempts risk compounding a systematic failure into a long stall.",
      ),
    ],
  ],
]);

export function conversationCreate(agentKey: string, title: string): MockConversation {
  const now = new Date().toISOString();
  const conv: MockConversation = {
    id: nextConvID(),
    agent_key: agentKey,
    title,
    pinned: false,
    created_at: now,
    updated_at: now,
    running: false,
  };
  conversations.unshift(conv);
  convActivity.set(conv.id, []);
  return conv;
}

// conversationReply journals the human turn immediately and lands a mocked
// agent reply ~1.2s later (same shape as the task chat tail, conversation-
// scoped so conversationStreamSubscribe fans it out).
export function conversationReply(convID: number, text: string): void {
  const conv = conversations.find((c) => c.id === convID);
  if (!conv) throw new Error(`conversation not found: ${convID}`);
  const rows = convActivity.get(convID) ?? [];
  const base = rows.reduce((m, r) => Math.max(m, r.id), 0);
  rows.push(convRow(base + 1, "user", "user", text));
  conv.running = true;
  // First-turn auto-title (mirrors ARTEX: an empty title takes the opener).
  if (!conv.title) conv.title = text.slice(0, 40);
  conv.updated_at = new Date().toISOString();
  convActivity.set(convID, rows);
  setTimeout(() => {
    const list = convActivity.get(convID) ?? [];
    const last = list.reduce((m, r) => Math.max(m, r.id), 0);
    list.push(
      convRow(
        last + 1,
        conv.agent_key,
        "result",
        `Mock reply from the ${conv.agent_key} agent. You asked: "${text.slice(0, 80)}"`,
      ),
    );
    conv.running = false;
    conv.updated_at = new Date().toISOString();
    convActivity.set(convID, list);
  }, 1200);
}

export function conversationStop(convID: number): void {
  const conv = conversations.find((c) => c.id === convID);
  if (!conv) throw new Error(`conversation not found: ${convID}`);
  conv.running = false;
}

// ── Side questions ───────────────────────────────────────────────────────────
// In-memory request store (the Go side is in-memory too); the stream replays
// the lifecycle events that have fired so far, then flows the rest live.

export type MockSideqStatus = "started" | "snapshot_taken" | "answered" | "failed" | "timed_out" | "cancelled";

export interface MockSideQuestion {
  /** Wire id, matching the server's string request ids ("sq-N" here). */
  id: string;
  parentKey: string;
  question: string;
  status: MockSideqStatus;
  answer: string;
  error?: string;
  createdAt: number;
}

export const sideQuestions = new Map<string, MockSideQuestion>();
let sideqSeq = 0;

export function sideQuestionCreate(parentKey: string, question: string): MockSideQuestion {
  sideqSeq += 1;
  const id = `sq-${sideqSeq}`;
  const req: MockSideQuestion = {
    id,
    parentKey,
    question,
    status: "started",
    answer: "",
    createdAt: Date.now(),
  };
  sideQuestions.set(id, req);
  // Snapshot lands quickly; the answer ~1.6s later (bounded by the server's
  // 120s budget in real life — the mock compresses so the UI is observable).
  setTimeout(() => {
    if (req.status !== "started") return;
    req.status = "snapshot_taken";
  }, 250);
  setTimeout(() => {
    if (req.status !== "snapshot_taken") return;
    req.status = "answered";
    req.answer = `Mock answer over the frozen snapshot — you asked: "${question.slice(0, 80)}". The snapshot was taken at admission, so later parent activity does not affect this answer.`;
  }, 1600);
  return req;
}

export function sideQuestionCancel(id: string): void {
  const req = sideQuestions.get(id);
  if (!req) throw new Error(`side question not found: ${id}`);
  if (req.status === "answered" || req.status === "failed" || req.status === "timed_out") return;
  req.status = "cancelled";
}
