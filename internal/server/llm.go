// llm.go: GET/PUT /api/llm — the effective LLM endpoint selection (model,
// base_url) the C2 system page renders.
//
// GET returns what the server is running with (Deps.Model/Deps.BaseURL).
// PUT validates the model non-empty, persists BOTH values to
// <DataDir>/config.json via internal/config.SetLLM (unknown config fields
// preserved), and reflects them in subsequent GETs. Persistence takes full
// effect on the next process start: the shared LLM provider is built once
// (manager.Provider), so a restart re-reads config.json (ARTEX_MODEL/ env
// still beats the file on that read, per config.Load's precedence).
package server

import (
	"net/http"
	"path/filepath"
	"strings"

	"github.com/artex-anything/artex-anything/internal/config"
)

// llmDTO is the /api/llm wire shape.
type llmDTO struct {
	Model   string `json:"model"`
	BaseURL string `json:"base_url"`
}

func (s *Server) handleLLMGet(w http.ResponseWriter, r *http.Request) {
	s.cfgMu.Lock()
	dto := llmDTO{Model: s.deps.Model, BaseURL: s.deps.BaseURL}
	s.cfgMu.Unlock()
	writeJSON(w, http.StatusOK, dto)
}

func (s *Server) handleLLMPut(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Model   string `json:"model"`
		BaseURL string `json:"base_url"`
	}
	if !decodeBody(w, r, &body) {
		return
	}
	if strings.TrimSpace(body.Model) == "" {
		writeErr(w, http.StatusBadRequest, "model is required")
		return
	}
	if err := config.SetLLM(filepath.Join(s.deps.DataDir, "config.json"), body.Model, body.BaseURL); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.cfgMu.Lock()
	s.deps.Model = strings.TrimSpace(body.Model)
	s.deps.BaseURL = strings.TrimSpace(body.BaseURL)
	dto := llmDTO{Model: s.deps.Model, BaseURL: s.deps.BaseURL}
	s.cfgMu.Unlock()
	s.logf("llm config updated: model=%s base_url=%q (provider rebuilds on restart)", dto.Model, dto.BaseURL)
	writeJSON(w, http.StatusOK, dto)
}
