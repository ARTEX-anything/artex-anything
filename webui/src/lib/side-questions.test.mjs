import { applySideQuestionEvent, IDLE_SIDE_QUESTION, isSideQuestionRunning, isTerminal } from "./side-questions.ts";
import assert from "node:assert/strict";
import test from "node:test";

test("progress frames move the state to thinking", () => {
  let s = { ...IDLE_SIDE_QUESTION, phase: "sending", id: null };
  s = applySideQuestionEvent(s, { event: "started", id: 7, status: "started" });
  assert.equal(s.phase, "thinking");
  assert.equal(s.id, 7);
  s = applySideQuestionEvent(s, { event: "snapshot_taken", id: 7, status: "snapshot_taken" });
  assert.equal(s.phase, "thinking");
});

test("answer_done lands the answer text", () => {
  const s = applySideQuestionEvent(
    { ...IDLE_SIDE_QUESTION, phase: "thinking", id: 7 },
    { event: "answer_done", id: 7, status: "answered", answer: "42" },
  );
  assert.equal(s.phase, "answered");
  assert.equal(s.answer, "42");
  assert.equal(s.error, null);
});

test("terminal frames carry their reason", () => {
  const failed = applySideQuestionEvent(
    { ...IDLE_SIDE_QUESTION, phase: "thinking", id: 1 },
    {
      event: "failed",
      id: 1,
      status: "failed",
      error: "no provider",
    },
  );
  assert.equal(failed.phase, "failed");
  assert.equal(failed.error, "no provider");

  const timedOut = applySideQuestionEvent(
    { ...IDLE_SIDE_QUESTION, phase: "thinking", id: 1 },
    {
      event: "timed_out",
      id: 1,
      status: "timed_out",
    },
  );
  assert.equal(timedOut.phase, "timed_out");

  const cancelled = applySideQuestionEvent(
    { ...IDLE_SIDE_QUESTION, phase: "thinking", id: 1 },
    {
      event: "cancelled",
      id: 1,
      status: "cancelled",
    },
  );
  assert.equal(cancelled.phase, "cancelled");
  assert.equal(cancelled.error, null);
});

test("a terminal state never regresses on late progress frames", () => {
  const answered = { phase: "answered", id: 3, answer: "done", error: null };
  const s = applySideQuestionEvent(answered, { event: "started", id: 3, status: "started" });
  assert.equal(s, answered);
});

test("unknown event names are ignored (forward compatibility)", () => {
  const s = applySideQuestionEvent(IDLE_SIDE_QUESTION, { event: "mystery", id: 9, status: "started" });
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
