// approvals.go: the human-in-the-loop queue. Pending approvals are listed
// across every pack store; a decision CASes pending → approved|denied on the
// owning store, which unblocks the engine's guard ask-poll (loop.guardPolicy
// polls every 500ms). A timed-out approval keeps its row: the UI can still
// record a decision, but it is a no-op for the run (the ask already denied).
package server

import (
	"net/http"
	"time"

	"github.com/artex-anything/artex-anything/engine/store"
)

// approvalDTO is the approvals wire shape.
type approvalDTO struct {
	ID        int64     `json:"id"`
	TaskID    int64     `json:"task_id"`
	Tool      string    `json:"tool"`
	Input     string    `json:"input"`
	Status    string    `json:"status"`
	Reason    string    `json:"reason,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	TimeoutAt time.Time `json:"timeout_at"`
}

func approvalDTOOf(a store.Approval) approvalDTO {
	return approvalDTO{
		ID: a.ID, TaskID: a.TaskID, Tool: a.Tool, Input: a.Input,
		Status: a.Status, Reason: a.Reason, CreatedAt: a.CreatedAt, TimeoutAt: a.TimeoutAt,
	}
}

func (s *Server) handleApprovalsPending(w http.ResponseWriter, r *http.Request) {
	pending, err := s.mgr.PendingApprovals()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]approvalDTO, 0, len(pending))
	for _, a := range pending {
		out = append(out, approvalDTOOf(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{"approvals": out})
}

func (s *Server) handleApprovalDecide(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r.PathValue("id"))
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad approval id")
		return
	}
	var body struct {
		Approve bool   `json:"approve"`
		Reason  string `json:"reason"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if err := s.mgr.DecideApproval(id, body.Approve, body.Reason); err != nil {
		// Unknown id or already decided (the store CAS errors on both).
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"decided": id, "approved": body.Approve})
}
