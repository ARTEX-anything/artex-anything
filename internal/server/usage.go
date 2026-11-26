// usage.go: token-usage reads. GET /api/tasks/:id/usage is the task's
// UsageTotals; GET /api/usage sums the same across every task in every pack
// store.
package server

import "net/http"

// usageDTO is the UsageTotals wire shape (snake_case, matching the usage
// ledger's detail JSON keys).
type usageDTO struct {
	InputTokens     int64            `json:"input_tokens"`
	OutputTokens    int64            `json:"output_tokens"`
	CacheReadTokens int64            `json:"cache_read_tokens"`
	ByWorker        map[string]int64 `json:"by_worker"`
	ByModel         map[string]int64 `json:"by_model"`
}

func usageDTOOf(t storeUsageTotals) usageDTO {
	if t.ByWorker == nil {
		t.ByWorker = map[string]int64{}
	}
	if t.ByModel == nil {
		t.ByModel = map[string]int64{}
	}
	return usageDTO(t)
}

// storeUsageTotals aliases store.UsageTotals (the zero maps are normalized
// in usageDTOOf).
type storeUsageTotals = struct {
	InputTokens     int64
	OutputTokens    int64
	CacheReadTokens int64
	ByWorker        map[string]int64
	ByModel         map[string]int64
}

func (s *Server) handleTaskUsage(w http.ResponseWriter, r *http.Request) {
	id, st, ok := s.resolveTaskStore(w, r)
	if !ok {
		return
	}
	t, err := st.UsageTotals(r.Context(), id)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, usageDTOOf(t))
}

func (s *Server) handleUsageAll(w http.ResponseWriter, r *http.Request) {
	tasks, err := s.mgr.Tasks("", 0)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	perTask := map[string]usageDTO{}
	// Normalize the total's maps too: a zero-value DTO would serialize
	// "by_worker":null / "by_model":null — the CP3 shape promises objects
	// (per-task entries get this via usageDTOOf; the total must as well).
	total := usageDTO{ByWorker: map[string]int64{}, ByModel: map[string]int64{}}
	for _, t := range tasks {
		st, err := s.mgr.StoreForTask(t.ID)
		if err != nil {
			continue
		}
		tot, err := st.UsageTotals(r.Context(), t.ID)
		if err != nil {
			continue
		}
		d := usageDTOOf(tot)
		perTask[formatID(t.ID)] = d
		total.InputTokens += d.InputTokens
		total.OutputTokens += d.OutputTokens
		total.CacheReadTokens += d.CacheReadTokens
		for w2, n := range d.ByWorker {
			total.ByWorker[w2] += n
		}
		for m2, n := range d.ByModel {
			total.ByModel[m2] += n
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tasks": perTask, "total": total})
}
