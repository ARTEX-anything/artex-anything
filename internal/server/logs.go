// logs.go: the server-log ring (D6) and its SSE stream. Every s.logf call
// lands in a bounded in-memory ring (logRingCapacity entries, monotonic seq)
// AND keeps flowing to the configured Deps.Logf sink; GET /api/logs/stream
// replays entries after ?since=<seq> (Last-Event-ID wins, matching the
// activity stream) then tails live. Same frame discipline as the activity
// stream: id == seq, subscribe-before-replay, per-frame flush, ping comments.
package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// logRingCapacity bounds the in-memory backlog. The ring is a tail — entries
// evicted by the cap are gone (unlike activity rows, server logs have no
// durable ledger behind them).
const logRingCapacity = 1000

// logEntry is one ring row on the wire.
type logEntry struct {
	Seq  int64     `json:"seq"`
	TS   time.Time `json:"ts"`
	Line string    `json:"line"`
}

// logRing is a fixed-capacity FIFO of log lines with a monotonic sequence
// number and a lossy subscriber fan-out (a slow subscriber drops entries and
// the client reconnects with its last seq — the ring, not the broadcast, is
// the source of truth).
type logRing struct {
	mu      sync.Mutex
	entries []logEntry // len ≤ cap; oldest first
	next    int64      // seq of the next append
	subs    map[chan logEntry]struct{}
}

func newLogRing() *logRing {
	return &logRing{
		entries: make([]logEntry, 0, logRingCapacity),
		subs:    map[chan logEntry]struct{}{},
	}
}

// append files one line and fans it out to subscribers (non-blocking; a full
// subscriber channel drops the entry).
func (r *logRing) append(line string) logEntry {
	r.mu.Lock()
	r.next++
	e := logEntry{Seq: r.next, TS: time.Now(), Line: line}
	if len(r.entries) == logRingCapacity {
		r.entries = r.entries[1:]
	}
	r.entries = append(r.entries, e)
	for ch := range r.subs {
		select {
		case ch <- e:
		default: // slow consumer: drop; it reconnects with its last seq
		}
	}
	r.mu.Unlock()
	return e
}

// since returns entries with seq > after (bounded by the ring's memory).
func (r *logRing) since(after int64) []logEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]logEntry, 0, len(r.entries))
	for _, e := range r.entries {
		if e.Seq > after {
			out = append(out, e)
		}
	}
	return out
}

// subscribe registers a fan-out channel; the returned func unsubscribes.
func (r *logRing) subscribe() (<-chan logEntry, func()) {
	ch := make(chan logEntry, 64)
	r.mu.Lock()
	r.subs[ch] = struct{}{}
	r.mu.Unlock()
	return ch, func() {
		r.mu.Lock()
		delete(r.subs, ch)
		r.mu.Unlock()
	}
}

// handleLogsStream serves GET /api/logs/stream?since=<seq>.
func (s *Server) handleLogsStream(w http.ResponseWriter, r *http.Request) {
	flusher := flusherOf(w)
	if flusher == nil {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported by this connection")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// Last-Event-ID wins over ?since= (browser auto-reconnect), matching the
	// activity stream's cursor precedence.
	since, _ := pathID(r.URL.Query().Get("since"))
	if le := r.Header.Get("Last-Event-ID"); le != "" {
		if n, err := parseI64(le); err == nil && n >= 0 {
			since = n
		}
	}

	// Subscribe BEFORE replaying so lines appended between the snapshot and
	// the live tail are not lost; the live loop skips seq <= since.
	sub, unsub := s.ring.subscribe()
	defer unsub()

	send := func(e logEntry) {
		b, err := json.Marshal(e)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "id: %d\ndata: %s\n\n", e.Seq, b)
		flusher.Flush()
	}
	for _, e := range s.ring.since(since) {
		send(e)
		since = e.Seq
	}
	flusher.Flush()

	ping := time.NewTicker(pingInterval)
	defer ping.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case e, ok := <-sub:
			if !ok {
				return
			}
			if e.Seq <= since {
				continue // already replayed
			}
			since = e.Seq
			send(e)
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}
