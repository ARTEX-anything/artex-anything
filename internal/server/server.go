// Package server is the ARTEX-anything serve surface: a net/http (Go 1.22+
// pattern mux) API over the manager, JWT-cookie auth, SSE activity streams,
// and an optional embedded SPA (build tag embedui).
//
// Contract snapshot for the frontend: docs/design/03-server-api.md (CP3) —
// every endpoint there has a handler here, and a route-list test keeps the
// two from drifting.
package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/internal/db"
	"github.com/artex-anything/artex-anything/internal/manager"
	"github.com/artex-anything/artex-anything/internal/sideq"
)

// Version is the build/version reported by /api/version (overridden via
// Deps; release builds set it at link time).
var Version = "dev"

// Deps carries the server's configuration as primitives — deliberately
// config-package-agnostic (cmd/artex/serve maps config.Config onto it).
type Deps struct {
	// DataDir holds auth.json (and, via the manager, the per-pack DBs).
	DataDir string
	// UserMCPPath is the user-level MCP registry file
	// (<DataDir>/mcp_servers.json — the CRUD API + the manager pools). Empty
	// defaults to <DataDir>/mcp_servers.json.
	UserMCPPath string
	// PacksDir is the pack bundle root (packs page, wizard/interview jobs).
	PacksDir string
	// Addr is the listen address ("127.0.0.1:8080").
	Addr string
	// Model is the model name recorded on usage rows.
	Model string
	// BaseURL is the configured LLM endpoint (reported by /api/version).
	BaseURL string
	// Version overrides the reported build version ("dev" when empty).
	Version string
	// WorkDir is the default agents' working directory for tasks.
	WorkDir string
	// Concurrency overrides the manager's live-run cap (default 2).
	Concurrency int
	// NewProvider builds the shared LLM backend; nil → engine.ProviderFromEnv.
	// Injectable for tests (scripted provider).
	NewProvider func() (llm.Provider, error)
	// SideAnswer overrides the side-question answer call (S5b); nil → the
	// built-in one-shot no-tools agentcore session over the shared provider.
	// Injectable for tests (fake answers).
	SideAnswer func(ctx context.Context, snap sideq.Snapshot, question string) (string, error)
	// SideQuestionCap overrides the process-wide running side-question cap
	// (0 → sideq.DefaultMaxConcurrent).
	SideQuestionCap int
	// MaxRounds overrides the engine's planner round budget for campaigns
	// launched by this server (0 → manager default). The engine default
	// (25) is sized for short tasks; standing campaigns need a larger
	// budget — deployments tune via ARTEX_MAX_ROUNDS.
	MaxRounds int
	// ResumeOnBoot controls boot auto-resume of interrupted campaigns;
	// nil → manager default (ON). Serve wires it from ARTEX_RESUME_ON_BOOT
	// so deployments can opt into inspect-first recovery.
	ResumeOnBoot *bool
	// Manager injects a pre-built manager (tests); nil → built from Deps.
	Manager *manager.Manager
	// UIHandler overrides the static UI handler (tests inject a fake SPA);
	// nil → the built-in handler (embedui build: embedded webui/dist;
	// otherwise a stub that 404s non-API paths).
	UIHandler http.Handler
	// Logf receives server logs; nil discards.
	Logf func(format string, args ...any)
}

// Server holds the handler dependencies.
type Server struct {
	deps      Deps
	cfgMu     sync.Mutex // guards deps.Model/BaseURL (PUT /api/llm vs GET)
	userMCPMu sync.Mutex // serializes user-registry read-modify-write (PUT/DELETE)
	mgr       *manager.Manager
	appdb     *db.DB // the global app database (<DataDir>/app.db); closed on Shutdown
	sideq     *sideq.Service
	auth      *authStore
	jobs      *jobTable
	logf      func(string, ...any)
	ring      *logRing // every logf line, for GET /api/logs/stream

	// reqMu guards seenReqIDs — the in-memory per-intent request_id dedup of
	// POST /api/tasks/:id/intents/:intentID/messages (ARTEX semantics:
	// in-memory only; a restart forgets).
	reqMu      sync.Mutex
	seenReqIDs map[int64]map[int64]map[string]bool // task → intent → request ids
}

// Handler builds the server's HTTP handler (and the Server handle, for
// tests that poke internals).
func Handler(deps Deps) (http.Handler, *Server, error) {
	if deps.DataDir == "" {
		return nil, nil, errors.New("server: Deps.DataDir is required")
	}
	if deps.PacksDir == "" {
		deps.PacksDir = deps.DataDir
	}
	if deps.UserMCPPath == "" {
		deps.UserMCPPath = filepath.Join(deps.DataDir, "mcp_servers.json")
	}
	if deps.Version != "" {
		Version = deps.Version
	}
	logf := deps.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	// Mirror every server log line into the bounded ring behind
	// GET /api/logs/stream; the configured sink still sees the original call.
	ring := newLogRing()
	sink := logf
	logf = func(format string, args ...any) {
		ring.append(fmt.Sprintf(format, args...))
		sink(format, args...)
	}
	// The global app database (<DataDir>/app.db): runtime settings today,
	// conversation/session tables in later stages. One handle per process,
	// owned by the server and closed on Shutdown. It opens BEFORE the
	// manager so the manager's per-launch workers reader can be wired to
	// the live settings getter.
	appdb, err := db.Open(context.Background(), filepath.Join(deps.DataDir, "app.db"))
	if err != nil {
		return nil, nil, fmt.Errorf("server: opening app db: %w", err)
	}
	mgr := deps.Manager
	if mgr == nil {
		mgr, err = manager.New(manager.Options{
			PacksDir:    deps.PacksDir,
			DataDir:     deps.DataDir,
			UserMCPPath: deps.UserMCPPath,
			Model:       deps.Model,
			Concurrency: deps.Concurrency,
			WorkDir:     deps.WorkDir,
			NewProvider: deps.NewProvider,
			Workers: func() int {
				// Fresh read per launch (ARTEX's read-per-task semantics):
				// resumes and starts both see the current setting, including
				// after a server restart.
				return appdb.Workers()
			},
			MaxRounds:    deps.MaxRounds,
			ResumeOnBoot: deps.ResumeOnBoot,
			Logf:         logf,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("server: building manager: %w", err)
		}
	}
	// Conversations (S4b): hand the SAME app db handle to the manager (the
	// conversation store lives in it) — one sqlite handle per process.
	mgr.AttachConversations(appdb)
	s := &Server{
		deps:       deps,
		mgr:        mgr,
		appdb:      appdb,
		auth:       loadAuth(deps.DataDir),
		jobs:       newJobTable(deps.DataDir),
		logf:       logf,
		ring:       ring,
		seenReqIDs: map[int64]map[int64]map[string]bool{},
	}
	// Side questions (S5b): one process-wide admission service; the answer
	// seam (deps.SideAnswer) is injectable for tests.
	if err := s.buildSideService(); err != nil {
		return nil, nil, fmt.Errorf("server: building side-question service: %w", err)
	}
	return s.routes(), s, nil
}

// Run builds the handler and serves on deps.Addr until the process exits
// (or ListenAndServe fails). Shutdown belongs to the caller's signal
// handling: context-cancel it, then manager.Shutdown for the stores. The
// app database is closed when Run returns.
func Run(deps Deps) error {
	h, s, err := Handler(deps)
	if err != nil {
		return err
	}
	defer s.appdb.Close()
	srv := &http.Server{
		Addr:              deps.Addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
	}
	return srv.ListenAndServe()
}

// Shutdown stops the manager (cancel live runs, bounded wait, close stores)
// and closes the app database.
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.mgr.Shutdown(ctx)
	if cerr := s.appdb.Close(); err == nil {
		err = cerr
	}
	return err
}

// routes wires the mux. Registration order is documentation (the Go 1.22
// mux resolves by pattern specificity, so /api/... always beats "/"), but
// the ORDER-SENSITIVE invariant — the SPA fallback must never swallow /api
// or SSE — is enforced by the /api/ catch-all 404 plus tests.
func (s *Server) routes() http.Handler {
	mux := http.NewServeMux()

	// --- auth (public; /api/auth/me is behind requireAuth) ---
	mux.HandleFunc("POST /api/auth/init", s.handleAuthInit)
	mux.HandleFunc("POST /api/auth/login", s.handleAuthLogin)
	mux.HandleFunc("POST /api/auth/password", s.requireAuth(s.handleAuthPassword))
	mux.HandleFunc("GET /api/auth/state", s.handleAuthState)
	mux.HandleFunc("GET /api/auth/me", s.requireAuth(s.handleAuthMe))

	// --- meta ---
	mux.HandleFunc("GET /api/health", s.handleHealth)
	mux.HandleFunc("GET /api/version", s.handleVersion)

	// --- tasks ---
	mux.HandleFunc("POST /api/tasks", s.requireAuth(s.handleTaskCreate))
	mux.HandleFunc("GET /api/tasks", s.requireAuth(s.handleTaskList))
	mux.HandleFunc("GET /api/tasks/{id}", s.requireAuth(s.handleTaskGet))
	mux.HandleFunc("DELETE /api/tasks/{id}", s.requireAuth(s.handleTaskDelete))
	mux.HandleFunc("POST /api/tasks/{id}/cancel", s.requireAuth(s.handleTaskCancel))
	mux.HandleFunc("GET /api/tasks/{id}/graph", s.requireAuth(s.handleTaskGraph))
	mux.HandleFunc("GET /api/tasks/{id}/nodes/{nodeID}", s.requireAuth(s.handleTaskNode))
	mux.HandleFunc("GET /api/tasks/{id}/entities", s.requireAuth(s.handleTaskEntities))
	mux.HandleFunc("GET /api/tasks/{id}/overview", s.requireAuth(s.handleTaskOverview))
	mux.HandleFunc("GET /api/tasks/{id}/activity", s.requireAuth(s.handleTaskActivity))
	mux.HandleFunc("GET /api/tasks/{id}/activity/stream", s.requireAuth(s.handleActivityStream))
	mux.HandleFunc("GET /api/tasks/{id}/chat/stream", s.requireAuth(s.handleChatStream))
	mux.HandleFunc("GET /api/tasks/{id}/intents", s.requireAuth(s.handleIntents))
	mux.HandleFunc("POST /api/tasks/{id}/intents/{intentID}/pause", s.requireAuth(s.handleIntentPause))
	mux.HandleFunc("POST /api/tasks/{id}/intents/{intentID}/resume", s.requireAuth(s.handleIntentResume))
	mux.HandleFunc("POST /api/tasks/{id}/intents/{intentID}/messages", s.requireAuth(s.handleIntentMessage))
	mux.HandleFunc("GET /api/tasks/{id}/usage", s.requireAuth(s.handleTaskUsage))

	// --- cross-task reads ---
	mux.HandleFunc("GET /api/usage", s.requireAuth(s.handleUsageAll))
	mux.HandleFunc("GET /api/approvals/pending", s.requireAuth(s.handleApprovalsPending))
	mux.HandleFunc("POST /api/approvals/{id}/decide", s.requireAuth(s.handleApprovalDecide))

	// --- packs & jobs ---
	mux.HandleFunc("GET /api/packs", s.requireAuth(s.handlePacks))
	mux.HandleFunc("POST /api/jobs", s.requireAuth(s.handleJobCreate))
	mux.HandleFunc("GET /api/jobs", s.requireAuth(s.handleJobList))
	mux.HandleFunc("GET /api/jobs/{id}", s.requireAuth(s.handleJobGet))
	mux.HandleFunc("POST /api/jobs/{id}/answers", s.requireAuth(s.handleJobAnswer))

	// --- LLM config ---
	mux.HandleFunc("GET /api/llm", s.requireAuth(s.handleLLMGet))
	mux.HandleFunc("PUT /api/llm", s.requireAuth(s.handleLLMPut))

	// --- runtime settings ---
	mux.HandleFunc("GET /api/settings", s.requireAuth(s.handleSettingsGet))
	mux.HandleFunc("PUT /api/settings", s.requireAuth(s.handleSettingsPut))

	// --- MCP registry & server logs ---
	mux.HandleFunc("GET /api/mcp", s.requireAuth(s.handleMCPRegistry))
	mux.HandleFunc("GET /api/mcp/tools", s.requireAuth(s.handleMCPTools))
	mux.HandleFunc("GET /api/mcp/user", s.requireAuth(s.handleMCPUserList))
	mux.HandleFunc("PUT /api/mcp/user/{server}", s.requireAuth(s.handleMCPUserPut))
	mux.HandleFunc("DELETE /api/mcp/user/{server}", s.requireAuth(s.handleMCPUserDelete))
	mux.HandleFunc("POST /api/mcp/user/{server}/refresh", s.requireAuth(s.handleMCPUserRefresh))
	mux.HandleFunc("GET /api/mcp/user/{server}/health", s.requireAuth(s.handleMCPUserHealth))
	mux.HandleFunc("POST /api/mcp/{pack}/{server}/refresh", s.requireAuth(s.handleMCPRefresh))
	mux.HandleFunc("GET /api/mcp/{pack}/{server}/health", s.requireAuth(s.handleMCPHealth))
	mux.HandleFunc("GET /api/logs/stream", s.requireAuth(s.handleLogsStream))

	// --- chat (HITL main role) ---
	mux.HandleFunc("POST /api/chat", s.requireAuth(s.handleChat))

	// --- conversations (standalone chat threads) ---
	mux.HandleFunc("GET /api/conversations", s.requireAuth(s.handleConversationList))
	mux.HandleFunc("POST /api/conversations", s.requireAuth(s.handleConversationCreate))
	mux.HandleFunc("GET /api/conversations/{id}", s.requireAuth(s.handleConversationGet))
	mux.HandleFunc("PATCH /api/conversations/{id}", s.requireAuth(s.handleConversationUpdate))
	mux.HandleFunc("DELETE /api/conversations/{id}", s.requireAuth(s.handleConversationDelete))
	mux.HandleFunc("POST /api/conversations/{id}/messages", s.requireAuth(s.handleConversationMessage))
	mux.HandleFunc("POST /api/conversations/{id}/stop", s.requireAuth(s.handleConversationStop))
	mux.HandleFunc("GET /api/conversations/{id}/stream", s.requireAuth(s.handleConversationStream))
	mux.HandleFunc("GET /api/conversations/{id}/activity", s.requireAuth(s.handleConversationActivity))

	// --- side questions (frozen-snapshot asides) ---
	mux.HandleFunc("POST /api/side-questions", s.requireAuth(s.handleSideQuestionCreate))
	mux.HandleFunc("GET /api/side-questions/{id}/stream", s.requireAuth(s.handleSideQuestionStream))
	mux.HandleFunc("POST /api/side-questions/{id}/cancel", s.requireAuth(s.handleSideQuestionCancel))

	// Unknown /api paths: JSON 404 — the SPA fallback must NEVER answer here.
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, http.StatusNotFound, "unknown API route: "+r.URL.Path)
	})

	// Static UI last: exact file → route-dir/index.html → .html → SPA
	// fallback (webui_embed.go with the embedui tag; 404 stub without).
	ui := s.deps.UIHandler
	if ui == nil {
		ui = builtInUI()
	}
	mux.Handle("/", ui)

	return mux
}

// --- JSON helpers ------------------------------------------------------------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	// Errors from a marshal of our own shapes are unreachable in practice.
	_ = jsonEncode(w, v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"error": msg})
}

// taskIDOf parses the {id} path value.
func taskIDOf(r *http.Request) (int64, bool) {
	return pathID(r.PathValue("id"))
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "version": Version})
}

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"name":     "artex-anything",
		"version":  Version,
		"model":    s.deps.Model,
		"base_url": s.deps.BaseURL,
	})
}
