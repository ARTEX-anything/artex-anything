"use client";

import * as React from "react";

import { api, sseUrl } from "@/lib/api";
import { MOCK } from "@/lib/mock/enabled";
import { type MockStreamHandle, mockSideQuestionSubscribe } from "@/lib/mock/handler";
import {
  applySideQuestionEvent,
  IDLE_SIDE_QUESTION,
  isSideQuestionRunning,
  type SideQuestionState,
} from "@/lib/side-questions";
import type { SideQuestionParent, SideQuestionStreamEvent } from "@/lib/types";

export interface UseSideQuestions {
  state: SideQuestionState;
  /** True while the panel should show a spinner + cancel button. */
  running: boolean;
  ask: (question: string) => void;
  cancel: () => void;
  /** Reset back to the closed/idle panel (dismiss). */
  reset: () => void;
}

// useSideQuestions drives one side question at a time for a parent channel:
// POST /api/side-questions (202 {id}) → GET /api/side-questions/:id/stream
// (SSE lifecycle: started → snapshot_taken → answer_done | failed |
// timed_out | cancelled), with POST .../cancel while running.
export function useSideQuestions(parent: SideQuestionParent | null): UseSideQuestions {
  const [state, setState] = React.useState<SideQuestionState>(IDLE_SIDE_QUESTION);
  const esRef = React.useRef<EventSource | null>(null);
  const mockRef = React.useRef<MockStreamHandle | null>(null);
  const idRef = React.useRef<string | null>(null);
  // Parent identity for effect re-runs: asking about a different channel
  // closes the old question's stream and resets the panel.
  const parentKey = parent ? `${parent.type}:${parent.task_id ?? ""}:${parent.id}` : null;

  const closeStream = React.useCallback(() => {
    esRef.current?.close();
    esRef.current = null;
    mockRef.current?.close();
    mockRef.current = null;
  }, []);

  const reset = React.useCallback(() => {
    closeStream();
    idRef.current = null;
    setState(IDLE_SIDE_QUESTION);
  }, [closeStream]);

  const openStream = React.useCallback(
    (id: string) => {
      closeStream();
      const handleFrame = (raw: unknown) => {
        let e: SideQuestionStreamEvent;
        try {
          e = raw as SideQuestionStreamEvent;
          if (typeof e.kind !== "string") return;
        } catch {
          return;
        }
        setState((current) => applySideQuestionEvent(current, e));
      };
      if (MOCK) {
        mockRef.current = mockSideQuestionSubscribe(id, handleFrame);
        return;
      }
      const es = new EventSource(sseUrl(api.sideQuestionStreamPath(id)));
      esRef.current = es;
      es.onmessage = (msg) => {
        try {
          handleFrame(JSON.parse(msg.data));
        } catch {
          // ignore malformed frame
        }
      };
    },
    [closeStream],
  );

  const ask = React.useCallback(
    (question: string) => {
      const q = question.trim();
      if (!q || !parent || isSideQuestionRunning(state.phase)) return;
      setState({ phase: "sending", id: null, answer: null, error: null });
      api
        .sideQuestionCreate({ parent, question: q })
        .then((r) => {
          idRef.current = r.request.id;
          setState({ phase: "thinking", id: r.request.id, answer: null, error: null });
          openStream(r.request.id);
        })
        .catch((e: unknown) => {
          setState({ phase: "failed", id: null, answer: null, error: (e as Error).message });
        });
    },
    [parent, state.phase, openStream],
  );

  const cancel = React.useCallback(() => {
    const id = idRef.current;
    if (id == null) {
      reset();
      return;
    }
    // Fire-and-forget: the stream's cancelled frame settles the panel. A
    // failed cancel still gets the terminal timeout from the server.
    api.sideQuestionCancel(id).catch(() => {
      // swallow: the server's own timeout is the fallback terminal state
    });
  }, [reset]);

  // Switching parents (or unmounting) abandons the current question.
  // biome-ignore lint/correctness/useExhaustiveDependencies: parentKey is the re-trigger — a parent switch must reset the panel even though the value itself is unread.
  React.useEffect(() => {
    reset();
    return closeStream;
  }, [parentKey, reset, closeStream]);

  return { state, running: isSideQuestionRunning(state.phase), ask, cancel, reset };
}
