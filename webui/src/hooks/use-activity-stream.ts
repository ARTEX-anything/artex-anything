"use client";

import * as React from "react";

import { mergeActivities } from "@/lib/activity-merge";
import { api, sseUrl } from "@/lib/api";
import { MOCK } from "@/lib/mock/enabled";
import { type MockStreamHandle, mockStreamSubscribe } from "@/lib/mock/handler";
import type { Event, StreamEvent } from "@/lib/types";

export interface ActivityStreamState {
  activity: Event[];
  /** SSE connection is open (or mock stream is flowing). */
  live: boolean;
  /** Initial backlog GET has settled (success or failure). */
  loaded: boolean;
  error: string | null;
}

export interface UseActivityStreamOptions {
  /** Fetch the backlog with ?detail=1 so lazily-rendered blocks have bodies. */
  detail?: boolean;
  onEvent?: (e: StreamEvent) => void;
}

// The __overflow__ sentinel means the server dropped us as a slow consumer and
// closed the stream. The browser may or may not auto-reconnect after a server
// close; we don't rely on it — tear down and reconnect explicitly with
// ?after=cursor so the store replays the gap (the DB is the source of truth).
const OVERFLOW_KIND = "__overflow__";

// useActivityStream: GET backlog → SSE tail, merged dedup-by-id.
//
// - The initial GET /tasks/:id/activity?after=0 covers history; the cursor
//   (last row id) seeds the SSE ?after= so there is no gap. Overlap that does
//   occur (server replay batching, Last-Event-ID resume) is deduped by
//   mergeActivities.
// - EventSource auto-reconnects and re-sends Last-Event-ID (our `id:` lines ==
//   persisted activity ids), so a dropped link self-heals from the DB.
// - Manual reconnect (after __overflow__ or an error that left us closed) uses
//   BOTH: the browser sends Last-Event-ID automatically, and we pass ?after=
//   explicitly — the server's Last-Event-ID wins over the query; the query
//   covers EventSource implementations that don't send the header.
export function useActivityStream(taskID: number | null, options?: UseActivityStreamOptions): ActivityStreamState {
  const { detail = false, onEvent } = options ?? {};
  const [activity, setActivity] = React.useState<Event[]>([]);
  const [live, setLive] = React.useState(false);
  const [loaded, setLoaded] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);

  const esRef = React.useRef<EventSource | null>(null);
  const mockRef = React.useRef<MockStreamHandle | null>(null);
  const cursorRef = React.useRef(0);
  const onEventRef = React.useRef(onEvent);
  onEventRef.current = onEvent;

  const ingest = React.useCallback((e: StreamEvent) => {
    cursorRef.current = Math.max(cursorRef.current, e.id);
    setActivity((current) => mergeActivities(current, [e as Event]));
    onEventRef.current?.(e);
  }, []);

  const connect = React.useCallback(() => {
    if (taskID == null) return;
    esRef.current?.close();
    mockRef.current?.close();
    const handleFrame = (e: StreamEvent) => {
      if (e.kind === OVERFLOW_KIND) {
        setLive(false);
        connect();
        return;
      }
      ingest(e);
    };
    if (MOCK) {
      mockRef.current = mockStreamSubscribe(taskID, cursorRef.current, handleFrame, () => setLive(true));
      return;
    }
    const es = new EventSource(sseUrl(api.taskActivityStreamPath(taskID, cursorRef.current)));
    esRef.current = es;
    es.onopen = () => setLive(true);
    es.onerror = () => {
      // EventSource auto-reconnects (with Last-Event-ID); just reflect liveness.
      setLive(false);
    };
    es.onmessage = (e) => {
      let parsed: StreamEvent;
      try {
        parsed = JSON.parse(e.data) as StreamEvent;
      } catch {
        return; // ignore malformed frame
      }
      handleFrame(parsed);
    };
  }, [taskID, ingest]);

  React.useEffect(() => {
    if (taskID == null) {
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

    // Backlog first, SSE from the snapshot cursor — history covers id ≤ cursor,
    // the stream covers id > cursor, overlap is deduped by id.
    api
      .taskActivity(taskID, { after: 0, detail })
      .then((r) => {
        if (!alive) return;
        setActivity((current) => mergeActivities(current, r.activity));
        cursorRef.current = r.activity.length ? r.activity[r.activity.length - 1].id : 0;
        setLoaded(true);
        connect();
      })
      .catch((e: unknown) => {
        if (!alive) return;
        setError((e as Error).message ?? "failed to load activity");
        setLoaded(true); // nothing more will arrive; show the error state
      });

    return () => {
      alive = false;
      esRef.current?.close();
      esRef.current = null;
      mockRef.current?.close();
      mockRef.current = null;
    };
  }, [taskID, detail, connect]);

  return { activity, live, loaded, error };
}
