// mcp.go: the MCP registry API — a read-side view over the packs'
// mcp.json declarations plus a disk cache mirror of the last successful
// tools/list per server (<packdir>/.cache/mcp/<server>.json). Connects happen
// on demand only (refresh / health): the registry itself never spawns servers.
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/Autumn-27/norma/mcp"
	actool "github.com/Autumn-27/norma/tool"

	"github.com/artex-anything/artex-anything/internal/config"
	"github.com/artex-anything/artex-anything/internal/mcphttp"
	"github.com/artex-anything/artex-anything/pack"
)

// mcpRefreshTimeout bounds one connect+tools/list round trip. Long enough for
// a cold stdio spawn (npm/npx startup), short enough that an HTTP request
// cannot hang the server's handler pool.
const mcpRefreshTimeout = 45 * time.Second

// mcpToolInfo is one cached tool row (the registry does not keep CoreTools —
// those live only inside an engine run's pool).
type mcpToolInfo struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Schema      map[string]any `json:"schema,omitempty"`
}

// mcpHealthInfo is the last probe outcome recorded on the cache mirror.
type mcpHealthInfo struct {
	OK        bool      `json:"ok"`
	CheckedAt time.Time `json:"checked_at"`
	Error     string    `json:"error,omitempty"`
}

// mcpCacheFile is the on-disk mirror shape (/<packdir>/.cache/mcp/<server>.json).
type mcpCacheFile struct {
	Server     string         `json:"server"`
	Pack       string         `json:"pack"`
	Transport  string         `json:"transport"`
	UpdatedAt  time.Time      `json:"updated_at"`
	Tools      []mcpToolInfo  `json:"tools"`
	LastHealth *mcpHealthInfo `json:"last_health,omitempty"`
}

// mcpServerDTO is one registry entry on GET /api/mcp. Source distinguishes
// pack-declared servers (mcp.json) from user-level ones
// (<DataDir>/mcp_servers.json); url/command are STORED templates — ${VAR}
// expansion happens at connect time only.
type mcpServerDTO struct {
	Name       string         `json:"name"`
	Pack       string         `json:"pack"` // canonical pack.yaml name ("user" for user-level rows)
	Dir        string         `json:"dir"`  // bundle directory under PacksDir ("" for user rows)
	Transport  string         `json:"transport"`
	Enabled    bool           `json:"enabled"`
	URL        string         `json:"url,omitempty"`
	Command    string         `json:"command,omitempty"`
	Source     string         `json:"source"`          // "pack" | "user"
	Roles      []string       `json:"roles,omitempty"` // user rows: role scoping (empty = all roles)
	ToolCount  int            `json:"tool_count"`      // from the cache mirror (0 = never refreshed)
	UpdatedAt  *time.Time     `json:"updated_at,omitempty"`
	LastHealth *mcpHealthInfo `json:"last_health,omitempty"`
}

// resolvePackDir maps a pack reference (canonical pack.yaml name, or the
// bundle directory name — the same dual resolution POST /api/tasks accepts)
// to its bundle directory. Returns ok=false (and has already written the
// response) when no pack matches.
func (s *Server) resolvePackDir(w http.ResponseWriter, ref string) (string, string, bool) {
	if ref == "" || ref != filepath.Base(ref) || filepath.IsAbs(ref) {
		writeErr(w, http.StatusBadRequest, "bad pack reference: "+ref)
		return "", "", false
	}
	entries, err := os.ReadDir(s.deps.PacksDir)
	if err != nil {
		writeErr(w, http.StatusNotFound, "packs directory is unreadable: "+err.Error())
		return "", "", false
	}
	type hit struct{ dir, name string }
	var hits []hit
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(s.deps.PacksDir, e.Name())
		p, err := pack.Load(dir)
		if err != nil {
			continue
		}
		if p.Name == ref || e.Name() == ref {
			hits = append(hits, hit{dir: dir, name: p.Name})
			if p.Name == ref {
				break // canonical match wins outright
			}
		}
	}
	if len(hits) == 0 {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("unknown pack %q", ref))
		return "", "", false
	}
	// A dir-name collision across differently-named packs: canonical (name)
	// matches first.
	h := hits[0]
	for _, x := range hits {
		if x.name == ref {
			h = x
			break
		}
	}
	return h.dir, h.name, true
}

// handleMCPRegistry serves GET /api/mcp — every mcp.json server across the
// loaded packs, merged with the cache mirrors.
func (s *Server) handleMCPRegistry(w http.ResponseWriter, r *http.Request) {
	entries, err := os.ReadDir(s.deps.PacksDir)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"servers": []mcpServerDTO{}})
		return
	}
	out := []mcpServerDTO{}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(s.deps.PacksDir, e.Name())
		p, err := pack.Load(dir)
		if err != nil {
			continue // unloadable packs list no servers
		}
		for _, name := range mcpSortedNames(p.MCPServers) {
			spec := p.MCPServers[name]
			dto := mcpServerDTO{
				Name:      spec.Name,
				Pack:      p.Name,
				Dir:       e.Name(),
				Transport: spec.Transport,
				Enabled:   spec.Enabled,
				URL:       spec.URL,
				Command:   spec.Command,
				Source:    "pack",
			}
			if cache, err := readMCPCache(dir, name); err == nil {
				dto.ToolCount = len(cache.Tools)
				ts := cache.UpdatedAt
				dto.UpdatedAt = &ts
				dto.LastHealth = cache.LastHealth
			}
			out = append(out, dto)
		}
	}
	out = s.mergeUserMCPRegistry(out)
	writeJSON(w, http.StatusOK, map[string]any{"servers": out})
}

// handleMCPTools serves GET /api/mcp/tools?pack=&server= — the cached tool
// list from the last refresh.
func (s *Server) handleMCPTools(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	ref, serverName := q.Get("pack"), q.Get("server")
	if ref == "" || serverName == "" {
		writeErr(w, http.StatusBadRequest, "pack and server query parameters are required")
		return
	}
	dir, canonical, ok := s.resolvePackDir(w, ref)
	if !ok {
		return
	}
	p, err := pack.Load(dir)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if _, ok := p.MCPServers[serverName]; !ok {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("pack %q declares no MCP server %q", canonical, serverName))
		return
	}
	cache, err := readMCPCache(dir, serverName)
	if err != nil {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("no cached tool list for %s/%s (POST /api/mcp/%s/%s/refresh first)", canonical, serverName, ref, serverName))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pack":       canonical,
		"server":     serverName,
		"transport":  cache.Transport,
		"updated_at": cache.UpdatedAt,
		"tools":      cache.Tools,
		"count":      len(cache.Tools),
	})
}

// handleMCPRefresh serves POST /api/mcp/{pack}/{server}/refresh — connect,
// tools/list, mirror to <packdir>/.cache/mcp/<server>.json, return the tools.
func (s *Server) handleMCPRefresh(w http.ResponseWriter, r *http.Request) {
	ref, serverName := r.PathValue("pack"), r.PathValue("server")
	dir, canonical, ok := s.resolvePackDir(w, ref)
	if !ok {
		return
	}
	p, err := pack.Load(dir)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	spec, ok := p.MCPServers[serverName]
	if !ok {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("pack %q declares no MCP server %q", canonical, serverName))
		return
	}
	if !spec.Enabled {
		writeErr(w, http.StatusConflict, fmt.Sprintf("MCP server %s/%s is disabled in mcp.json", canonical, serverName))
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
	if err := writeMCPCache(dir, &mcpCacheFile{
		Server:    serverName,
		Pack:      canonical,
		Transport: spec.Transport,
		UpdatedAt: time.Now(),
		Tools:     infos,
	}); err != nil {
		s.logf("mcp refresh %s/%s: cache write failed: %v", canonical, serverName, err)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pack":       canonical,
		"server":     serverName,
		"transport":  spec.Transport,
		"updated_at": time.Now(),
		"tools":      infos,
		"count":      len(infos),
	})
}

// handleMCPHealth serves GET /api/mcp/{pack}/{server}/health — a live probe
// (handshake + tools/list). The outcome is a 200 JSON body either way:
// failures are data, not errors, so the UI can render a badge without
// status-code branching. The result is recorded on the cache mirror.
func (s *Server) handleMCPHealth(w http.ResponseWriter, r *http.Request) {
	ref, serverName := r.PathValue("pack"), r.PathValue("server")
	dir, canonical, ok := s.resolvePackDir(w, ref)
	if !ok {
		return
	}
	p, err := pack.Load(dir)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	spec, ok := p.MCPServers[serverName]
	if !ok {
		writeErr(w, http.StatusNotFound, fmt.Sprintf("pack %q declares no MCP server %q", canonical, serverName))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), mcpRefreshTimeout)
	defer cancel()
	start := time.Now()
	err = s.mcpProbe(ctx, spec)
	health := &mcpHealthInfo{
		OK:        err == nil,
		CheckedAt: time.Now(),
		Error:     errorMessage(err),
	}
	if cache, readErr := readMCPCache(dir, serverName); readErr == nil {
		cache.LastHealth = health
		if writeErr := writeMCPCache(dir, cache); writeErr != nil {
			s.logf("mcp health %s/%s: cache write failed: %v", canonical, serverName, writeErr)
		}
	} else {
		// No mirror yet — health is the first contact; record one with no
		// tool list so the registry still shows the outcome.
		_ = writeMCPCache(dir, &mcpCacheFile{
			Server: serverName, Pack: canonical, Transport: spec.Transport,
			UpdatedAt: time.Now(), Tools: []mcpToolInfo{}, LastHealth: health,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"pack":       canonical,
		"server":     serverName,
		"ok":         health.OK,
		"error":      health.Error,
		"checked_at": health.CheckedAt,
		"latency_ms": time.Since(start).Milliseconds(),
	})
}

// mcpListTools connects to one declared server, lists its tools, and closes.
func (s *Server) mcpListTools(ctx context.Context, spec pack.MCPServerSpec) ([]actool.CoreTool, error) {
	c, err := s.mcpConnect(ctx, spec)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.Tools(ctx)
}

// mcpProbe connects and runs one tools/list round trip.
func (s *Server) mcpProbe(ctx context.Context, spec pack.MCPServerSpec) error {
	c, err := s.mcpConnect(ctx, spec)
	if err != nil {
		return err
	}
	defer c.Close()
	return c.Probe(ctx)
}

// mcpConnector abstracts the three transports behind one Probe/Tools/Close
// surface: norma's stdio client for command servers, mcphttp for the two
// remote transports. (norma mcp.Client's Tools already returns CoreTools, so
// both client families share this shape.)
type mcpConnector interface {
	Tools(ctx context.Context) ([]actool.CoreTool, error)
	Probe(ctx context.Context) error
	Close() error
}

func (s *Server) mcpConnect(ctx context.Context, spec pack.MCPServerSpec) (mcpConnector, error) {
	// ${VAR} templates expand here — connect time — for pack and user
	// servers alike; files and registry responses always carry templates.
	spec, err := config.ExpandMCPServerSpec(spec)
	if err != nil {
		return nil, err
	}
	switch spec.Transport {
	case pack.MCPTransportStdio:
		c, err := mcp.NewStdioClient(ctx, spec.Name, spec.Command, spec.Env, spec.Args...)
		if err != nil {
			return nil, err
		}
		// norma's client has no Probe; a tools/list round trip is the same
		// liveness signal.
		return stdioConnector{c}, nil
	case pack.MCPTransportHTTP:
		return mcphttp.New(ctx, spec.Name, spec.URL, spec.Env, spec.Insecure)
	case pack.MCPTransportSSE:
		return mcphttp.NewSSE(ctx, spec.Name, spec.URL, spec.Env, spec.Insecure)
	default:
		return nil, fmt.Errorf("unknown MCP transport %q", spec.Transport)
	}
}

// stdioConnector adapts norma's mcp.Client to mcpConnector (Probe = one
// tools/list round trip through the live session).
type stdioConnector struct{ c *mcp.Client }

func (w stdioConnector) Tools(ctx context.Context) ([]actool.CoreTool, error) {
	return w.c.Tools(ctx)
}

func (w stdioConnector) Probe(ctx context.Context) error {
	_, err := w.c.Tools(ctx)
	return err
}

func (w stdioConnector) Close() error { return w.c.Close() }

// --- cache mirror I/O ------------------------------------------------------------

func mcpCachePath(packDir, server string) string {
	return filepath.Join(packDir, ".cache", "mcp", server+".json")
}

func readMCPCache(packDir, server string) (*mcpCacheFile, error) {
	raw, err := os.ReadFile(mcpCachePath(packDir, server))
	if err != nil {
		return nil, err
	}
	var c mcpCacheFile
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

func writeMCPCache(packDir string, c *mcpCacheFile) error {
	if err := os.MkdirAll(filepath.Join(packDir, ".cache", "mcp"), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(mcpCachePath(packDir, c.Server), raw, 0o644)
}

func mcpSortedNames(m map[string]pack.MCPServerSpec) []string {
	out := make([]string, 0, len(m))
	for name := range m {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func errorMessage(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
