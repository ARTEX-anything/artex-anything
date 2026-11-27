// conversations.go: the standalone-conversations HTTP surface (S4b). Ported
// from ARTEX server/conversations.go semantics (AGPL-3.0), adapted:
//
//   - agent_key is validated by db.ValidAgentKey (builtin planner |
//     mainagent | worker) instead of an agents-table FK lookup, and invalid
//     keys are 400 (ARTEX: 404 on a missing agent).
//   - ARTEX's chat page POLLS ?since= for live updates; here every
//     conversation also has an SSE stream (the task activity stream
//     mechanics: subscribe before replay, Last-Event-ID wins over ?after=,
//     ids are the persisted row ids, overflow closes the stream).
//   - The turn itself runs in the manager (manager.StartConversationTurn):
//     one in-flight turn per conversation → 409; stop cancels it. Deleting a
//     conversation cancels its in-flight turn first; transcript files under
//     <DataDir>/transcripts/conversations/ live forever (no
//     DeleteTask-style cleanup — documented parity).
package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/artex-anything/artex-anything/internal/db"
	"github.com/artex-anything/artex-anything/internal/manager"
)

const (
	// maxConversationRequestBytes caps the conversations' request bodies
	// (ARTEX parity).
	maxConversationRequestBytes = 64 << 10
	// maxConversationTitleRunes caps a conversation title (ARTEX parity).
	maxConversationTitleRunes = 200
	// defaultConversationTitle is the title when the caller sends none
	// (ARTEX's "新对话" in English).
	defaultConversationTitle = "New conversation"
)

// conversationDTO is one conversation on the wire, with the manager's live
// in-flight-turn flag (the list "Running" chip).
type conversationDTO struct {
	*db.Conversation
	Running bool `json:"running"`
}

// convActivityDTO is one conversation activity row on the wire. Detail is
// omitted from list/stream payloads (lazy-loaded via ?detail=1 on the REST
// endpoint, which fetches each row's blob through ConvActivityDetail — the
// task activity API's detail contract).
type convActivityDTO struct {
	ID        int64     `json:"id"`
	Worker    string    `json:"worker,omitempty"`
	Kind      string    `json:"kind,omitempty"`
	Tool      string    `json:"tool,omitempty"`
	IsError   bool      `json:"is_error"`
	Summary   string    `json:"summary,omitempty"`
	Detail    string    `json:"detail,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

func convActivityDTOOf(a db.ConvActivity, detail string) convActivityDTO {
	return convActivityDTO{
		ID: a.ID, Worker: a.Worker, Kind: a.Kind, Tool: a.Tool,
		IsError: a.IsError, Summary: a.Summary, Detail: detail, CreatedAt: a.CreatedAt,
	}
}

// convStore resolves the app db's conversation store (503 when the manager
// was built without one).
func (s *Server) convStore(w http.ResponseWriter) (*db.DB, bool) {
	d, err := s.mgr.ConversationStore()
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err.Error())
		return nil, false
	}
	return d, true
}

// convByID resolves {id} to a conversation (400 bad id, 404 absent).
func (s *Server) convByID(w http.ResponseWriter, r *http.Request) (*db.DB, *db.Conversation, bool) {
	d, ok := s.convStore(w)
	if !ok {
		return nil, nil, false
	}
	id, ok := pathID(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad conversation id")
		return nil, nil, false
	}
	c, err := d.GetConversation(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return nil, nil, false
	}
	if c == nil {
		writeErr(w, http.StatusNotFound, "conversation not found")
		return nil, nil, false
	}
	return d, c, true
}

// handleConversationList serves GET /api/conversations (?agent_key= filter).
func (s *Server) handleConversationList(w http.ResponseWriter, r *http.Request) {
	d, ok := s.convStore(w)
	if !ok {
		return
	}
	cs, err := d.ListConversations()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	agentKey := r.URL.Query().Get("agent_key")
	items := make([]conversationDTO, 0, len(cs))
	for _, c := range cs {
		if agentKey != "" && c.AgentKey != agentKey {
			continue
		}
		items = append(items, conversationDTO{Conversation: c, Running: s.mgr.ConversationRunning(c.ID)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversations": items})
}

// handleConversationCreate serves POST /api/conversations {agent_key, title}.
func (s *Server) handleConversationCreate(w http.ResponseWriter, r *http.Request) {
	d, ok := s.convStore(w)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxConversationRequestBytes)
	var req struct {
		AgentKey string `json:"agent_key"`
		Title    string `json:"title"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	req.AgentKey = strings.TrimSpace(req.AgentKey)
	if !db.ValidAgentKey(req.AgentKey) {
		writeErr(w, http.StatusBadRequest,
			"agent_key must be one of: planner, mainagent, worker")
		return
	}
	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = defaultConversationTitle
	}
	if utf8.RuneCountInString(title) > maxConversationTitleRunes {
		writeErr(w, http.StatusBadRequest,
			fmt.Sprintf("title must be at most %d characters", maxConversationTitleRunes))
		return
	}
	c, err := d.CreateConversation(req.AgentKey, title)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversation": conversationDTO{Conversation: c}})
}

// handleConversationGet serves GET /api/conversations/{id}.
func (s *Server) handleConversationGet(w http.ResponseWriter, r *http.Request) {
	_, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"conversation": conversationDTO{Conversation: c, Running: s.mgr.ConversationRunning(c.ID)},
	})
}

// handleConversationUpdate serves PATCH /api/conversations/{id}
// {title?, pinned?} via db.ConversationPatch.
func (s *Server) handleConversationUpdate(w http.ResponseWriter, r *http.Request) {
	d, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxConversationRequestBytes)
	var req struct {
		Title  *string `json:"title"`
		Pinned *bool   `json:"pinned"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if req.Title == nil && req.Pinned == nil {
		writeErr(w, http.StatusBadRequest, "at least one of title or pinned is required")
		return
	}
	var patch db.ConversationPatch
	if req.Title != nil {
		title := strings.TrimSpace(*req.Title)
		if title == "" {
			writeErr(w, http.StatusBadRequest, "title must not be empty")
			return
		}
		if utf8.RuneCountInString(title) > maxConversationTitleRunes {
			writeErr(w, http.StatusBadRequest,
				fmt.Sprintf("title must be at most %d characters", maxConversationTitleRunes))
			return
		}
		patch.Title = &title
	}
	if req.Pinned != nil {
		patch.Pinned = req.Pinned
	}
	updated, err := d.UpdateConversation(c.ID, patch)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if updated == nil {
		writeErr(w, http.StatusNotFound, "conversation not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"conversation": conversationDTO{Conversation: updated}})
}

// handleConversationDelete serves DELETE /api/conversations/{id}: cancels any
// in-flight turn first (best-effort — the rows it already journalled die with
// the cascade), then deletes (activities cascade via the FK). Transcript
// files are intentionally kept (documented: conversations live forever).
func (s *Server) handleConversationDelete(w http.ResponseWriter, r *http.Request) {
	d, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
	s.mgr.StopConversationTurn(c.ID)
	if err := d.DeleteConversation(c.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": c.ID})
}

// handleConversationMessage serves POST /api/conversations/{id}/messages
// {text} → 202; 409 while a turn is in flight (manager.ErrConvBusy).
func (s *Server) handleConversationMessage(w http.ResponseWriter, r *http.Request) {
	_, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxConversationRequestBytes)
	var req struct {
		Text string `json:"text"`
	}
	if err := decodeBodyE(r, &req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeErr(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeErr(w, http.StatusBadRequest, "text is required")
		return
	}
	if err := s.mgr.StartConversationTurn(c.ID, req.Text); err != nil {
		switch {
		case errors.Is(err, manager.ErrConvBusy):
			writeErr(w, http.StatusConflict,
				"conversation is already processing a message; stop it or wait")
		case errors.Is(err, manager.ErrUnknownConversation):
			writeErr(w, http.StatusNotFound, err.Error())
		case errors.Is(err, manager.ErrNoConvStore):
			writeErr(w, http.StatusServiceUnavailable, err.Error())
		default:
			writeErr(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "id": c.ID, "running": true})
}

// handleConversationStop serves POST /api/conversations/{id}/stop.
func (s *Server) handleConversationStop(w http.ResponseWriter, r *http.Request) {
	_, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
	if s.mgr.StopConversationTurn(c.ID) {
		writeJSON(w, http.StatusOK, map[string]any{"status": "stopping"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"status": "idle"})
}

// handleConversationActivity serves GET /api/conversations/{id}/activity:
//
//	?after=N  → forward cursor replay (rows with id > after, ASC) with the
//	            next cursor — the live-poll/post-send fetch.
//	otherwise → reverse history page (latest page; ?before=N ends before id
//	            N) with hasMore — the scroll-up loader.
//
// ?detail=1 lazy-loads each row's detail blob (ConvActivityDetail); ?limit
// caps the page (page default 200).
func (s *Server) handleConversationActivity(w http.ResponseWriter, r *http.Request) {
	d, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	limit := atoiDefault(q.Get("limit"), 200)
	detail := q.Get("detail") == "1"
	running := s.mgr.ConversationRunning(c.ID)
	send := func(rows []db.ConvActivity) []convActivityDTO {
		out := make([]convActivityDTO, 0, len(rows))
		for _, a := range rows {
			var det string
			if detail {
				if d, derr := d.ConvActivityDetail(c.ID, a.ID); derr == nil {
					det = d
				}
			}
			out = append(out, convActivityDTOOf(a, det))
		}
		return out
	}

	if q.Has("after") {
		after, _ := parseI64(q.Get("after"))
		rows, cursor, err := d.ConvActivityList(c.ID, after, atoiDefault(q.Get("limit"), 1000))
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"items": send(rows), "cursor": cursor, "running": running, "hasMore": false,
		})
		return
	}
	before, _ := parseI64(q.Get("before"))
	rows, hasMore, err := d.ConvActivityPage(c.ID, before, limit)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	cursor := before
	if n := len(rows); n > 0 {
		cursor = rows[n-1].ID
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": send(rows), "cursor": cursor, "running": running, "hasMore": hasMore,
	})
}

// handleConversationStream serves GET /api/conversations/{id}/stream (SSE) —
// the task activity stream pattern over the conversation fan-out and the
// ConvActivityList cursor: subscribe BEFORE replaying, Last-Event-ID wins
// over ?after=, ids are the persisted row ids, ping every 20s, overflow
// closes the stream so the client reconnects and replays.
func (s *Server) handleConversationStream(w http.ResponseWriter, r *http.Request) {
	d, c, ok := s.convByID(w, r)
	if !ok {
		return
	}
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

	// Cursor precedence: Last-Event-ID (browser auto-reconnect) over ?after=.
	since, _ := parseI64(r.URL.Query().Get("after"))
	if le := r.Header.Get("Last-Event-ID"); le != "" {
		if n, err := parseI64(le); err == nil && n >= 0 {
			since = n
		}
	}

	// Subscribe BEFORE replaying so events between snapshot and live tail are
	// not lost; the replay loop drops ids <= since.
	sub := s.mgr.SubscribeConversation(c.ID, manager.DefaultEventBuffer)
	defer sub.Close()

	send := func(a db.ConvActivity) {
		b, err := json.Marshal(convActivityDTOOf(a, ""))
		if err != nil {
			return
		}
		fmt.Fprintf(w, "id: %d\ndata: %s\n\n", a.ID, b)
		flusher.Flush()
	}

	// Backlog replay in batches until caught up (on a query error, close: the
	// client reconnects and replays from its last id — the DB is the truth).
	for {
		rows, _, err := d.ConvActivityList(c.ID, since, replayBatch)
		if err != nil {
			s.logf("conversations/%d/stream: replay since %d: %v", c.ID, since, err)
			return
		}
		for _, a := range rows {
			if a.ID <= since {
				continue
			}
			send(a)
			since = a.ID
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
				return // reconnect with Last-Event-ID; the store replays the gap
			}
			if ev.ID <= since {
				continue // already replayed
			}
			since = ev.ID
			send(db.ConvActivity{
				ID: ev.ID, Worker: ev.Worker, Kind: ev.Kind, Tool: ev.Tool,
				IsError: ev.IsError, Summary: ev.Summary, CreatedAt: ev.TS,
			})
		case <-ping.C:
			_, _ = w.Write([]byte(": ping\n\n"))
			flusher.Flush()
		}
	}
}
