import {
  intentCanMessage,
  intentCanPause,
  intentCanResume,
  intentGate,
  isIntentRow,
  isMainChatRow,
  isPlannerChatRow,
} from "./channels.ts";
import assert from "node:assert/strict";
import test from "node:test";

const row = (over) => ({
  id: 1,
  task_id: 41,
  worker: "main",
  kind: "user",
  summary: "hi",
  ts: "2026-11-26T07:12:00Z",
  ...over,
});

test("isMainChatRow keeps main's user/result/error rows only", () => {
  assert.ok(isMainChatRow(row({ worker: "main", kind: "user" })));
  assert.ok(isMainChatRow(row({ worker: "main", kind: "result" })));
  assert.ok(isMainChatRow(row({ worker: "main", kind: "error" })));
  // other workers' rows and main's non-chat rows are engine noise
  assert.ok(!isMainChatRow(row({ worker: "worker-1", kind: "error" })));
  assert.ok(!isMainChatRow(row({ worker: "main", kind: "tool_use" })));
  assert.ok(!isMainChatRow(row({ worker: "planner", kind: "user" })));
});

test("isPlannerChatRow keeps the planner ledger slice", () => {
  assert.ok(isPlannerChatRow(row({ worker: "planner", kind: "user" })));
  assert.ok(isPlannerChatRow(row({ worker: "planner", kind: "round" })));
  assert.ok(isPlannerChatRow(row({ worker: "planner", kind: "result" })));
  assert.ok(isPlannerChatRow(row({ worker: "planner", kind: "hint" })));
  assert.ok(!isPlannerChatRow(row({ worker: "planner", kind: "usage" })));
  assert.ok(!isPlannerChatRow(row({ worker: "main", kind: "user" })));
});

test("isIntentRow matches the intent's node_id in decimal-string form", () => {
  assert.ok(isIntentRow(row({ node_id: "42" }), 42));
  assert.ok(!isIntentRow(row({ node_id: "43" }), 42));
  // task-level rows carry no node_id and belong to no intent channel
  assert.ok(!isIntentRow(row({}), 42));
});

test("isIntentRow admits claim rows so intent channels show their pickup line", () => {
  // a worker's claim on intent 42 (node_id = the intent id) lands in that
  // intent's channel; the node_id filter is kind-agnostic by design.
  assert.ok(isIntentRow(row({ node_id: "42", worker: "worker-1", kind: "claim" }), 42));
  assert.ok(!isIntentRow(row({ node_id: "43", worker: "worker-2", kind: "claim" }), 42));
  // task-level system rows (no node_id) never leak into intent channels
  assert.ok(!isIntentRow(row({ worker: "engine", kind: "claim" }), 42));
});

test("isMainChatRow keeps the seeded task-goal opener row", () => {
  // the server journals the task goal as the FIRST main-chat row at creation
  // (worker "main", kind "user", detail = the description).
  assert.ok(isMainChatRow(row({ worker: "main", kind: "user", summary: "the goal", detail: "long description…" })));
});

test("intent supervision gating matches the engine contract", () => {
  // pause: only a live, still-active intent
  assert.ok(intentCanPause("running", true));
  assert.ok(intentCanPause("open", true));
  assert.ok(!intentCanPause("running", false));
  assert.ok(!intentCanPause("paused", true));
  assert.ok(!intentCanPause("done", true));
  // resume: only paused
  assert.ok(intentCanResume("paused"));
  assert.ok(!intentCanResume("running"));
  // message: ONLY paused (409 otherwise)
  assert.ok(intentCanMessage("paused"));
  assert.ok(!intentCanMessage("running"));
  assert.ok(!intentCanMessage("done"));
});

test("intentGate maps states onto composer explanations", () => {
  assert.equal(intentGate("paused"), "paused");
  assert.equal(intentGate("running"), "running");
  assert.equal(intentGate("open"), "running");
  assert.equal(intentGate("done"), "idle");
  assert.equal(intentGate("failed"), "idle");
  assert.equal(intentGate("anything-else"), "idle");
});
