// Pure helpers for the packs page's interview question surface. The server
// contract puts `questions: JobQuestion[]` on each GET /api/jobs row; both the
// normalization and the pending/settled split live here (no React) so the node
// test runner can exercise them directly.

import type { Job, JobQuestion, JobQuestionStatus } from "@/lib/types";

// The status vocabulary is a closed union on the wire, but a lagging server
// (or a forward-added state) must degrade to "pending" — the safe default is
// to keep showing a composer rather than silently hiding the question.
const STATUSES: JobQuestionStatus[] = ["pending", "answered", "abstained"];

// normalizeJobQuestion coerces one unknown wire entry into a JobQuestion, or
// null when the entry cannot carry a question at all (no usable index).
export function normalizeJobQuestion(raw: unknown): JobQuestion | null {
  if (typeof raw !== "object" || raw === null) return null;
  const r = raw as Record<string, unknown>;
  const index = Number(r.index);
  if (!Number.isInteger(index) || index < 1) return null;
  const status = STATUSES.includes(r.status as JobQuestionStatus) ? (r.status as JobQuestionStatus) : "pending";
  return {
    index,
    question: typeof r.question === "string" ? r.question : "",
    why: typeof r.why === "string" ? r.why : "",
    status,
    answer: typeof r.answer === "string" ? r.answer : "",
    answered_at: typeof r.answered_at === "string" ? r.answered_at : null,
  };
}

// normalizeJobQuestions coerces a whole row's `questions` (Go serializes a nil
// slice as null; anything non-array means "no questions").
export function normalizeJobQuestions(raw: unknown): JobQuestion[] {
  if (!Array.isArray(raw)) return [];
  const out: JobQuestion[] = [];
  for (const entry of raw) {
    const q = normalizeJobQuestion(entry);
    if (q) out.push(q);
  }
  return out;
}

// pendingJobQuestions: the ones blocking the surveyor (composer shown).
export function pendingJobQuestions(questions: JobQuestion[]): JobQuestion[] {
  return questions.filter((q) => q.status === "pending");
}

// settledJobQuestions: answered/abstained — collapse to a one-line Q→A.
export function settledJobQuestions(questions: JobQuestion[]): JobQuestion[] {
  return questions.filter((q) => q.status !== "pending");
}

// jobHasPendingQuestions: the cheap gate the job row uses to decide whether to
// render the blocked-interview question surface at all.
export function jobHasPendingQuestions(job: Job): boolean {
  return pendingJobQuestions(normalizeJobQuestions(job.questions)).length > 0;
}
