// packs.go: the packs page backend. Lists PacksDir entries that contain a
// pack.yaml, loads each for name/version/description, and — on
// ?validate=1 — runs the packfest validation per pack (on demand, not
// cached; validation reads prompt files and stays honest to the disk).
package server

import (
	"net/http"
	"os"
	"path/filepath"
	"sort"

	"github.com/artex-anything/artex-anything/pack"
)

// packDTO is one packs-page entry. Identity is the pack.yaml `name`
// (canonical — what POST /api/tasks and the verify job accept); `dir` is
// the bundle directory name under PacksDir (storage location, still
// accepted as a back-compat reference).
type packDTO struct {
	Dir         string   `json:"dir"`
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Description string   `json:"description,omitempty"`
	Keywords    []string `json:"keywords,omitempty"`
	// Valid is present only on ?validate=1 (on-demand validation).
	Valid *bool `json:"valid,omitempty"`
	// Problems lists validation failures when Valid is false.
	Problems []string `json:"problems,omitempty"`
}

func (s *Server) handlePacks(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(s.deps.PacksDir)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"packs": []packDTO{}})
		return
	}
	validate := r.URL.Query().Get("validate") == "1"
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(s.deps.PacksDir, e.Name(), "pack.yaml")); err == nil {
				names = append(names, e.Name())
			}
		}
	}
	sort.Strings(names)
	out := make([]packDTO, 0, len(names))
	for _, name := range names {
		dto := packDTO{Dir: name}
		p, err := pack.Load(filepath.Join(s.deps.PacksDir, name))
		if err != nil {
			invalid := false
			dto.Valid = &invalid
			dto.Problems = []string{err.Error()}
			out = append(out, dto)
			continue
		}
		dto.Name, dto.Version, dto.Description = p.Name, p.Version, p.Description
		dto.Keywords = p.Keywords
		if validate {
			// ValidatePack (not p.Validate): relative prompt/rubric paths
			// resolve against the pack dir, not the process cwd.
			if err := pack.ValidatePack(filepath.Join(s.deps.PacksDir, name)); err != nil {
				invalid := false
				dto.Valid = &invalid
				dto.Problems = []string{err.Error()}
			} else {
				valid := true
				dto.Valid = &valid
			}
		}
		out = append(out, dto)
	}
	writeJSON(w, http.StatusOK, map[string]any{"packs": out})
}
