"use client";

import * as React from "react";

import type { TranscriptEvent } from "@/components/transcript";
import { api, sseUrl } from "@/lib/api";
import { MOCK } from "@/lib/mock/enabled";
import { type MockStreamHandle, mockConversationSubscribe } from "@/lib/mock/handler";
import type { ConversationEvent } from "@/lib/types";

export interface ConversationStreamState {
  /** Merged transcript rows (created_at → ts at the boundary) in id order. */
  activity: TranscriptEvent[];
  /** SSE connection is open (or the mock stream is flowing). */
  live: boolean;
  /** Initial backlog GET has settled (success or failure). */
  loaded: boolean;
  error: string | null;
}

// normalizeConvRow maps a conversation event onto the transcript row shape:
// created_at → ts, so the shared Transcript renderer needs no fork.
function normalizeConvRow(e: ConversationEvent): TranscriptEvent {
  return {
    id: e.id,
    ...(e.worker ? { worker: e.worker } : {}),
    ...(e.kind ? { kind: e.kind as TranscriptEvent["kind"] } : {}),
    ...(e.tool ? { tool: e.tool } : {}),
    ...(e.is_error ? { is_error: e.is_error } : {}),
    summary: e.summary,
    ...(e.detail ? { detail: e.detail } : {}),
    ts: e.created_at,
  };
}

function mergeById(current: TranscriptEvent[], incoming: TranscriptEvent[]): TranscriptEvent[] {
  const byId = new Map<number, TranscriptEvent>();
  for (const e of current) byId.set(e.id, e);
  for (const e of incoming) byId.set(e.id, e);
  return [...byId.values()].sort((a, b) => a.id - b.id);
}

// useConversationStream: GET backlog → SSE tail for one standalone
// conversation, mirroring useActivityStream's merge/reconnect discipline but
// against /api/conversations/:id/* (no worker/channel filter — the stream is
// already conversation-scoped).
export function useConversationStream(conversationID: number | null): ConversationStreamState {
  const [activity, setActivity] = React.useState<TranscriptEvent[]>([]);
  const [live, setLive] = React.useState(false);
  const [loaded, setLoaded] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);

  const esRef = React.useRef<EventSource | null>(null);
  const mockRef = React.useRef<MockStreamHandle | null>(null);
  const cursorRef = React.useRef(0);

  const ingest = React.useCallback((e: ConversationEvent) => {
    cursorRef.current = Math.max(cursorRef.current, e.id);
    setActivity((current) => mergeById(current, [normalizeConvRow(e)]));
  }, []);

  const connect = React.useCallback(() => {
    if (conversationID == null) return;
    esRef.current?.close();
    mockRef.current?.close();
    const handleFrame = (raw: unknown) => {
      let parsed: ConversationEvent;
      try {
        parsed = raw as ConversationEvent;
        if (typeof parsed.id !== "number") return;
      } catch {
        return; // ignore malformed frame
      }
      ingest(parsed);
    };
    if (MOCK) {
      mockRef.current = mockConversationSubscribe(conversationID, cursorRef.current, handleFrame, () => setLive(true));
      return;
    }
    const es = new EventSource(sseUrl(api.conversationStreamPath(conversationID)));
    esRef.current = es;
    es.onopen = () => setLive(true);
    es.onerror = () => setLive(false); // EventSource auto-reconnects with Last-Event-ID
    es.onmessage = (e) => {
      try {
        handleFrame(JSON.parse(e.data));
      } catch {
        // ignore malformed frame
      }
    };
  }, [conversationID, ingest]);

  React.useEffect(() => {
    if (conversationID == null) {
      setActivity([]);
      setLive(false);
      setLoaded(false);
      setError(null);
      cursorRef.current = 0;
      return;
    }
    let alive = true;
    setActivity([]);
    setLive(false);
    setLoaded(false);
    setError(null);
    cursorRef.current = 0;

    // Full replay first (after=0), SSE from the snapshot cursor — same
    // gap-free meet as the task activity stream.
    api
      .conversationActivity(conversationID, { after: 0 })
      .then((r) => {
        if (!alive) return;
        const rows = r.activity.map(normalizeConvRow);
        setActivity((current) => mergeById(current, rows));
        cursorRef.current = r.activity.length ? r.activity[r.activity.length - 1].id : 0;
        setLoaded(true);
        connect();
      })
      .catch((e: unknown) => {
        if (!alive) return;
        setError((e as Error).message ?? "failed to load conversation");
        setLoaded(true);
      });

    return () => {
      alive = false;
      esRef.current?.close();
      esRef.current = null;
      mockRef.current?.close();
      mockRef.current = null;
    };
  }, [conversationID, connect]);

  return { activity, live, loaded, error };
}

// conversationDetailProvider builds the Transcript DetailProvider for one
// conversation: detail blobs are lazy (stream frames omit them), fetched with
// ?detail=1 and cached per row id — the same pattern as createDetailProvider.
export function useConversationDetailProvider(conversationID: number | null) {
  return React.useMemo(() => {
    if (conversationID == null) {
      return { getDetail: (_id: number, fallback: string) => Promise.resolve(fallback) };
    }
    const cache = new Map<number, Promise<string>>();
    return {
      getDetail(id: number, fallback: string) {
        let p = cache.get(id);
        if (!p) {
          p = api
            .conversationActivity(conversationID, { after: 0, detail: true })
            .then((r) => r.activity.find((e) => e.id === id)?.detail ?? fallback)
            .catch(() => fallback);
          cache.set(id, p);
        }
        return p;
      },
    };
  }, [conversationID]);
}
