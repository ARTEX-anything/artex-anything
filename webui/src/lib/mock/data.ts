// Static fixtures for the mock backend (CP3 shapes). Seeded deterministic data
// — enough to render the dashboard, transcript, graph, approvals and packs
// pages without the Go server. Written for this project (not copied from
// ARTEX); ARTEX's mock suite was order-of-magnitude larger than this needs.

import type { Approval, Event, GraphData, Health, PackInfo, Task, UsageTotals, Version } from "@/lib/types";

export const health: Health = { ok: true, version: "0.1.0-mock" };
export const version: Version = {
  name: "artex-anything",
  version: "0.1.0-mock",
  model: "mock-model",
  base_url: "http://localhost:11434",
};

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
    worker: "work-1",
    kind: "intent",
    summary: "Enumerate package.json scripts and CI config",
    ts: "2026-11-26T07:12:06Z",
  },
  {
    id: 902,
    task_id: 41,
    node_id: "i1",
    worker: "work-1",
    kind: "tool_use",
    tool: "read",
    summary: 'read(".github/workflows/ci.yml")',
    ts: "2026-11-26T07:12:07Z",
  },
  {
    id: 903,
    task_id: 41,
    node_id: "i1",
    worker: "work-1",
    kind: "tool_result",
    tool: "read",
    summary: "128 lines — 3 jobs (lint, test, build)",
    ts: "2026-11-26T07:12:08Z",
  },
  {
    id: 904,
    task_id: 41,
    node_id: "i1",
    worker: "work-1",
    kind: "tool_use",
    tool: "grep",
    summary: 'grep("flake|retry", "ci")',
    ts: "2026-11-26T07:12:09Z",
  },
  {
    id: 905,
    task_id: 41,
    node_id: "i1",
    worker: "work-1",
    kind: "tool_result",
    tool: "grep",
    summary: "2 matches, both in the test job",
    ts: "2026-11-26T07:12:10Z",
  },
  {
    id: 906,
    task_id: 41,
    node_id: "i2",
    worker: "work-2",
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
    summary: "work-3 session failed: provider timeout after 30s",
    detail: "provider timeout after 30s: context deadline exceeded",
    ts: "2026-11-26T07:12:14Z",
  },
];

// Full detail bodies for rows whose SSE frames omit `detail` (?detail=1).
export const details41: Record<number, string> = {
  902: 'read(".github/workflows/ci.yml")\n\nname: ci\non: [push, pull_request]\njobs:\n  lint: …\n  test: …\n  build: …',
  903: "jobs:\n  lint: biome check .\n  test: go test ./...\n  build: go build ./cmd/artex",
  904: 'grep("flake|retry") → 2 matches:\nL34: retry flaky tests (max 2)\nL58: QUARANTINE list',
  909: "provider timeout after 30s: context deadline exceeded\n(work-3, session i2, attempt 2/2)",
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
  by_worker: { planner: 3210, "work-1": 6112, "work-2": 2018, main: 1000 },
  by_model: { "mock-model": 12340 },
};

export const globalUsage = {
  tasks: { "40": usage41, "41": usage41 },
  total: {
    input_tokens: usage41.input_tokens * 2,
    output_tokens: usage41.output_tokens * 2,
    cache_read_tokens: usage41.cache_read_tokens * 2,
    by_worker: usage41.by_worker,
    by_model: usage41.by_model,
  },
};

export const overview41 = {
  windows: { facts: { total: 24, recent: 6 }, findings: { total: 4, recent: 1 } },
  metrics: { coverage: 0.62, intents_open: 2 },
};
