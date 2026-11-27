// Pure channel-filter predicates and intent-supervision gating for the
// sessions/channels view. Kept free of React/DOM so node --test can exercise
// them directly (see channels.test.mjs).
//
// Channel semantics (mirror the server's stream filters — server/chat.go,
// server/activity.go):
//   main    → activity rows with worker=="main" (the HITL chat role)
//   planner → activity rows with worker=="planner" (hint ledger + planner
//             channel user turns, also journalled as worker="planner")
//   intent  → activity rows whose node_id equals the intent's id (the
//             ?node_id= stream filter; ids are decimal strings at this
//             boundary, normalized by api.ts like graph node ids)

import type { Event } from "./types";

export function isMainChatRow(e: Event): boolean {
  // Errors from other workers are engine noise, not chat; main's own error
  // rows are the failed-turn case and stay.
  return e.worker === "main" && (e.kind === "user" || e.kind === "result" || e.kind === "error");
}

export function isPlannerChatRow(e: Event): boolean {
  // The planner channel shows the planner's own rows: the hint-ledger user
  // turns, planner round markers, and its conversational outputs. Usage /
  // approval / tool rows from the engine loop stay out of the chat view.
  return (
    e.worker === "planner" &&
    (e.kind === "user" || e.kind === "round" || e.kind === "result" || e.kind === "error" || e.kind === "hint")
  );
}

export function isIntentRow(e: Event, intentID: number): boolean {
  // node_id is an opaque decimal string at this boundary (api.ts normalizes
  // int64 node ids exactly like graph node ids); the intent id is a number.
  return e.node_id === String(intentID);
}

// ── Intent supervision gating ────────────────────────────────────────────────
// The engine contract: pause a LIVE intent, resume a PAUSED one, and message
// ONLY a paused one (POST /intents/:id/messages → 409 otherwise). `live` is
// the current run's "a worker holds this" flag — authoritative for pause, in
// addition to a running state.

export function intentCanPause(state: string, live: boolean): boolean {
  return live && state !== "paused" && state !== "done" && state !== "failed" && state !== "stopped";
}

export function intentCanResume(state: string): boolean {
  return state === "paused";
}

export function intentCanMessage(state: string): boolean {
  return state === "paused";
}

// intentGateCopy keys the explanation shown when the intent-channel composer
// is disabled (running = steer by pausing first; anything else = no live
// worker to steer). Paused (composer enabled) needs no copy.
export type IntentGate = "paused" | "running" | "idle";

export function intentGate(state: string): IntentGate {
  if (state === "paused") return "paused";
  if (state === "running" || state === "open") return "running";
  return "idle";
}
