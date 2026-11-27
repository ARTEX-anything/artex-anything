// chat.go: the HITL HTTP entry. POST /api/chat {taskID, text, channel?}:
//
//	channel "main" (default) — the main-role turn: manager.Chat journals the
//	  user row (worker="main") and runs one fresh main session; the reply
//	  lands as kind:"result". Streams on /api/tasks/:id/chat/stream.
//
//	channel "planner" — manager.PlannerChat journals the user row
//	  (worker="planner", the hint ledger mirrors the main channel's) and
//	  delivers the text as a hint to the LIVE run's planner (a wake trigger;
//	  the engine injects it into the next planner wake as a HUMAN HINT line).
//	  Requires a live run (409 otherwise).
package server

import (
	"errors"
	"net/http"
	"strings"

	"github.com/artex-anything/artex-anything/internal/manager"
)

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TaskID  int64  `json:"taskID"`
		Text    string `json:"text"`
		Channel string `json:"channel"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.TaskID <= 0 {
		writeErr(w, http.StatusBadRequest, "taskID is required")
		return
	}
	channel := body.Channel
	if channel == "" {
		channel = "main"
	}
	if channel != "main" && channel != "planner" {
		writeErr(w, http.StatusBadRequest, "channel must be \"main\" or \"planner\"")
		return
	}
	if strings.TrimSpace(body.Text) == "" {
		writeErr(w, http.StatusBadRequest, "text is required")
		return
	}
	// 404 on an unknown task before the turn is journalled.
	if _, _, err := s.mgr.TaskStatus(body.TaskID); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	var err error
	if channel == "planner" {
		err = s.mgr.PlannerChat(body.TaskID, body.Text)
	} else {
		err = s.mgr.Chat(body.TaskID, body.Text)
	}
	if err != nil {
		if errors.Is(err, manager.ErrNotLive) {
			writeErr(w, http.StatusConflict, "planner channel requires a live run; start the task first")
			return
		}
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "taskID": body.TaskID, "channel": channel})
}
