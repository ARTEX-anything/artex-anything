// settings.go: the runtime settings API over the app database
// (<DataDir>/app.db). Today: the concurrent worker count (ARTEX
// server/manager.go:317-337 semantics). The stored value is read PER TASK
// START (handleTaskCreate → manager.StartTask), so a change applies to tasks
// started afterwards; existing tasks keep the count they started with.
//
// The value's meaning:
//
//	>0  — override the pack's tuning.workers with exactly this count.
//	=0  — "follow the pack's tuning.workers" (0 is accepted by PUT and
//	      stored; internal/db.Workers maps a stored 0 to DefaultWorkers for
//	      its own callers, so the follow-pack sentinel is carried by
//	      runtimeWorkers below instead).
//	<0  — rejected (400).
//
// The setting STARTS at DefaultWorkers (3): a fresh app.db has no row, and
// runtimeWorkers resolves unset to DefaultWorkers — the runtime setting
// always wins once the server runs (ARTEX read-per-task parity).
package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/artex-anything/artex-anything/internal/db"
)

func (s *Server) handleSettingsGet(w http.ResponseWriter, r *http.Request) {
	n, err := s.runtimeWorkers()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"workers": n})
}

func (s *Server) handleSettingsPut(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Workers *int `json:"workers"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if body.Workers == nil {
		writeErr(w, http.StatusBadRequest, "workers is required")
		return
	}
	n := *body.Workers
	switch {
	case n < 0:
		writeErr(w, http.StatusBadRequest, "workers must be >= 0 (0 = follow the pack's tuning.workers)")
		return
	case n == 0:
		// Follow-pack sentinel: store it verbatim (SetWorkers rejects <=0,
		// so the sentinel rides the raw settings row).
		if err := s.appdb.SetSetting(db.SettingWorkers, "0"); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	default:
		if err := s.appdb.SetWorkers(n); err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"workers": n})
}

// runtimeWorkers returns the worker count to hand the next manager.StartTask:
// the stored value as-is (0 = follow the pack's tuning), DefaultWorkers when
// the row is unset or unparsable/negative (db.Workers' own fallback
// semantics).
func (s *Server) runtimeWorkers() (int, error) {
	v, ok, err := s.appdb.GetSetting(db.SettingWorkers)
	if err != nil {
		return 0, err
	}
	if !ok {
		return db.DefaultWorkers, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 0 {
		return db.DefaultWorkers, nil
	}
	return n, nil
}
