"use client";

import * as React from "react";

import { api, sseUrl } from "@/lib/api";
import { MOCK } from "@/lib/mock/enabled";
import { type MockStreamHandle, mockLogsSubscribe } from "@/lib/mock/handler";
import type { LogLine } from "@/lib/types";

export interface LogsStreamState {
  lines: LogLine[];
  /** SSE connection is open (or mock stream is flowing). */
  live: boolean;
  error: string | null;
  /** Empty the view; the cursor is untouched, so live lines keep flowing. */
  clear: () => void;
}

// View cap — the server ring holds 1000 entries; a long-lived tab can exceed
// that, so the view trims the oldest lines the same way the ring does.
const MAX_LINES = 5000;

// useLogsStream: SSE tail over GET /api/logs/stream.
//
// - The first connect replays whatever the ring still holds (?since=0), so the
//   page is never blank; `id: <seq>` frames keep the cursor current.
// - EventSource auto-reconnects and re-sends Last-Event-ID (our `id:` lines ==
//   ring seqs), so a dropped link self-heals and the server replays the gap
//   (the ring is the source of truth — entries evicted before `since` are
//   gone, matching the lossy slow-consumer contract).
// - `: ping` keep-alive frames never reach onmessage (SSE comments), so they
//   are tolerated by construction.
export function useLogsStream(): LogsStreamState {
  const [lines, setLines] = React.useState<LogLine[]>([]);
  const [live, setLive] = React.useState(false);
  const [error, setError] = React.useState<string | null>(null);

  const esRef = React.useRef<EventSource | null>(null);
  const mockRef = React.useRef<MockStreamHandle | null>(null);
  const cursorRef = React.useRef(0);

  const ingest = React.useCallback((line: LogLine) => {
    // Dedup: replay overlap (Last-Event-ID resume + ?since= seed) can deliver
    // a line more than once; seq is monotonic.
    if (line.seq <= cursorRef.current) return;
    cursorRef.current = line.seq;
    setLines((current) => {
      const next = [...current, line];
      return next.length > MAX_LINES ? next.slice(next.length - MAX_LINES) : next;
    });
  }, []);

  const connect = React.useCallback(() => {
    esRef.current?.close();
    mockRef.current?.close();
    const handleLine = (line: LogLine) => {
      if (line.seq === -1) {
        // Mock slow-consumer sentinel: tear down and reconnect with the
        // cursor so the ring replays what the "drop" skipped.
        setLive(false);
        connect();
        return;
      }
      ingest(line);
    };
    if (MOCK) {
      mockRef.current = mockLogsSubscribe(
        cursorRef.current,
        handleLine,
        () => setLive(true),
        () => handleLine({ seq: -1, ts: "", line: "" }),
      );
      return;
    }
    const es = new EventSource(sseUrl(api.logsStreamPath(cursorRef.current)));
    esRef.current = es;
    es.onopen = () => {
      setLive(true);
      setError(null);
    };
    es.onerror = () => {
      // EventSource auto-reconnects (with Last-Event-ID); just reflect liveness.
      setLive(false);
    };
    es.onmessage = (e) => {
      let parsed: LogLine;
      try {
        parsed = JSON.parse(e.data) as LogLine;
      } catch {
        return; // ignore malformed frame
      }
      ingest(parsed);
    };
  }, [ingest]);

  React.useEffect(() => {
    connect();
    return () => {
      esRef.current?.close();
      esRef.current = null;
      mockRef.current?.close();
      mockRef.current = null;
    };
  }, [connect]);

  const clear = React.useCallback(() => setLines([]), []);

  return { lines, live, error, clear };
}
