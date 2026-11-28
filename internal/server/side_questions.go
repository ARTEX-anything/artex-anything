// side_questions.go: the side-question HTTP surface (S5b) over the sideq
// admission service. Ported from ARTEX server/side_questions.go semantics
// (AGPL-3.0), adapted to the sideq package's in-memory service:
//
//   - ARTEX mounts side questions on the parent paths
//     (POST/GET/DELETE /api/conversations/{id}/side-questions etc.) and
//     polls a per-request snapshot; here admission is one route
//     (POST /api/side-questions with a parent object) and the outcome is
//     followed over a per-request SSE stream (Subscribe replay + live).
//   - The parent snapshot is frozen at admission by the dispatcher below:
//     intent → the worker's norma transcript JSONL (+ the pack's graph
//     overview), task-chat → the task ledger's main-channel rows,
//     conversation → the conversation ledger's rows.
//   - The finished answer is journalled onto the PARENT channel (task ledger
//     kind "side" worker "sideq"; conversation ledger kind "result") by the
//     Answer wrapper — the sideq request log itself is in-memory only.
//   - The answer seam (Deps.SideAnswer) is injectable: tests swap a fake;
//     production is one no-tools MaxTurns-1 agentcore session over the
//     shared provider, bounded by the service's timeout.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"

	"github.com/artex-anything/artex-anything/engine/graphtools"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/textutil"
	"github.com/artex-anything/artex-anything/internal/db"
	"github.com/artex-anything/artex-anything/internal/sideq"
)

// sideQuestionPreamble is the read-only system prompt for the one-shot
// answer session: it answers strictly from the frozen snapshot.
const sideQuestionPreamble = `You are answering a quick side question about an ongoing piece of work
that keeps running while you answer. You are given a FROZEN snapshot of the
parent channel's recent context (transcript excerpts, and for task parents a
compact graph overview). Answer the question using ONLY that snapshot.

Rules:
- Be concise and direct: answer first, then at most a sentence of context.
- If the snapshot does not contain the answer, say so honestly — never
  invent state, findings, or results.
- You are read-only: you cannot act, and the snapshot may already be stale.`

// maxSideAnswerDetail bounds the answer row journalled on the parent channel.
const maxSideAnswerDetail = 8000

// sideAnswerFunc is the injectable answer seam (Deps.SideAnswer).
type sideAnswerFunc = func(ctx context.Context, snap sideq.Snapshot, question string) (string, error)

// buildSideService constructs the server's ONE sideq.Service: the injected
// (or default LLM) answer wrapped with the parent-channel journal hook, and
// the snapshot dispatcher. Cannot fail: both injections are always set here
// (NewService only errors on nil injections).
func (s *Server) buildSideService() error {
	answer := s.deps.SideAnswer
	if answer == nil {
		answer = s.sideAnswerLLM
	}
	svc, err := sideq.NewService(sideq.ServiceOpts{
		Answer:        s.wrapSideAnswer(answer),
		Snapshot:      s.sideSnapshot,
		MaxConcurrent: s.deps.SideQuestionCap,
	})
	if err != nil {
		return err
	}
	s.sideq = svc
	return nil
}

// wrapSideAnswer journals a SUCCESSFUL answer onto its parent channel so it
// survives in the ledger (intent/task-chat → task ledger kind "side",
// conversation → conversation ledger kind "result"). Failures stay in the
// sideq request's event log only — a failed answer must not read as a
// result row, and a cancelled/timed-out call returns an error.
func (s *Server) wrapSideAnswer(answer sideAnswerFunc) sideAnswerFunc {
	return func(ctx context.Context, snap sideq.Snapshot, question string) (string, error) {
		ans, err := answer(ctx, snap, question)
		if err != nil || strings.TrimSpace(ans) == "" {
			return ans, err
		}
		p := snap.Parent
		summary := textutil.TruncRunes(ans, 200)
		detail := textutil.TruncRunes(ans, maxSideAnswerDetail)
		var jerr error
		switch p.Type {
		case sideq.ParentIntent:
			_, jerr = s.mgr.JournalSideAnswer(p.TaskID, p.ID, summary, detail)
		case sideq.ParentTaskChat:
			_, jerr = s.mgr.JournalSideAnswer(p.ID, 0, summary, detail)
		case sideq.ParentConversation:
			_, jerr = s.mgr.JournalConvActivity(p.ID, db.ConvActivity{
				Worker: "sideq", Kind: "result", Summary: summary, Detail: detail,
			})
		}
		if jerr != nil {
			s.logf("side question: journalling answer on parent %s %d: %v", p.Type, p.ID, jerr)
		}
		return ans, err
	}
}

// sideAnswerLLM is the production Answer: one no-tools agentcore session over
// the SHARED provider, MaxTurns 1, fed the rendered snapshot + the question.
// The service's timeout ctx bounds it (no extra tools, no guard: read-only
// aside by construction).
func (s *Server) sideAnswerLLM(ctx context.Context, snap sideq.Snapshot, question string) (string, error) {
	prov, err := s.mgr.Provider()
	if err != nil {
		return "", fmt.Errorf("sideq: building LLM provider: %w", err)
	}
	opts := agentcore.Options{
		Provider:               prov,
		SystemPrompt:           []string{sideQuestionPreamble},
		MaxTurns:               1,
		DisableBackgroundTasks: true,
	}
	sess := agentcore.NewSession(opts)
	defer sess.Close()
	var reply strings.Builder
	term := false
	for ev, err := range sess.Prompt(ctx, renderSideSnapshot(snap, question)) {
		if err != nil {
			return "", err
		}
		switch ev.Kind {
		case harness.KindText:
			reply.WriteString(ev.Text)
		case harness.KindResult:
			if ev.Terminal != nil {
				term = true
				if ev.Terminal.Err != nil {
					return "", ev.Terminal.Err
				}
				if strings.TrimSpace(reply.String()) == "" {
					reply.WriteString(ev.Terminal.Text)
				}
			}
		}
	}
	if !term && strings.TrimSpace(reply.String()) == "" {
		return "", errors.New("sideq: answer session ended without a reply")
	}
	return reply.String(), nil
}

// renderSideSnapshot renders the frozen snapshot as the answer session's
// input: the (capped) context window, the optional graph overview, then the
// question.
func renderSideSnapshot(snap sideq.Snapshot, question string) string {
	var b strings.Builder
	if len(snap.Messages) > 0 {
		b.WriteString("## Parent context snapshot (taken " + snap.TakenAt.Format(time.RFC3339) + ")\n\n")
		for _, m := range snap.Messages {
			b.WriteString("[" + m.Role + "] " + strings.ReplaceAll(m.Text, "\n", " ") + "\n")
		}
	} else {
		b.WriteString("## Parent context snapshot\n\n(empty — nothing has happened on this channel yet)\n")
	}
	if snap.Overview != "" {
		b.WriteString("\n## Graph overview\n\n" + snap.Overview + "\n")
	}
	b.WriteString("\n## Side question\n\n" + question)
	return b.String()
}

// sideSnapshot is the Service's Snapshot dispatcher on Parent.Type.
func (s *Server) sideSnapshot(ctx context.Context, p sideq.Parent) (sideq.Snapshot, error) {
	switch p.Type {
	case sideq.ParentIntent:
		return s.sideSnapshotIntent(ctx, p)
	case sideq.ParentTaskChat:
		return s.sideSnapshotTaskChat(ctx, p)
	case sideq.ParentConversation:
		return s.sideSnapshotConversation(ctx, p)
	}
	return sideq.Snapshot{}, fmt.Errorf("%w: unknown parent type %q", sideq.ErrBadParent, p.Type)
}

// sideSnapshotIntent freezes a worker intent's transcript plus the pack's
// graph overview. Parent carries TaskID but not the pack name — resolved
// through the manager's task→pack index here (the server/manager layer's
// job, per sideq's dependency-light design).
func (s *Server) sideSnapshotIntent(ctx context.Context, p sideq.Parent) (sideq.Snapshot, error) {
	packName, err := s.mgr.PackOfTask(p.TaskID)
	if err != nil {
		return sideq.Snapshot{}, err
	}
	base := sideq.TranscriptSnapshot(filepath.Join(s.deps.DataDir, "transcripts"), packName)
	snap, err := base(ctx, p)
	if err != nil {
		return sideq.Snapshot{}, err
	}
	snap.Overview, err = s.taskOverviewJSON(ctx, p.TaskID)
	if err != nil {
		return sideq.Snapshot{}, err
	}
	return snap, nil
}

// sideSnapshotTaskChat freezes the task ledger's main channel (worker=="main",
// kinds user|result, last 40 rows) as the snapshot.
func (s *Server) sideSnapshotTaskChat(ctx context.Context, p sideq.Parent) (sideq.Snapshot, error) {
	st, err := s.mgr.StoreForTask(p.ID)
	if err != nil {
		return sideq.Snapshot{}, err
	}
	// Bounded read: the snapshot needs only the tail; materializing the
	// whole ledger for one question is waste on long campaigns.
	rows, err := st.TailActivity(ctx, p.ID, 0, sideq.MaxSnapshotMessages*4)
	if err != nil {
		return sideq.Snapshot{}, err
	}
	return sideq.SnapshotFromRows(sideRowsFromTask(rows), ""), nil
}

// sideRowsFromTask filters the task ledger to the main chat channel (last
// sideq.MaxSnapshotMessages rows) and maps it into sideq rows.
func sideRowsFromTask(rows []store.ActivityRow) []sideq.ActivityRow {
	var out []sideq.ActivityRow
	for _, r := range rows {
		if r.Worker != "main" || (r.Kind != "user" && r.Kind != "result") {
			continue
		}
		out = append(out, sideq.ActivityRow{
			Worker: r.Worker, Kind: r.Kind, Summary: r.Summary,
			Detail: r.Detail, CreatedAt: r.CreatedAt,
		})
	}
	if len(out) > sideq.MaxSnapshotMessages {
		out = out[len(out)-sideq.MaxSnapshotMessages:]
	}
	return out
}

// sideSnapshotConversation freezes the conversation ledger's latest page
// (last 40 rows; the page query already returns them ascending).
func (s *Server) sideSnapshotConversation(ctx context.Context, p sideq.Parent) (sideq.Snapshot, error) {
	d, err := s.mgr.ConversationStore()
	if err != nil {
		return sideq.Snapshot{}, err
	}
	rows, _, err := d.ConvActivityPage(p.ID, 0, sideq.MaxSnapshotMessages)
	if err != nil {
		return sideq.Snapshot{}, err
	}
	out := make([]sideq.ActivityRow, 0, len(rows))
	for _, a := range rows {
		out = append(out, sideq.ActivityRow{
			Worker: a.Worker, Kind: a.Kind, Summary: a.Summary, CreatedAt: a.CreatedAt,
		})
	}
	return sideq.SnapshotFromRows(out, ""), nil
}

// taskOverviewJSON renders the task pack's graph_overview payload as compact
// JSON (the frozen snapshot's Overview field).
func (s *Server) taskOverviewJSON(ctx context.Context, taskID int64) (string, error) {
	packName, err := s.mgr.PackOfTask(taskID)
	if err != nil {
		return "", err
	}
	st, err := s.mgr.Store(packName)
	if err != nil {
		return "", err
	}
	p, _, err := s.mgr.ResolvePack(packName)
	if err != nil {
		return "", err
	}
	gt, err := graphtools.Build(p, st, taskID, graphtools.Deps{})
	if err != nil {
		return "", err
	}
	ov, err := gt.OverviewJSON(ctx)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(ov)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// --- HTTP handlers ------------------------------------------------------------

// handleSideQuestionCreate serves POST /api/side-questions
// {parent: {type, id, task_id}, question, request_id?} → 202 {request}.
// Parent existence is validated HERE (404/409 before admission) so a missing
// parent is not swallowed into the service's snapshot-failure path.
func (s *Server) handleSideQuestionCreate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxConversationRequestBytes)
	var req struct {
		Parent struct {
			Type   string `json:"type"`
			ID     int64  `json:"id"`
			TaskID int64  `json:"task_id"`
		} `json:"parent"`
		Question  string `json:"question"`
		RequestID string `json:"request_id"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	p := sideq.Parent{
		Type:   sideq.ParentType(strings.TrimSpace(req.Parent.Type)),
		ID:     req.Parent.ID,
		TaskID: req.Parent.TaskID,
	}
	if !s.validateSideParent(w, r, p) {
		return
	}
	out, err := s.sideq.Ask(r.Context(), p, req.Question, strings.TrimSpace(req.RequestID))
	if err != nil {
		writeSideqErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"request": out})
}

// validateSideParent checks the parent exists and is well-formed (400 bad
// shape, 404 unknown parent, 409 not an intent).
func (s *Server) validateSideParent(w http.ResponseWriter, r *http.Request, p sideq.Parent) bool {
	if p.ID <= 0 || (p.Type == sideq.ParentIntent && p.TaskID <= 0) {
		writeErr(w, http.StatusBadRequest, "parent.id (and parent.task_id for intents) must be positive")
		return false
	}
	switch p.Type {
	case sideq.ParentConversation:
		d, err := s.mgr.ConversationStore()
		if err != nil {
			writeErr(w, http.StatusServiceUnavailable, err.Error())
			return false
		}
		c, err := d.GetConversation(p.ID)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return false
		}
		if c == nil {
			writeErr(w, http.StatusNotFound, "conversation not found")
			return false
		}
		return true
	case sideq.ParentTaskChat:
		if _, _, err := s.mgr.TaskStatus(p.ID); err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return false
		}
		return true
	case sideq.ParentIntent:
		if _, _, err := s.mgr.TaskStatus(p.TaskID); err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return false
		}
		st, err := s.mgr.StoreForTask(p.TaskID)
		if err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return false
		}
		node, err := st.GetNode(r.Context(), p.TaskID, p.ID)
		if err != nil {
			writeErr(w, http.StatusNotFound, err.Error())
			return false
		}
		if node.Kind != "intent" {
			writeErr(w, http.StatusConflict, "node is not an intent")
			return false
		}
		return true
	default:
		writeErr(w, http.StatusBadRequest,
			"parent.type must be one of: intent, task-chat, conversation")
		return false
	}
}

// writeSideqErr maps the sideq typed errors onto the API's status matrix
// (ErrBad* → 400, busy/conflict → 409, cap → 429, everything else → 500).
func writeSideqErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sideq.ErrBadQuestion), errors.Is(err, sideq.ErrBadParent):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, sideq.ErrParentBusy), errors.Is(err, sideq.ErrIDConflict):
		writeErr(w, http.StatusConflict, err.Error())
	case errors.Is(err, sideq.ErrConcurrencyLimit):
		writeErr(w, http.StatusTooManyRequests, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, err.Error())
	}
}

// sideTerminalKind reports whether an event kind ends a request (the
// terminal event carries the answer or the failure detail).
func sideTerminalKind(k sideq.EventKind) bool {
	return k != sideq.EventStarted && k != sideq.EventSnapshotTaken
}

// handleSideQuestionStream serves GET /api/side-questions/{id}/stream (SSE)
// over the service's per-request event log: replay the past events, then the
// live channel; the terminal event ends the stream (the service closes
// subscriber channels after it, including for already-terminal requests).
// Frames carry id == the event's 1-based seq.
func (s *Server) handleSideQuestionStream(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	past, live, ok := s.sideq.Subscribe(id)
	if !ok {
		writeErr(w, http.StatusNotFound, "side question not found")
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

	send := func(ev sideq.Event) {
		b, err := json.Marshal(ev)
		if err != nil {
			return
		}
		fmt.Fprintf(w, "id: %d\ndata: %s\n\n", ev.Seq, b)
		flusher.Flush()
	}
	for _, ev := range past {
		send(ev)
		if sideTerminalKind(ev.Kind) {
			return
		}
	}

	ping := time.NewTicker(pingInterval)
	defer ping.Stop()
	ctx := r.Context()
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-live:
			if !ok {
				return
			}
			send(ev)
			if sideTerminalKind(ev.Kind) {
				return
			}
		case <-ping.C:
			fmt.Fprint(w, ": ping\n\n")
			flusher.Flush()
		}
	}
}

// handleSideQuestionCancel serves POST /api/side-questions/{id}/cancel.
func (s *Server) handleSideQuestionCancel(w http.ResponseWriter, r *http.Request) {
	err := s.sideq.Cancel(r.PathValue("id"))
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]any{"cancelled": true})
	case errors.Is(err, sideq.ErrUnknownRequest):
		writeErr(w, http.StatusNotFound, err.Error())
	case errors.Is(err, sideq.ErrAlreadyDone):
		writeErr(w, http.StatusConflict, err.Error())
	default:
		writeErr(w, http.StatusInternalServerError, err.Error())
	}
}
