// chat.go: the HITL main-role HTTP entry. POST /api/chat {taskID, text}
// appends to the task's main transcript (manager.Chat: user row + session +
// result rows, all worker="main" on the activity ledger); the reply streams
// to subscribers of GET /api/tasks/:id/chat/stream.
package server

import "net/http"

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TaskID int64  `json:"taskID"`
		Text   string `json:"text"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.TaskID <= 0 {
		writeErr(w, http.StatusBadRequest, "taskID is required")
		return
	}
	// 404 on an unknown task before the turn is journalled.
	if _, _, err := s.mgr.TaskStatus(body.TaskID); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	if err := s.mgr.Chat(body.TaskID, body.Text); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"accepted": true, "taskID": body.TaskID})
}
