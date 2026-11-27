// intents.go: the per-task intent supervision API (S3) over the manager's
// delegation to the live run's loop.Control handle. Ported from ARTEX
// server/intent_intervention.go semantics (AGPL-3.0): the UI flow is
// pause-first, then send; validations are 400 (bad request shape) vs 409
// (lifecycle conflict) exactly like ARTEX's error matrix.
//
// The human chat message on a paused intent is delivered by the ENGINE's
// detached run (Control.SendMessage → runDetachedIntent), which journals the
// user activity row itself (worker="user") BEFORE the run starts — this
// layer must NOT journal the turn (no double rows), unlike the main/planner
// chat channels whose journaling lives in the manager.
package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/internal/manager"
)

// maxWorkerMessageBytes caps the intent-message body (ARTEX parity).
const maxWorkerMessageBytes = 64 << 10

// maxWorkerMessageRunes caps one intent message (ARTEX parity).
const maxWorkerMessageRunes = 4000

// intentDTO is one entry of GET /api/tasks/:id/intents.
type intentDTO struct {
	ID       int64  `json:"id"`
	Summary  string `json:"summary"`
	State    string `json:"state"`
	Owner    string `json:"owner,omitempty"`
	Priority int    `json:"priority"`
	// Live is true while the intent holds live registered work in the
	// current run (Control.RunningIntents) — the authoritative "a worker is
	// on this right now" signal, unlike the persisted state alone.
	Live bool `json:"live"`
}

func intentDTOOf(n engine.Node, live bool) intentDTO {
	summary := "?"
	if s, ok := n.Payload["summary"].(string); ok && s != "" {
		summary = s
	} else if s, ok := n.Payload["title"].(string); ok && s != "" {
		summary = s
	}
	return intentDTO{
		ID: n.ID, Summary: summary, State: n.State,
		Owner: n.Owner, Priority: n.Priority, Live: live,
	}
}

// handleIntents serves GET /api/tasks/:id/intents — the task's intent nodes
// with a live flag from the current run.
func (s *Server) handleIntents(w http.ResponseWriter, r *http.Request) {
	id, st, ok := s.resolveTaskStore(w, r)
	if !ok {
		return
	}
	nodes, err := st.ListByKind(r.Context(), id, "intent", 1000)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	live := map[int64]bool{}
	for _, iid := range s.mgr.RunningIntents(id) {
		live[iid] = true
	}
	out := make([]intentDTO, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, intentDTOOf(n, live[n.ID]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"intents": out})
}

// intentIDOf parses the {intentID} path value.
func intentIDOf(r *http.Request) (int64, bool) {
	return pathID(r.PathValue("intentID"))
}

// resolveIntent validates {id}/{intentID} and loads the intent node: 400 bad
// ids, 404 unknown task/intent, 409 non-intent node.
func (s *Server) resolveIntent(w http.ResponseWriter, r *http.Request) (taskID, intentID int64, node engine.Node, ok bool) {
	taskID, st, ok := s.resolveTaskStore(w, r)
	if !ok {
		return 0, 0, engine.Node{}, false
	}
	intentID, ok = intentIDOf(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad intent id")
		return 0, 0, engine.Node{}, false
	}
	node, err := st.GetNode(r.Context(), taskID, intentID)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return 0, 0, engine.Node{}, false
	}
	if node.Kind != "intent" {
		writeErr(w, http.StatusConflict, "node is not an intent")
		return 0, 0, engine.Node{}, false
	}
	return taskID, intentID, node, true
}

// writeControlErr maps a manager/engine supervision error to its status:
// 404 unknown task, 409 everything else (a run settling under the request,
// an intent without live work, a paused-state CAS conflict — all conflict-
// flavored; the engine error text carries the specific reason).
func writeControlErr(w http.ResponseWriter, err error) {
	if errors.Is(err, manager.ErrUnknownTask) {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeErr(w, http.StatusConflict, err.Error())
}

// handleIntentPause serves POST /api/tasks/:id/intents/:intentID/pause —
// pauses a RUNNING intent (409 when it holds no live work; the engine's
// bounded wait returns only once the `paused` state is durable).
func (s *Server) handleIntentPause(w http.ResponseWriter, r *http.Request) {
	taskID, intentID, _, ok := s.resolveIntent(w, r)
	if !ok {
		return
	}
	if err := s.mgr.PauseIntent(r.Context(), taskID, intentID); err != nil {
		writeControlErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": intentID, "state": "paused"})
}

// handleIntentResume serves POST /api/tasks/:id/intents/:intentID/resume —
// returns a PAUSED intent to the frontier (409 when not paused).
func (s *Server) handleIntentResume(w http.ResponseWriter, r *http.Request) {
	taskID, intentID, node, ok := s.resolveIntent(w, r)
	if !ok {
		return
	}
	if node.State != "paused" {
		writeErr(w, http.StatusConflict, "intent is not paused (resume refused)")
		return
	}
	if err := s.mgr.ResumeIntent(r.Context(), taskID, intentID); err != nil {
		writeControlErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": intentID, "state": "open"})
}

// validWorkerMessageRequestID enforces ARTEX's request_id charset (1-128 of
// [A-Za-z0-9\-_.:]).
func validWorkerMessageRequestID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '-' || r == '_' || r == '.' || r == ':':
		default:
			return false
		}
	}
	return true
}

// handleIntentMessage serves POST /api/tasks/:id/intents/:intentID/messages
// — continues a PAUSED intent with a human-authored message (ARTEX
// intent_intervention.go). Validations in ARTEX's order: body shape (400),
// task live (409), intent paused (409), request_id dedup (409), then the
// engine's detached run (its own paused-state re-validation → 409). The
// request_id dedup is in-memory per intent: a duplicate returns 409
// "duplicate request_id" (honest replay refusal; a restart forgets).
func (s *Server) handleIntentMessage(w http.ResponseWriter, r *http.Request) {
	taskID, intentID, node, ok := s.resolveIntent(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxWorkerMessageBytes)
	var req struct {
		Message   string `json:"message"`
		RequestID string `json:"request_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeErr(w, http.StatusRequestEntityTooLarge, "request body too large")
			return
		}
		writeErr(w, http.StatusBadRequest, "bad json: "+err.Error())
		return
	}
	message := strings.TrimSpace(req.Message)
	requestID := strings.TrimSpace(req.RequestID)
	if requestID == "" {
		// ARTEX takes request_id from the body; a header is accepted as a
		// fallback for clients that track dedup at the transport layer.
		requestID = strings.TrimSpace(r.Header.Get("X-Request-ID"))
	}
	if message == "" {
		writeErr(w, http.StatusBadRequest, "message must not be empty")
		return
	}
	if len([]rune(message)) > maxWorkerMessageRunes {
		writeErr(w, http.StatusBadRequest, "message must not exceed 4000 characters")
		return
	}
	if !validWorkerMessageRequestID(requestID) {
		writeErr(w, http.StatusBadRequest, "request_id must be 1-128 characters of letters, digits, '-', '_', '.' or ':'")
		return
	}

	// The task must have a live run (the detached delivery runs inside it)
	// and the intent must be paused: interrupt first, then send. The dedup
	// check precedes the paused check so a retried delivery reports
	// "duplicate request_id" deterministically, whatever state the intent
	// moved to since the first delivery.
	if s.mgr.RunOf(taskID) == nil {
		writeErr(w, http.StatusConflict, "task has no live run; start the task before messaging an intent")
		return
	}
	if s.requestSeen(taskID, intentID, requestID) {
		writeErr(w, http.StatusConflict, "duplicate request_id")
		return
	}
	if node.State != "paused" {
		writeErr(w, http.StatusConflict, "only a paused intent accepts messages; pause it first")
		return
	}

	if err := s.mgr.SendWorkerMessage(r.Context(), taskID, intentID, requestID, message); err != nil {
		writeControlErr(w, err)
		return
	}
	// Remember only on success: a refused delivery (the engine rejected the
	// paused-state CAS) leaves the id free for an honest retry.
	s.rememberRequest(taskID, intentID, requestID)
	writeJSON(w, http.StatusAccepted, map[string]any{
		"id": intentID, "state": "running", "accepted": true, "request_id": requestID,
	})
}

// requestSeen reports whether requestID was already delivered to this intent
// (in-memory, per task+intent).
func (s *Server) requestSeen(taskID, intentID int64, requestID string) bool {
	s.reqMu.Lock()
	defer s.reqMu.Unlock()
	return s.seenReqIDs[taskID][intentID][requestID]
}

// rememberRequest records a successfully delivered request id.
func (s *Server) rememberRequest(taskID, intentID int64, requestID string) {
	s.reqMu.Lock()
	defer s.reqMu.Unlock()
	perTask := s.seenReqIDs[taskID]
	if perTask == nil {
		perTask = map[int64]map[string]bool{}
		s.seenReqIDs[taskID] = perTask
	}
	perIntent := perTask[intentID]
	if perIntent == nil {
		perIntent = map[string]bool{}
		perTask[intentID] = perIntent
	}
	perIntent[requestID] = true
}

// forgetTaskRequests drops a deleted task's request-id dedup state.
func (s *Server) forgetTaskRequests(taskID int64) {
	s.reqMu.Lock()
	defer s.reqMu.Unlock()
	delete(s.seenReqIDs, taskID)
}
