import { applySideQuestionEvent, IDLE_SIDE_QUESTION, isSideQuestionRunning, isTerminal } from "./side-questions.ts";
import assert from "node:assert/strict";
import test from "node:test";

// Frames mirror the server's sideq.Event JSON: {seq, kind, answer?, error?, at}.
// The request id is not carried by frames — the hook sets it from the POST.

test("progress frames move the state to thinking", () => {
  let s = { ...IDLE_SIDE_QUESTION, phase: "sending", id: "sq-1" };
  s = applySideQuestionEvent(s, { seq: 1, kind: "started", at: "2026-01-01T00:00:00Z" });
  assert.equal(s.phase, "thinking");
  assert.equal(s.id, "sq-1");
  s = applySideQuestionEvent(s, { seq: 2, kind: "snapshot_taken", at: "2026-01-01T00:00:00Z" });
  assert.equal(s.phase, "thinking");
});

test("answer_done lands the answer text", () => {
  const s = applySideQuestionEvent(
    { ...IDLE_SIDE_QUESTION, phase: "thinking", id: "sq-1" },
    { seq: 3, kind: "answer_done", answer: "42", at: "2026-01-01T00:00:01Z" },
  );
  assert.equal(s.phase, "answered");
  assert.equal(s.answer, "42");
  assert.equal(s.error, null);
});

test("terminal frames carry their reason", () => {
  const failed = applySideQuestionEvent(
    { ...IDLE_SIDE_QUESTION, phase: "thinking", id: "sq-2" },
    { seq: 3, kind: "failed", error: "no provider", at: "2026-01-01T00:00:01Z" },
  );
  assert.equal(failed.phase, "failed");
  assert.equal(failed.error, "no provider");

  const timedOut = applySideQuestionEvent(
    { ...IDLE_SIDE_QUESTION, phase: "thinking", id: "sq-2" },
    { seq: 3, kind: "timed_out", at: "2026-01-01T00:00:01Z" },
  );
  assert.equal(timedOut.phase, "timed_out");

  const cancelled = applySideQuestionEvent(
    { ...IDLE_SIDE_QUESTION, phase: "thinking", id: "sq-2" },
    { seq: 3, kind: "cancelled", at: "2026-01-01T00:00:01Z" },
  );
  assert.equal(cancelled.phase, "cancelled");
  assert.equal(cancelled.error, null);
});

test("a terminal state never regresses on late progress frames", () => {
  const answered = { phase: "answered", id: "sq-3", answer: "done", error: null };
  const s = applySideQuestionEvent(answered, { seq: 4, kind: "started", at: "2026-01-01T00:00:02Z" });
  assert.equal(s, answered);
});

test("unknown event kinds are ignored (forward compatibility)", () => {
  const s = applySideQuestionEvent(IDLE_SIDE_QUESTION, { seq: 1, kind: "mystery", at: "2026-01-01T00:00:00Z" });
  assert.equal(s, IDLE_SIDE_QUESTION);
});

test("running/terminal classification drives the cancel affordance", () => {
  assert.ok(isSideQuestionRunning("sending"));
  assert.ok(isSideQuestionRunning("thinking"));
  assert.ok(!isSideQuestionRunning("answered"));
  assert.ok(!isSideQuestionRunning("idle"));
  assert.ok(!isTerminal("thinking"));
  assert.ok(isTerminal("cancelled"));
  assert.ok(isTerminal("timed_out"));
});
