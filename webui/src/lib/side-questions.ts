// Side-question lifecycle mapping — the pure half of the use-side-questions
// hook. The SSE stream carries the lifecycle frames in order (started →
// snapshot_taken → answer_done | failed | timed_out | cancelled); this module
// folds them into the compact view state the panel renders, and is kept free
// of React so node --test can exercise the mapping directly.

import type { SideQuestionStreamEvent } from "./types";

export type SideQuestionPhase =
  | "idle" // nothing asked yet
  | "sending" // POST in flight, no id yet
  | "thinking" // stream open, snapshot/answer in progress
  | "answered" // terminal success; answer holds the text
  | "failed" // terminal error; error holds the reason
  | "timed_out" // terminal: the 120s budget elapsed
  | "cancelled"; // terminal: cancelled by the user (or another client)

export interface SideQuestionState {
  phase: SideQuestionPhase;
  id: number | null;
  answer: string | null;
  error: string | null;
}

export const IDLE_SIDE_QUESTION: SideQuestionState = {
  phase: "idle",
  id: null,
  answer: null,
  error: null,
};

// applySideQuestionEvent folds one SSE frame into the current state. Frames
// may arrive out of order across a reconnect — any terminal frame wins over a
// progress frame, and a terminal frame never regresses. Unknown event names
// are ignored (forward compatibility) and malformed frames keep the state
// unchanged.
export function applySideQuestionEvent(current: SideQuestionState, e: SideQuestionStreamEvent): SideQuestionState {
  switch (e.event) {
    case "started":
    case "snapshot_taken":
      // Progress frames never overwrite a terminal state.
      if (isTerminal(current.phase)) return current;
      return { ...current, phase: "thinking", id: e.id ?? current.id };
    case "answer_done":
      return { ...current, phase: "answered", id: e.id ?? current.id, answer: e.answer ?? "", error: null };
    case "failed":
      return { ...current, phase: "failed", id: e.id ?? current.id, error: e.error ?? "failed" };
    case "timed_out":
      return { ...current, phase: "timed_out", id: e.id ?? current.id, error: "timed out" };
    case "cancelled":
      return { ...current, phase: "cancelled", id: e.id ?? current.id, error: null };
    default:
      return current;
  }
}

export function isTerminal(phase: SideQuestionPhase): boolean {
  return phase === "answered" || phase === "failed" || phase === "timed_out" || phase === "cancelled";
}

// isSideQuestionRunning: true while the panel should show the spinner + cancel
// button (request sent, no terminal frame yet).
export function isSideQuestionRunning(phase: SideQuestionPhase): boolean {
  return phase === "sending" || phase === "thinking";
}
