// tasks.go: task lifecycle handlers (create/list/get/delete/cancel) and the
// per-task graph reads (graph, node, entities, overview).
package server

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/graphtools"
	"github.com/artex-anything/artex-anything/internal/manager"
)

func (s *Server) handleTaskCreate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Pack        string `json:"pack"`
		Goal        string `json:"goal"`
		Description string `json:"description"`
		WorkDir     string `json:"workdir"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Pack == "" {
		writeErr(w, http.StatusBadRequest, "pack is required")
		return
	}
	if body.Goal == "" && body.Description == "" {
		writeErr(w, http.StatusBadRequest, "goal or description is required")
		return
	}
	// The stored workers setting is read PER TASK START (see settings.go):
	// 0 = follow the pack's tuning.workers, >0 overrides it.
	workers, err := s.runtimeWorkers()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	id, err := s.mgr.StartTask(body.Pack, body.Goal, body.Description, body.WorkDir, workers)
	if err != nil {
		switch {
		case errors.Is(err, manager.ErrAtCapacity):
			writeErr(w, http.StatusConflict, "concurrency cap reached; cancel a running task or retry later")
		case errors.Is(err, manager.ErrUnknownPack):
			// err.Error() carries the instructive listing (available packs
			// by name and dir) — the UI's create dialog surfaces it verbatim.
			writeErr(w, http.StatusNotFound, strings.TrimPrefix(err.Error(), "manager: "))
		case errors.Is(err, manager.ErrBadPack):
			writeErr(w, http.StatusUnprocessableEntity, err.Error())
		case errors.Is(err, manager.ErrClosed):
			writeErr(w, http.StatusServiceUnavailable, "server is shutting down")
		default:
			writeErr(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	t, _, err := s.mgr.TaskStatus(id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, newTaskDTO(t, true))
}

func (s *Server) handleTaskList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	tasks, err := s.mgr.Tasks(q.Get("status"), atoiDefault(q.Get("limit"), 0))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]taskDTO, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, newTaskDTO(t, s.mgr.RunOf(t.ID) != nil))
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": out})
}

// taskDTO is the task shape of the tasks endpoints.
type taskDTO struct {
	ID          int64     `json:"id"`
	Pack        string    `json:"pack"`
	Goal        string    `json:"goal"`
	Description string    `json:"description"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
	// Running is true while a live engine goroutine exists (a `running`
	// status can also be a boot orphan being swept; this is the live truth).
	Running bool `json:"running"`
	// Result is the engine result of the last run in THIS server process
	// (retained past the run's settle; nil for tasks settled by a previous
	// process — boot reconciliation cannot recover historical results; the
	// durable state lives in the graph and activity ledger).
	Result *resultDTO `json:"result,omitempty"`
}

func newTaskDTO(t engine.Task, running bool) taskDTO {
	return taskDTO{
		ID: t.ID, Pack: t.Pack, Goal: t.Goal, Description: t.Description,
		Status: t.Status, CreatedAt: t.CreatedAt, Running: running,
	}
}

func (s *Server) handleTaskGet(w http.ResponseWriter, r *http.Request) {
	id, ok := taskIDOf(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad task id")
		return
	}
	t, live, err := s.mgr.TaskStatus(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	dto := newTaskDTO(t, live)
	if !live {
		// The manager retains the settled result past the run's lifetime;
		// without this, every settled task read back result:null (the run
		// entry is forgotten on settle). Results from a previous server
		// process are unrecoverable and stay absent (documented in CP3).
		if res, _, ok := s.mgr.SettledResult(id); ok {
			dto.Result = &resultDTO{
				Reason: string(res.Reason), GoalsMet: res.GoalsMet, GoalsTotal: res.GoalsTotal,
				IntentsDone: res.IntentsDone, IntentsFailed: res.IntentsFailed,
				Facts: res.Facts, Findings: res.Findings,
				DurationMS: res.Duration.Milliseconds(),
			}
		}
	}
	writeJSON(w, http.StatusOK, dto)
}

// resultDTO is the EngineResult summary (GET /api/tasks/:id "result").
type resultDTO struct {
	Reason        string `json:"reason"`
	GoalsMet      int    `json:"goals_met"`
	GoalsTotal    int    `json:"goals_total"`
	IntentsDone   int    `json:"intents_done"`
	IntentsFailed int    `json:"intents_failed"`
	Facts         int    `json:"facts"`
	Findings      int    `json:"findings"`
	DurationMS    int64  `json:"duration_ms"`
}

func (s *Server) handleTaskDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := taskIDOf(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad task id")
		return
	}
	if err := s.mgr.DeleteTask(id); err != nil {
		switch {
		case errors.Is(err, manager.ErrTaskRunning):
			writeErr(w, http.StatusConflict, "task is running; cancel it first")
		case errors.Is(err, manager.ErrUnknownTask):
			writeErr(w, http.StatusNotFound, err.Error())
		default:
			writeErr(w, http.StatusInternalServerError, err.Error())
		}
		return
	}
	s.forgetTaskRequests(id)
	writeJSON(w, http.StatusOK, map[string]any{"deleted": id})
}

func (s *Server) handleTaskCancel(w http.ResponseWriter, r *http.Request) {
	id, ok := taskIDOf(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad task id")
		return
	}
	found, err := s.mgr.CancelTask(id)
	if err != nil || !found {
		writeErr(w, http.StatusNotFound, "no live run for task")
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"canceling": id})
}

// --- graph reads ---------------------------------------------------------------

// nodeDTO is the reasoning-graph node shape of the graph endpoints.
type nodeDTO struct {
	ID        int64          `json:"id"`
	Kind      string         `json:"kind"`
	State     string         `json:"state"`
	Priority  int            `json:"priority"`
	Owner     string         `json:"owner,omitempty"`
	Origin    string         `json:"origin,omitempty"`
	Payload   map[string]any `json:"payload"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
}

func nodeDTOOf(n engine.Node) nodeDTO {
	return nodeDTO{
		ID: n.ID, Kind: n.Kind, State: n.State, Priority: n.Priority,
		Owner: n.Owner, Origin: n.Origin, Payload: n.Payload,
		CreatedAt: n.CreatedAt, UpdatedAt: n.UpdatedAt,
	}
}

// graphKinds are the reasoning-graph node kinds the graph endpoint returns
// (entities have their own endpoint).
var graphKinds = []string{"goal", "intent", "fact", "finding", "hint", "digest"}

func (s *Server) handleTaskGraph(w http.ResponseWriter, r *http.Request) {
	id, ok := taskIDOf(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad task id")
		return
	}
	st, err := s.mgr.StoreForTask(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	ctx := r.Context()
	var nodes []nodeDTO
	ids := map[int64]struct{}{}
	for _, kind := range graphKinds {
		ns, err := st.ListByKind(ctx, id, kind, 0)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, n := range ns {
			nodes = append(nodes, nodeDTOOf(n))
			ids[n.ID] = struct{}{}
		}
	}
	edges := map[engineEdge]struct{}{}
	var edgeList []edgeDTO
	for nid := range ids {
		es, err := st.EdgesTouching(ctx, id, nid)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
		for _, e := range es {
			// Keep edges between graph nodes only (a node anchored to an
			// entity is provenance, not reasoning lineage).
			_, fromOK := ids[e.From]
			_, toOK := ids[e.To]
			if !fromOK || !toOK {
				continue
			}
			k := engineEdge{From: e.From, Rel: e.Rel, To: e.To}
			if _, dup := edges[k]; dup {
				continue
			}
			edges[k] = struct{}{}
			edgeList = append(edgeList, edgeDTO{From: e.From, Rel: e.Rel, To: e.To})
		}
	}
	if edgeList == nil {
		edgeList = []edgeDTO{}
	}
	if nodes == nil {
		nodes = []nodeDTO{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"nodes": nodes, "edges": edgeList})
}

type engineEdge = struct {
	From int64
	Rel  string
	To   int64
}

type edgeDTO struct {
	From int64  `json:"from"`
	Rel  string `json:"rel"`
	To   int64  `json:"to"`
}

func (s *Server) handleTaskNode(w http.ResponseWriter, r *http.Request) {
	id, ok := taskIDOf(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad task id")
		return
	}
	nodeID, ok := pathID(r.PathValue("nodeID"))
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad node id")
		return
	}
	st, err := s.mgr.StoreForTask(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	n, err := st.GetNode(r.Context(), id, nodeID)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, nodeDTOOf(n))
}

func (s *Server) handleTaskEntities(w http.ResponseWriter, r *http.Request) {
	id, ok := taskIDOf(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad task id")
		return
	}
	st, err := s.mgr.StoreForTask(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	es, err := st.ListEntitiesInScope(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := make([]entityDTO, 0, len(es))
	for _, e := range es {
		out = append(out, entityDTO{ID: e.ID, Type: e.Type, Payload: e.Payload})
	}
	writeJSON(w, http.StatusOK, map[string]any{"entities": out})
}

type entityDTO struct {
	ID      int64          `json:"id"`
	Type    string         `json:"type"`
	Payload map[string]any `json:"payload"`
}

func (s *Server) handleTaskOverview(w http.ResponseWriter, r *http.Request) {
	id, ok := taskIDOf(r)
	if !ok {
		writeErr(w, http.StatusBadRequest, "bad task id")
		return
	}
	st, err := s.mgr.StoreForTask(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	packName, err := s.packOfTask(id)
	if err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	p, err := s.mgr.Pack(packName)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	// Read-only usage: Build seeds the origin fact when absent (idempotent,
	// the same write the engine run performs) and needs no loop callbacks.
	gt, err := graphtools.Build(p, st, id, graphtools.Deps{})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	ov, err := gt.OverviewJSON(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, ov)
}

// packOfTask resolves a task's pack name through the manager.
func (s *Server) packOfTask(id int64) (string, error) {
	t, _, err := s.mgr.TaskStatus(id)
	if err != nil {
		return "", err
	}
	return t.Pack, nil
}
