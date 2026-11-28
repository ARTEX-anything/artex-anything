import {
  jobHasPendingQuestions,
  normalizeJobQuestion,
  normalizeJobQuestions,
  pendingJobQuestions,
  settledJobQuestions,
} from "./job-questions.ts";
import assert from "node:assert/strict";
import test from "node:test";

// Shapes mirror the server contract: questions: JobQuestion[] on GET /api/jobs
// rows, where a "pending" entry means the surveyor is BLOCKED on the answer.

const wire = {
  index: 1,
  question: "Which repositories should the survey scope to?",
  why: "scope before drafting",
  status: "pending",
  answer: "",
  answered_at: null,
};

test("normalizeJobQuestion passes a well-formed entry through", () => {
  assert.deepEqual(normalizeJobQuestion(wire), wire);
});

test("normalizeJobQuestion coerces missing/ill-typed fields defensively", () => {
  const q = normalizeJobQuestion({ index: "3", status: "weird" });
  assert.equal(q.index, 3);
  assert.equal(q.question, "");
  assert.equal(q.why, "");
  // An unknown status degrades to "pending" — the safe default keeps the
  // composer visible instead of silently hiding the question.
  assert.equal(q.status, "pending");
  assert.equal(q.answer, "");
  assert.equal(q.answered_at, null);
});

test("normalizeJobQuestion rejects non-objects and unusable indexes", () => {
  assert.equal(normalizeJobQuestion(null), null);
  assert.equal(normalizeJobQuestion("nope"), null);
  assert.equal(normalizeJobQuestion({}), null);
  assert.equal(normalizeJobQuestion({ index: 0, question: "x" }), null);
  assert.equal(normalizeJobQuestion({ index: 1.5 }), null);
  assert.equal(normalizeJobQuestion({ index: Number.NaN }), null);
});

test("normalizeJobQuestions: null (Go nil slice) and non-arrays mean no questions", () => {
  assert.deepEqual(normalizeJobQuestions(null), []);
  assert.deepEqual(normalizeJobQuestions(undefined), []);
  assert.deepEqual(normalizeJobQuestions("x"), []);
  assert.deepEqual(normalizeJobQuestions({}), []);
});

test("normalizeJobQuestions drops unusable entries, keeps the rest", () => {
  const qs = normalizeJobQuestions([
    wire,
    { index: 0 },
    42,
    { index: 2, question: "Q2", status: "answered", answer: "A2" },
  ]);
  assert.equal(qs.length, 2);
  assert.equal(qs[0].index, 1);
  assert.equal(qs[1].index, 2);
  assert.equal(qs[1].status, "answered");
  assert.equal(qs[1].answer, "A2");
});

test("pending vs settled split drives composer vs collapsed Q→A", () => {
  const qs = normalizeJobQuestions([
    wire,
    { index: 2, question: "Q2", why: "", status: "answered", answer: "A2", answered_at: "2026-11-28T00:00:00Z" },
    { index: 3, question: "Q3", why: "", status: "abstained", answer: "", answered_at: "2026-11-28T00:00:01Z" },
  ]);
  assert.deepEqual(
    pendingJobQuestions(qs).map((q) => q.index),
    [1],
  );
  assert.deepEqual(
    settledJobQuestions(qs).map((q) => q.index),
    [2, 3],
  );
});

test("jobHasPendingQuestions gates on the pending entries only", () => {
  assert.equal(
    jobHasPendingQuestions({
      id: "job-1",
      kind: "interview",
      status: "running",
      created_at: "2026-11-28T00:00:00Z",
      log: [],
      questions: [wire],
    }),
    true,
  );
  assert.equal(
    jobHasPendingQuestions({
      id: "job-2",
      kind: "interview",
      status: "done",
      created_at: "2026-11-28T00:00:00Z",
      log: [],
      questions: [{ ...wire, status: "answered", answer: "A", answered_at: "2026-11-28T00:00:02Z" }],
    }),
    false,
  );
  // Rows without questions (older servers / non-interview kinds) never gate.
  assert.equal(
    jobHasPendingQuestions({
      id: "job-3",
      kind: "wizard",
      status: "running",
      created_at: "2026-11-28T00:00:00Z",
      log: [],
    }),
    false,
  );
});
