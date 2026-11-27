// activity.go: the activity ledger reads (REST replay) and the SSE live
// stream — the ARTEX server.go pattern:
//
//	id: <activity id>\ndata: <json>\n\n   (id == the persisted row id)
//	Last-Event-ID header wins over the ?after= query (browser
//	  auto-reconnect resumes exactly where it dropped)
//	subscribe BEFORE replaying, dedup by skipping ids <= since
//	: ping comment frames every 20s, per-frame Flush,
//	X-Accel-Buffering: no (disable proxy buffering)
//
// The store is the source of truth; the broadcast is lossy by design. On a
// replay/query error or a fan-out overflow the handler CLOSES the stream so
// the client reconnects and replays from its last id.
package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/internal/manager"
)

// pingInterval is the SSE keep-alive comment frame cadence (a var only so
// tests can shorten it).
var pingInterval = 20 * time.Second

// replayBatch bounds one TailActivity page during backlog replay.
const replayBatch = 500

// activityDTO is one activity row on the wire. Detail is excluded from SSE
// frames (the transcript renders summaries; full detail comes from the REST
// activity endpoint with ?detail=1).
type activityDTO struct {
	ID      int64     `json:"id"`
	TaskID  int64     `json:"task_id"`
	NodeID  int64     `json:"node_id,omitempty"`
	Worker  string    `json:"worker"`
	Kind    string    `json:"kind"`
	Tool    string    `json:"tool,omitempty"`
	Summary string    `json:"summary"`
	Detail  string    `json:"detail,omitempty"`
	IsError bool      `json:"is_error,omitempty"`
	TS      time.Time `json:"ts"`
}

func activityDTOOf(row store.ActivityRow, taskID int64, withDetail bool) activityDTO {
	d := activityDTO{
		ID: row.ID, TaskID: taskID, NodeID: row.NodeID,
		Worker: row.Worker, Kind: row.Kind, Tool: row.Tool,
		Summary: row.Summary, IsError: row.IsError, TS: row.CreatedAt,
	}
	if withDetail {
		d.Detail = row.Detail
	}
	return d
}

// resolveTaskStore resolves {id} → store (404 on unknown).
func (s *Server) resolveTaskStore(w http.ResponseWriter, r *http.Request) (int64, store.GraphStore, bool) {
	id, ok := taskIDOf(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad task id")
		return 0, nil, false
	}
	st, err := s.mgr.StoreForTask(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return 0, nil, false
	}
	return id, st, true
}

// handleTaskActivity serves GET /api/tasks/:id/activity
// ?after=&kind=&limit=&detail=1 — TailActivity replay (rows with id >
// after, ASC).
func (s *Server) handleTaskActivity(w http.ResponseWriter, r *http.Request) {
	id, st, ok := s.resolveTaskStore(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	after, _ := pathID(q.Get("after"))
	rows, err := st.TailActivity(r.Context(), id, after, atoiDefault(q.Get("limit"), 0))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	kind := q.Get("kind")
	worker := q.Get("worker")
	detail := q.Get("detail") == "1"
	out := make([]activityDTO, 0, len(rows))
	for _, row := range rows {
		if kind != "" && row.Kind != kind {
			continue
		}
		if worker != "" && row.Worker != worker {
			continue
		}
		out = append(out, activityDTOOf(row, id, detail))
	}
	writeJSON(w, http.StatusOK, map[string]any{"activity": out})
}

// handleActivityStream serves GET /api/tasks/:id/activity/stream (SSE),
// optionally narrowed with ?kind=, ?worker=, ?node_id= (exact match on the
// event's node id).
func (s *Server) handleActivityStream(w http.ResponseWriter, r *http.Request) {
	var filter streamFilter
	if v := r.URL.Query().Get("node_id"); v != "" {
		n, err := parseI64(v)
		if err != nil || n < 0 {
			writeErr(w, http.StatusBadRequest, "bad node_id (decimal >= 0)")
			return
		}
		filter.nodeID, filter.nodeIDSet = n, true
	}
	s.serveStream(w, r, filter)
}

// handleChatStream serves GET /api/tasks/:id/chat/stream — the same activity
// stream narrowed to one chat channel: ?channel=main (default; the HITL main
// role) or ?channel=planner (the hint ledger: planner round rows + the
// planner-channel user rows).
func (s *Server) handleChatStream(w http.ResponseWriter, r *http.Request) {
	channel := r.URL.Query().Get("channel")
	if channel == "" {
		channel = "main"
	}
	var filter streamFilter
	switch channel {
	case "main":
		filter.worker = "main"
	case "planner":
		filter.worker = "planner"
	default:
		writeErr(w, http.StatusBadRequest, "channel must be \"main\" or \"planner\"")
		return
	}
	s.serveStream(w, r, filter)
}

// streamFilter narrows which activity rows a stream carries.
type streamFilter struct {
	kind   string
	worker string
	// nodeID (with nodeIDSet) filters on the exact event node id — a node_id
	// of 0 is a legal filter (task-level rows), hence the set flag.
	nodeID    int64
	nodeIDSet bool
}

// flushableResponseWriter guards against a handler writer that lost its
// Flusher (tests' non-flush recorders): frames still accrue, just unflushed.
func flusherOf(w http.ResponseWriter) http.Flusher {
	f, _ := w.(http.Flusher)
	return f
}

func (s *Server) serveStream(w http.ResponseWriter, r *http.Request, filter streamFilter) {
	id, st, ok := s.resolveTaskStore(w, r)
	if !ok {
		return
	}
	flusher := flusherOf(w)
	if flusher == nil {
		writeErr(w, http.StatusInternalServerError, "streaming unsupported by this connection")
		return
	}

	q := r.URL.Query()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no") // disable proxy buffering
	w.WriteHeader(http.StatusOK)

	// Cursor precedence: the browser's automatic reconnect sends
	// Last-Event-ID (the last id it received) — trust it over the query so an
	// auto-reconnect resumes exactly where it dropped. A fresh connect has no
	// header and uses ?after= (0 = full backlog).
	since, _ := pathID(q.Get("after"))
	if le := r.Header.Get("Last-Event-ID"); le != "" {
		if n, err := parseI64(le); err == nil && n >= 0 {
			since = n
		}
	}
	if filter.kind == "" {
		filter.kind = q.Get("kind")
	}

	// Subscribe BEFORE replaying so events between snapshot and live tail are
	// not lost; the replay loop drops ids <= since.
	sub := s.mgr.Subscribe(id, manager.DefaultEventBuffer)
	defer sub.Close()

	send := func(row store.ActivityRow) {
		b, err := json.Marshal(activityDTOOf(row, id, false))
		if err != nil {
			return
		}
		fmt.Fprintf(w, "id: %d\ndata: %s\n\n", row.ID, b)
		flusher.Flush()
	}

	// Compensate the backlog after `since` in batches until caught up. On a
	// query error, close: the client reconnects and retries from its last id
	// (the broadcast is lossy; the DB is the source of truth).
	for {
		rows, err := st.TailActivity(r.Context(), id, since, replayBatch)
		if err != nil {
			s.logf("activity/stream task %d: replay since %d: %v", id, since, err)
			return
		}
		for _, row := range rows {
			if row.ID <= since {
				continue
			}
			if !filter.matches(row) {
				continue
			}
			send(row)
			since = row.ID
		}
		if len(rows) < replayBatch {
			break
		}
	}
	flusher.Flush()

	ping := time.NewTicker(pingInterval)
	defer ping.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-sub.C:
			if !ok {
				return // unsubscribed or dropped (sentinel already delivered)
			}
			if ev.Kind == manager.EventOverflow {
				// Slow consumer: close so the client reconnects with its
				// Last-Event-ID and replays the gap from the store.
				return
			}
			if ev.ID <= since {
				continue // already replayed
			}
			row := store.ActivityRow{
				ID: ev.ID, NodeID: ev.NodeID, Worker: ev.Worker, Kind: ev.Kind,
				Tool: ev.Tool, Summary: ev.Summary, IsError: ev.IsError, CreatedAt: ev.TS,
			}
			if filter.kind != "" && row.Kind != filter.kind {
				continue
			}
			if filter.worker != "" && row.Worker != filter.worker {
				continue
			}
			if filter.nodeIDSet && ev.NodeID != filter.nodeID {
				continue
			}
			since = ev.ID
			send(row)
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// matches applies the stream filter to a replay row (the live path filters
// inline against the event's own fields).
func (f streamFilter) matches(row store.ActivityRow) bool {
	if f.kind != "" && row.Kind != f.kind {
		return false
	}
	if f.worker != "" && row.Worker != f.worker {
		return false
	}
	if f.nodeIDSet && row.NodeID != f.nodeID {
		return false
	}
	return true
}
