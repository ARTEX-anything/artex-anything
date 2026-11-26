// mcpuser.go — the user-level MCP registry API. Servers here apply across
// ALL packs (pack mcp.json stays per-bundle); the manager's MCP pools merge
// this registry UNDER each pack's declarations (pack wins on name
// conflicts) and expand ${VAR} templates from the serve process environment
// at connect time.
//
// Secret discipline: every endpoint below — and the registry file itself —
// sees TEMPLATES only. Values are stored exactly as PUT (`${VAR}` passes
// through untouched); expansion happens exclusively at connect
// (config.ExpandMCPServerSpec via the pools and the probes here). There is
// deliberately NO raw-secret detection on PUT: the file is the user's own
// machine-local config under their data directory, and the documented
// contract is "reference secrets as ${VAR}". Health/refresh results never
// echo connection material either (they report tool names and errors).
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/artex-anything/artex-anything/internal/config"
	"github.com/artex-anything/artex-anything/pack"
)

// userMCPServerDTO is one registry entry as STORED — templates, never
// expanded values. `env` is the merged env+headers set (the mcp.json
// convention: headers fold into env at load; PUT accepts both spellings).
type userMCPServerDTO struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport"`
	URL       string            `json:"url,omitempty"`
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Insecure  bool              `json:"insecure,omitempty"`
	Roles     []string          `json:"roles,omitempty"` // empty = all roles
	Enabled   bool              `json:"enabled"`
}

// userMCPPutBody is the PUT /api/mcp/user/{name} request: the spec shape
// plus the explicit `headers` spelling (merged over `env`, headers winning
// on conflict — same rule as mcp.json rows).
type userMCPPutBody struct {
	Type      string            `json:"type,omitempty"`
	Transport string            `json:"transport,omitempty"`
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	URL       string            `json:"url,omitempty"`
	Insecure  bool              `json:"insecure,omitempty"`
	Roles     []string          `json:"roles,omitempty"`
	Enabled   *bool             `json:"enabled,omitempty"`
}

// userMCPCacheDir is where user-server tool mirrors live (the pack mirrors'
// sibling under the data directory instead of a pack bundle — user servers
// belong to no pack): <DataDir>/.cache/mcp/<server>.json.
func (s *Server) userMCPCacheDir() string { return s.deps.DataDir }

// handleMCPUserList serves GET /api/mcp/user — the registry as stored.
func (s *Server) handleMCPUserList(w http.ResponseWriter, r *http.Request) {
	servers, err := config.LoadUserMCPServers(s.deps.UserMCPPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	out := []userMCPServerDTO{}
	for _, name := range mcpSortedNames(servers) {
		out = append(out, userMCPServerDTOFromSpec(servers[name]))
	}
	writeJSON(w, http.StatusOK, map[string]any{"servers": out})
}

// handleMCPUserPut serves PUT /api/mcp/user/{name} — validate + upsert +
// persist the whole registry atomically. Values pass through untouched
// (${VAR} templates stay templates); expansion happens only at connect.
func (s *Server) handleMCPUserPut(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("server")
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "reading request body: "+err.Error())
		return
	}
	var body userMCPPutBody
	if err := json.Unmarshal(raw, &body); err != nil {
		writeErr(w, http.StatusBadRequest, "parsing request body: "+err.Error())
		return
	}
	env := make(map[string]string, len(body.Env)+len(body.Headers))
	for k, v := range body.Env {
		env[k] = v
	}
	for k, v := range body.Headers { // explicit HTTP spelling wins on conflict
		env[k] = v
	}
	spec := pack.MCPServerSpec{
		Name:      name,
		Transport: firstNonEmpty(body.Transport, body.Type),
		Command:   body.Command,
		Args:      body.Args,
		Env:       env,
		URL:       body.URL,
		Insecure:  body.Insecure,
		Roles:     body.Roles,
		Enabled:   body.Enabled == nil || *body.Enabled,
	}
	// Serialize read-modify-write so two PUTs cannot drop each other's row.
	s.userMCPMu.Lock()
	defer s.userMCPMu.Unlock()
	if err := config.UpsertUserMCPServer(s.deps.UserMCPPath, name, spec); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	// Respond with the STORED spec (transport inference applied server-side,
	// so the UI can render what actually persisted).
	stored, err := config.LoadUserMCPServers(s.deps.UserMCPPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, userMCPServerDTOFromSpec(stored[name]))
}

// handleMCPUserDelete serves DELETE /api/mcp/user/{name}.
func (s *Server) handleMCPUserDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("server")
	s.userMCPMu.Lock()
	defer s.userMCPMu.Unlock()
	if err := config.DeleteUserMCPServer(s.deps.UserMCPPath, name); err != nil {
		writeErr(w, http.StatusNotFound, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "name": name})
}

// handleMCPUserRefresh serves POST /api/mcp/user/{server}/refresh — the
// user-server sibling of the pack refresh route (separate paths: user
// servers resolve without a pack parameter). Connects with ${VAR}
// expansion, tools/lists, mirrors to <DataDir>/.cache/mcp/<server>.json.
func (s *Server) handleMCPUserRefresh(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("server")
	spec, ok := s.userMCPSpec(w, name)
	if !ok {
		return
	}
	if !spec.Enabled {
		writeErr(w, http.StatusConflict, fmt.Sprintf("user MCP server %q is disabled", name))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), mcpRefreshTimeout)
	defer cancel()
	tools, err := s.mcpListTools(ctx, spec)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err.Error())
		return
	}
	infos := make([]mcpToolInfo, 0, len(tools))
	for _, t := range tools {
		infos = append(infos, mcpToolInfo{Name: t.Name(), Description: t.Description(), Schema: t.InputSchema()})
	}
	if err := writeMCPCache(s.userMCPCacheDir(), &mcpCacheFile{
		Server:    name,
		Pack:      "user",
		Transport: spec.Transport,
		UpdatedAt: time.Now(),
		Tools:     infos,
	}); err != nil {
		s.logf("mcp refresh user/%s: cache write failed: %v", name, err)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pack":       "user",
		"server":     name,
		"transport":  spec.Transport,
		"updated_at": time.Now(),
		"tools":      infos,
		"count":      len(infos),
	})
}

// handleMCPUserHealth serves GET /api/mcp/user/{server}/health — same
// contract as the pack health route: failures are data (ok:false with a
// structured error), never a 5xx. Recorded on the user mirror.
func (s *Server) handleMCPUserHealth(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("server")
	spec, ok := s.userMCPSpec(w, name)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), mcpRefreshTimeout)
	defer cancel()
	start := time.Now()
	err := s.mcpProbe(ctx, spec)
	health := &mcpHealthInfo{
		OK:        err == nil,
		CheckedAt: time.Now(),
		Error:     errorMessage(err),
	}
	if cache, readErr := readMCPCache(s.userMCPCacheDir(), name); readErr == nil {
		cache.LastHealth = health
		if writeErr := writeMCPCache(s.userMCPCacheDir(), cache); writeErr != nil {
			s.logf("mcp health user/%s: cache write failed: %v", name, writeErr)
		}
	} else {
		_ = writeMCPCache(s.userMCPCacheDir(), &mcpCacheFile{
			Server: name, Pack: "user", Transport: spec.Transport,
			UpdatedAt: time.Now(), Tools: []mcpToolInfo{}, LastHealth: health,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pack":       "user",
		"server":     name,
		"ok":         health.OK,
		"error":      health.Error,
		"checked_at": health.CheckedAt,
		"latency_ms": time.Since(start).Milliseconds(),
	})
}

// userMCPSpec loads the registry and resolves one named server, expanding
// ${VAR} templates for the live probe (expanded values never leave this
// function — the registry file and every registry response stay templates).
// Has written the response when ok=false.
func (s *Server) userMCPSpec(w http.ResponseWriter, name string) (pack.MCPServerSpec, bool) {
	servers, err := config.LoadUserMCPServers(s.deps.UserMCPPath)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return pack.MCPServerSpec{}, false
	}
	raw, ok := servers[name]
	if !ok {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("no user MCP server named %q (PUT /api/mcp/user/%s first)", name, name))
		return pack.MCPServerSpec{}, false
	}
	spec, err := config.ExpandMCPServerSpec(raw)
	if err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return pack.MCPServerSpec{}, false
	}
	return spec, true
}

// userMCPServerDTOFromSpec renders the stored spec (templates verbatim).
func userMCPServerDTOFromSpec(spec pack.MCPServerSpec) userMCPServerDTO {
	return userMCPServerDTO{
		Name:      spec.Name,
		Transport: spec.Transport,
		URL:       spec.URL,
		Command:   spec.Command,
		Args:      spec.Args,
		Env:       spec.Env,
		Insecure:  spec.Insecure,
		Roles:     spec.Roles,
		Enabled:   spec.Enabled,
	}
}

// mergeUserMCPRegistry folds the user registry into GET /api/mcp's output:
// pack entries keep source:"pack"; user entries follow with source:"user"
// (Pack "user", Dir empty — they belong to no pack). A name that exists in
// BOTH lists appears twice: the pack row is what every engine pool actually
// connects (pack wins), and the user row stays visible so the UI can flag
// the shadowed entry (see docs/design/03-server-api.md §MCP registry).
func (s *Server) mergeUserMCPRegistry(out []mcpServerDTO) []mcpServerDTO {
	servers, err := config.LoadUserMCPServers(s.deps.UserMCPPath)
	if err != nil {
		s.logf("mcp registry: reading user registry: %v", err)
		return out
	}
	for _, name := range mcpSortedNames(servers) {
		spec := servers[name]
		dto := mcpServerDTO{
			Name:      spec.Name,
			Pack:      "user",
			Transport: spec.Transport,
			Enabled:   spec.Enabled,
			URL:       spec.URL,
			Command:   spec.Command,
			Source:    "user",
			Roles:     spec.Roles,
		}
		if cache, err := readMCPCache(s.userMCPCacheDir(), name); err == nil {
			dto.ToolCount = len(cache.Tools)
			ts := cache.UpdatedAt
			dto.UpdatedAt = &ts
			dto.LastHealth = cache.LastHealth
		}
		out = append(out, dto)
	}
	return out
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
