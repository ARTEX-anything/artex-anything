// Package manager owns the serve-side lifecycle of engine runs: one sqlite
// store handle per pack database (opened once, closed on shutdown), one
// engine goroutine per task (cancel, concurrency cap, result tracking), the
// live event fan-out that feeds SSE subscribers, and the boot-time
// reconciliation that sweeps tasks left `running` by a previous process.
//
// Config construction follows agent A1's notes exactly: every task run gets
//
//	loop.Config{
//	    Events:  <manager fan-out>,      // Event.ID == activity row id
//	    Guard:   guard.New(pack.GuardSpec),
//	    AskPolicy: loop.AskQueue,
//	    Approvals: loop.StoreApprovalSink{Store: st},
//	    SeedOriginGoal: true,
//	    SettleGrace: 0,                  // engine default
//	    Model: <configured model>,
//	}
//
// and the LLM provider is built once (engine.ProviderFromEnv) and shared by
// every run, the HITL chat sessions, and job providers.
package manager

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/guard"
	"github.com/artex-anything/artex-anything/engine/loop"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/internal/config"
	"github.com/artex-anything/artex-anything/internal/db"
	"github.com/artex-anything/artex-anything/internal/packs"
	"github.com/artex-anything/artex-anything/pack"

	// Registers the sqlite driver store.Open dispatches on.
	_ "github.com/artex-anything/artex-anything/engine/store/sqlite"
)

// DefaultConcurrency caps simultaneously RUNNING engine tasks (the plan's
// single-writer sqlite mitigation; one DB per pack already isolates packs,
// but the planner/worker fan-out per task justifies a low global cap).
const DefaultConcurrency = 2

// Sentinel errors the server maps to HTTP statuses.
var (
	// ErrAtCapacity — StartTask refused: the concurrency cap is busy (HTTP 409).
	ErrAtCapacity = errors.New("manager: concurrency cap reached")
	// ErrClosed — the manager is shut down (HTTP 503).
	ErrClosed = errors.New("manager: shut down")
	// ErrUnknownPack — no pack under PacksDir matches the reference, by
	// manifest name or bundle directory (HTTP 404).
	ErrUnknownPack = errors.New("manager: unknown pack")
	// ErrUnknownTask — no task with this id in any pack store (HTTP 404).
	ErrUnknownTask = errors.New("manager: unknown task")
	// ErrTaskRunning — the task has a live engine goroutine (HTTP 409).
	ErrTaskRunning = errors.New("manager: task is running")
	// ErrBadPack — a matching bundle exists but fails to load (HTTP 422/500).
	ErrBadPack = errors.New("manager: pack failed to load")
)

// Options configure the manager. Everything except PacksDir/DataDir has a
// workable zero value; NewProvider and OpenStore exist for tests (scripted
// provider; in-memory store) and default to the real engine backends.
type Options struct {
	// PacksDir is the pack bundle root: PacksDir/<dir>/pack.yaml. A pack is
	// referenced by its manifest `name` (canonical) or its bundle directory
	// name (back-compat); see internal/packs.
	PacksDir string
	// DataDir is the per-pack database root: DataDir/data/<pack>.db where
	// <pack> is the canonical manifest name.
	DataDir string
	// UserMCPPath is the user-level MCP registry file
	// (<DataDir>/mcp_servers.json; see internal/config). Empty = no user
	// registry (pack mcp.json servers only). Loaded fresh per engine run
	// and per chat turn so CRUD edits apply without a restart; a load error
	// degrades to "no user servers" with a log line (a broken registry must
	// never take existing runs down).
	UserMCPPath string
	// Model is the model name recorded on usage rows (attribution only).
	Model string
	// Concurrency caps live engine runs; <=0 uses DefaultConcurrency.
	Concurrency int
	// WorkDir is the default agents' working directory for tasks that do
	// not carry their own (StartTask override).
	WorkDir string
	// ResumeOnBoot controls boot auto-resume of interrupted campaigns
	// (survivability): tasks persisted as `running` by a previous process
	// are re-launched instead of swept. Default (nil): ON — an interrupted
	// campaign resumes on boot; its orphaned `running` intents are CASed
	// back to `open` (re-claimable; the per-intent transcripts resume the
	// conversations where the old process died) and a fresh engine run is
	// launched over the task. Set false to keep the inspect-first behavior:
	// orphaned tasks are swept to `stopped` with a journalled sweep row and
	// only resume when explicitly asked (resumeTask). A task whose graph
	// carries neither an open goal nor any active intent is never
	// auto-resumed (nothing to continue); it sweeps to stopped as before.
	ResumeOnBoot *bool
	// NewProvider builds the shared LLM backend; nil → engine.ProviderFromEnv
	// (built lazily on first use, once). Injectable for tests.
	NewProvider func() (llm.Provider, error)
	// ProviderForModel builds a provider for a NON-host model — the role
	// router's factory for the worker model override (pack roles[].model,
	// else ARTEX_WORKER_MODEL; precedence documented on loop.WorkerModel).
	// nil → engine.ProviderFromEnv(model). Injectable for tests (scripted
	// per-model providers).
	ProviderForModel func(model string) (llm.Provider, error)
	// Workers reads the runtime worker-pool setting fresh per engine launch
	// (StartTask AND resumeTask) — the server wires it to the app-db
	// settings getter. Values >0 override the pack's tuning.workers; 0 =
	// follow the pack. Without it the manager falls back to the last
	// StartTask override, which is stale after a server restart (a resumed
	// run would silently shrink the pool — observed live).
	Workers func() int
	// MaxRounds overrides the engine's planner round budget (loop default
	// 25) for every launch. 0 = engine default. Long-horizon campaigns (the
	// multi-day, many-intent kind boot recovery exists for) exhaust 25
	// rounds quickly — each standing-by wake counts — so hosts running
	// survivable campaigns should raise this; a budget-exhausted settle
	// mid-campaign is exactly the "death" boot recovery then has to undo.
	MaxRounds int
	// OpenStore opens (and generates the schema of) one pack's database;
	// nil → store.Open at DBPath(pack). Injectable for tests.
	OpenStore func(packName string) (store.GraphStore, error)
	// DBPath maps a pack name to its sqlite file; nil → DataDir/<pack>.db.
	DBPath func(packName string) string
	// ConversationGuardSpec compiles the guard policy conversation turns wrap
	// the norma built-ins in (the chat.go mechanics). Zero value = no rules
	// (allow-all): conversations are pack-free, so there are no pack guard
	// rules to apply (documented deviation). Set it to tighten.
	ConversationGuardSpec pack.GuardSpec
	// Logf receives progress logs; nil discards.
	Logf func(format string, args ...any)
}

// Run is one live (or just-finished) engine run tracked by the manager.
type Run struct {
	TaskID int64
	Pack   string
	Cancel context.CancelCauseFunc
	// ctl is the run's supervision handle: loop.Run binds it for the run's
	// lifetime (pause/resume/steer/kill intents, detached chat messages) and
	// every method errors once the run has returned (Control.Live).
	ctl *loop.Control
	// hints carries human hints to the planner (the "planner" chat channel;
	// buffered, overflow is refused by SendHint).
	hints chan engine.HintEvent
	// workers is the effective worker-pool size the run started with (the
	// pack's tuning.workers, or the runtime override passed to StartTask).
	workers  int
	done     chan struct{}
	result   engine.EngineResult
	err      error
	canceled atomic.Bool // user/shutdown cancel (status corrected to "stopped")
}

// Done reports whether the run has finished.
func (r *Run) Done() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// Control returns the run's supervision handle (non-nil, but its methods
// error once the run has returned — check Control.Live first).
func (r *Run) Control() *loop.Control { return r.ctl }

// Workers returns the effective worker-pool size the run started with.
func (r *Run) Workers() int { return r.workers }

// Result returns the engine result and error of a finished run (zero values
// while still running).
func (r *Run) Result() (engine.EngineResult, error) {
	<-r.done
	return r.result, r.err
}

// Manager manages per-pack stores and per-task runs.
type Manager struct {
	opts Options
	logf func(string, ...any)

	mu       sync.Mutex
	stores   map[string]store.GraphStore
	packs    map[string]loadedPack
	runs     map[int64]*Run
	results  map[int64]settledResult
	taskPack map[int64]string // task id → pack name (rebuilds on boot)
	// workDirs remembers the agents' working directory each task launched
	// with, so resumeTask revives the run in the same directory (StartTask's
	// workDir argument is per-call and otherwise lost after settle).
	workDirs map[int64]string
	// runtimeWorkers is the last worker-count override the server passed to
	// StartTask (its stored settings value). resumeTask re-reads it per
	// resume, exactly like StartTask re-reads it per launch; 0 = follow the
	// pack's tuning.workers.
	runtimeWorkers int
	closed         bool

	subs *fanout

	// Standalone conversations (S4b): the app db's conversation store
	// (attached post-construction — see AttachConversations), a SECOND fanout
	// keyed by conversation id, the per-conversation in-flight turns, and the
	// dedicated transcript store (lazy; see conversation.go).
	convDB          *db.DB
	convSubs        *fanout
	convRuns        map[int64]*convRun
	convTranscripts *transcript.Store
	convTxOnce      sync.Once

	providerOnce sync.Once
	provider     llm.Provider
	providerErr  error
}

type loadedPack struct {
	p   *pack.Pack
	dir string
}

// settledResult is the retained EngineResult of a task's last run in this
// process (see SettledResult).
type settledResult struct {
	res engine.EngineResult
	err error
}

// New builds a manager and reconciles boot state: tasks persisted as
// `running` with no live goroutine (i.e. every task — nothing is live at
// boot) are orphans of the previous process. By default (ResumeOnBoot on)
// the orphan's campaign is RESUMED: mid-flight intents are CASed back to
// `open` and a fresh engine run is launched over the task (bootRecover);
// with ResumeOnBoot explicitly false the orphan is swept to `stopped` with
// a journalled sweep row, so a crashed process never leaves phantom
// in-flight work and nothing restarts unbidden.
func New(opts Options) (*Manager, error) {
	if opts.Concurrency <= 0 {
		opts.Concurrency = DefaultConcurrency
	}
	logf := opts.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	m := &Manager{
		opts:     opts,
		logf:     logf,
		stores:   map[string]store.GraphStore{},
		packs:    map[string]loadedPack{},
		runs:     map[int64]*Run{},
		results:  map[int64]settledResult{},
		taskPack: map[int64]string{},
		workDirs: map[int64]string{},
		subs:     newFanout(),
		convSubs: newFanout(),
		convRuns: map[int64]*convRun{},
	}
	m.reconcile()
	return m, nil
}

// listPackDirs returns the pack bundle directories under PacksDir (entries
// that contain a pack.yaml), sorted.
func (m *Manager) listPackDirs() []string {
	entries, err := os.ReadDir(m.opts.PacksDir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(m.opts.PacksDir, e.Name(), "pack.yaml")); err != nil {
			continue
		}
		out = append(out, filepath.Join(m.opts.PacksDir, e.Name()))
	}
	return out
}

// Pack returns the loaded pack manifest for a pack reference — the pack.yaml
// `name` (canonical) or a bundle directory name under PacksDir (back-compat).
// ErrUnknownPack when nothing matches (the message lists the available
// packs), ErrBadPack when a matching bundle fails to load.
func (m *Manager) Pack(ref string) (*pack.Pack, error) {
	p, _, err := m.pack(ref)
	return p, err
}

// PackDir returns the bundle directory of a pack ("" when the reference
// resolves to nothing).
func (m *Manager) PackDir(ref string) string {
	_, dir, _ := m.pack(ref)
	return dir
}

// ResolvePack resolves a pack reference to its loaded manifest and bundle
// directory (the error-carrying form of Pack; used by the jobs table).
func (m *Manager) ResolvePack(ref string) (*pack.Pack, string, error) {
	return m.pack(ref)
}

// pack resolves (and caches) a pack bundle for a reference. Identity is the
// pack.yaml `name`; bundle directories are storage locations only — the
// resolution order lives in internal/packs.Resolve (exact dir-name match
// userMCPServers loads the user-level MCP registry fresh on every call (so
// CRUD edits apply to the next run/turn without a restart). Empty map when
// no path is configured; a load failure degrades to empty with a log line —
// a broken registry never takes existing runs down (the offending file is
// fixed via the API or by hand, and the next load re-reads it).
func (m *Manager) userMCPServers() map[string]pack.MCPServerSpec {
	if m.opts.UserMCPPath == "" {
		return nil
	}
	servers, err := config.LoadUserMCPServers(m.opts.UserMCPPath)
	if err != nil {
		m.logf("loading user MCP registry %s: %v (continuing without user servers)", m.opts.UserMCPPath, err)
		return nil
	}
	if len(servers) == 0 {
		return nil
	}
	return servers
}

// first for back-compat, then the manifest-name scan).
func (m *Manager) pack(ref string) (*pack.Pack, string, error) {
	m.mu.Lock()
	if lp, ok := m.packs[ref]; ok {
		m.mu.Unlock()
		return lp.p, lp.dir, nil
	}
	m.mu.Unlock()

	p, dir, err := packs.Resolve(m.opts.PacksDir, ref)
	if err != nil {
		return nil, "", m.mapResolveErr(err)
	}
	m.mu.Lock()
	// Cache under the canonical manifest name AND the ref that resolved (a
	// dir-name ref keeps hitting its bundle without a rescan).
	m.packs[p.Name] = loadedPack{p: p, dir: dir}
	m.packs[ref] = loadedPack{p: p, dir: dir}
	m.mu.Unlock()
	return p, dir, nil
}

// mapResolveErr translates internal/packs errors into the manager's
// sentinel set (the server maps those to HTTP statuses).
func (m *Manager) mapResolveErr(err error) error {
	switch {
	case errors.Is(err, packs.ErrNotFound):
		return fmt.Errorf("%w: %v", ErrUnknownPack, err)
	case errors.Is(err, packs.ErrBadPack):
		return fmt.Errorf("%w: %v", ErrBadPack, err)
	case errors.Is(err, packs.ErrAmbiguous), errors.Is(err, packs.ErrBadRef):
		return fmt.Errorf("%w: %v", ErrBadPack, err)
	default:
		return err
	}
}

// Store opens (and caches) one pack's graph store. Close on Shutdown.
func (m *Manager) Store(packName string) (store.GraphStore, error) {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	if st, ok := m.stores[packName]; ok {
		m.mu.Unlock()
		return st, nil
	}
	m.mu.Unlock()

	var st store.GraphStore
	var err error
	if m.opts.OpenStore != nil {
		st, err = m.opts.OpenStore(packName)
	} else {
		// Default layout (internal/config's): <DataDir>/data/<pack>.db.
		path := filepath.Join(m.opts.DataDir, "data", packName+".db")
		if m.opts.DBPath != nil {
			path = m.opts.DBPath(packName)
		}
		p, _, perr := m.pack(packName)
		if perr != nil {
			return nil, perr
		}
		st, err = store.Open(context.Background(), path, p)
	}
	if err != nil {
		return nil, fmt.Errorf("manager: opening store for pack %s: %w", packName, err)
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		st.Close()
		return nil, ErrClosed
	}
	// Another goroutine may have opened it while we were below.
	if prev, ok := m.stores[packName]; ok {
		m.mu.Unlock()
		st.Close()
		return prev, nil
	}
	m.stores[packName] = st
	m.mu.Unlock()
	return st, nil
}

// Provider returns the shared LLM backend (built once, lazily).
func (m *Manager) Provider() (llm.Provider, error) {
	m.providerOnce.Do(func() {
		if m.opts.NewProvider != nil {
			m.provider, m.providerErr = m.opts.NewProvider()
			return
		}
		m.provider, m.providerErr = engine.ProviderFromEnv(m.opts.Model)
	})
	return m.provider, m.providerErr
}

// resumeOnBoot reports the resolved ResumeOnBoot option: ON unless the
// deployment explicitly opted out (the default is the survivability claim —
// an interrupted campaign resumes on boot).
func (m *Manager) resumeOnBoot() bool {
	return m.opts.ResumeOnBoot == nil || *m.opts.ResumeOnBoot
}

// reconcile reconciles boot state and rebuilds the task→pack index. Packs are
// registered under their canonical manifest name (plus their directory name
// as a resolution alias); stores and task rows key off the canonical name.
//
// Tasks persisted as `running` with no live goroutine (i.e. every such task —
// nothing is live at boot) are orphans of a previous process. With
// ResumeOnBoot ON (the default) the orphan's mid-flight intents are CASed
// back to `open` (re-claimable; transcript resume picks up where they died)
// and the campaign is re-launched — see bootRecover. With it OFF the orphan
// is swept to `stopped` with a journalled sweep row, so a crashed process
// never leaves phantom in-flight work; the campaign then resumes only when
// explicitly asked.
func (m *Manager) reconcile() {
	ctx := context.Background()
	for _, dir := range m.listPackDirs() {
		dirName := filepath.Base(dir)
		p, err := pack.Load(dir)
		if err != nil {
			m.logf("reconcile: pack %s failed to load: %v", dirName, err)
			continue
		}
		name := p.Name // canonical identity
		m.mu.Lock()
		if prev, dup := m.packs[name]; dup && prev.dir != dir {
			m.logf("reconcile: pack name %q is declared by both %s and %s — keeping the first", name, prev.dir, dir)
			m.packs[dirName] = loadedPack{p: p, dir: dir}
			m.mu.Unlock()
			continue
		}
		m.packs[name] = loadedPack{p: p, dir: dir}
		m.packs[dirName] = loadedPack{p: p, dir: dir}
		m.mu.Unlock()
		st, err := m.Store(name)
		if err != nil {
			m.logf("reconcile: opening store for pack %s: %v", name, err)
			continue
		}
		tasks, err := st.ListTasks(ctx, "", 0)
		if err != nil {
			m.logf("reconcile: listing tasks for pack %s: %v", name, err)
			continue
		}
		for _, t := range tasks {
			m.mu.Lock()
			m.taskPack[t.ID] = name
			m.mu.Unlock()
			if t.Status != "running" {
				continue
			}
			// Nothing is live at boot: any `running` row is an orphan.
			if !m.resumeOnBoot() {
				m.sweepOrphan(ctx, st, t.ID, "task marked stopped at boot: no live run survived the previous process")
				continue
			}
			m.bootRecover(ctx, st, p, dir, name, t.ID)
		}
	}
}

// sweepOrphan marks one orphaned `running` task stopped with a journalled
// sweep row (the inspect-first boot semantics; also the fallback when a boot
// recovery cannot launch).
func (m *Manager) sweepOrphan(ctx context.Context, st store.GraphStore, taskID int64, summary string) {
	if err := st.SetTaskStatus(ctx, taskID, "stopped"); err != nil {
		m.logf("reconcile: task %d → stopped: %v", taskID, err)
		return
	}
	if id, err := st.AppendActivity(ctx, taskID, 0, "engine", "sweep", "", summary, ""); err != nil {
		m.logf("reconcile: sweep row for task %d: %v", taskID, err)
	} else {
		m.emit(loop.Event{
			ID: id, TaskID: taskID, TS: time.Now(),
			Kind: loop.EventSweep, Worker: "engine", Summary: summary,
		})
	}
	m.logf("reconcile: orphaned running task %d swept to stopped", taskID)
}

// bootRecover resumes one interrupted campaign at boot: intents stuck
// `running` with no owner process are CASed back to `open` (each with a
// journal row), and — when the graph still carries work (an open goal or any
// active intent) — a fresh engine run is launched over the task. A task with
// nothing left to continue sweeps to stopped instead (auto-resume resumes
// campaigns, it does not spin on finished graphs).
func (m *Manager) bootRecover(ctx context.Context, st store.GraphStore, p *pack.Pack, packDir, packName string, taskID int64) {
	// Re-claim the intents the dead process left mid-flight: running→open.
	// CAS (not a blind write) so a concurrent lander — impossible at boot,
	// but cheap to be correct about — wins over us. The transcript resume is
	// what makes this lossless: the re-claiming worker continues the intent's
	// conversation where the old process died.
	intents, err := st.ListByKind(ctx, taskID, "intent", 1000)
	if err != nil {
		m.logf("boot recovery: task %d: listing intents: %v", taskID, err)
		return
	}
	inFlight := 0
	for _, in := range intents {
		if in.State != "running" {
			continue
		}
		ok, err := st.CompareAndSetIntentState(ctx, taskID, in.ID, "running", "open")
		if err != nil {
			m.logf("boot recovery: intent #%d running→open: %v", in.ID, err)
			continue
		}
		if !ok {
			continue
		}
		inFlight++
		summary := fmt.Sprintf("intent #%d running→open at boot recovery: re-claimed after process restart", in.ID)
		if id, err := st.AppendActivity(ctx, taskID, in.ID, "engine", "sweep", "", summary, ""); err != nil {
			m.logf("boot recovery: sweep row for intent #%d: %v", in.ID, err)
		} else {
			m.emit(loop.Event{
				ID: id, TaskID: taskID, TS: time.Now(),
				Kind: loop.EventSweep, Worker: "engine", NodeID: in.ID, Summary: summary,
			})
		}
	}
	// Resume worthiness: the claim is "an interrupted campaign resumes" — a
	// graph with neither an open goal nor active intent has no campaign left.
	openGoal, err := st.HasOpenGoal(ctx, taskID)
	if err != nil {
		m.logf("boot recovery: task %d: HasOpenGoal: %v", taskID, err)
		return
	}
	active, err := st.HasActiveIntent(ctx, taskID)
	if err != nil {
		m.logf("boot recovery: task %d: HasActiveIntent: %v", taskID, err)
		return
	}
	if !openGoal && !active {
		m.logf("boot recovery: task %d has no open goal and no active intent; sweeping to stopped", taskID)
		m.sweepOrphan(ctx, st, taskID, "task marked stopped at boot recovery: nothing left to resume (no open goal, no active intent)")
		return
	}
	summary := fmt.Sprintf("campaign resumed after restart (boot recovery): %d intents were in flight", inFlight)
	if id, err := st.AppendActivity(ctx, taskID, 0, "engine", "result", "", summary, ""); err != nil {
		m.logf("boot recovery: journal row for task %d: %v", taskID, err)
	} else {
		m.emit(loop.Event{
			ID: id, TaskID: taskID, TS: time.Now(),
			Kind: loop.EventResult, Worker: "engine", Summary: summary,
		})
	}
	if err := m.launchBootRun(ctx, p, packDir, packName, st, taskID); err != nil {
		m.logf("boot recovery: task %d relaunch failed: %v", taskID, err)
		// No phantom `running` rows: a task whose relaunch failed (capacity,
		// shut down, bad provider) lands in the inspect-first state with the
		// failure journalled — resumable by hand or at the next boot.
		m.sweepOrphan(ctx, st, taskID, fmt.Sprintf("task marked stopped at boot recovery: relaunch failed: %v", err))
	}
}

// launchBootRun launches one engine run over a boot-recovered task (the
// resumeTask launch path minus the settled-status guard — the task's
// persisted `running` row IS the interrupted-campaign marker this launch
// consumes).
func (m *Manager) launchBootRun(ctx context.Context, p *pack.Pack, packDir, packName string, st store.GraphStore, taskID int64) error {
	prov, err := m.Provider()
	if err != nil {
		return fmt.Errorf("manager: building LLM provider: %w", err)
	}
	g, err := guard.New(p.Guard)
	if err != nil {
		return fmt.Errorf("manager: compiling guard for pack %s: %w", packName, err)
	}
	return m.launchRun(engineLaunch{
		pack: p, packDir: packDir, packName: packName, store: st, guard: g, provider: prov,
		taskID: taskID, workDir: m.opts.WorkDir, workers: m.runtimeWorkers,
		startedBy: "boot recovery: interrupted campaign resumed",
	})
}

// StartTask creates a task (store.CreateTask), builds the engine Config per
// A1's notes, and spawns loop.Run in a tracked goroutine. Returns
// ErrAtCapacity when the concurrency cap is busy, ErrUnknownPack/ErrBadPack
// for a bad pack. packRef may be the pack.yaml `name` (canonical, what the
// UI sends) or a bundle directory name (back-compat); the task is recorded
// under the canonical name either way.
//
// workers is the runtime worker-count override (the server passes the stored
// settings value on every call, so a change applies to tasks started
// afterwards): 0 = follow the pack's tuning.workers (zero → the engine
// default), >0 overrides it. The effective pool size is kept on the Run
// (Run.Workers) for observability.
func (m *Manager) StartTask(packRef, goal, description, workDir string, workers int) (int64, error) {
	p, dir, err := m.pack(packRef)
	if err != nil {
		return 0, err
	}
	packName := p.Name // canonical identity
	st, err := m.Store(packName)
	if err != nil {
		return 0, err
	}
	prov, err := m.Provider()
	if err != nil {
		return 0, fmt.Errorf("manager: building LLM provider: %w", err)
	}
	g, err := guard.New(p.Guard)
	if err != nil {
		return 0, fmt.Errorf("manager: compiling guard for pack %s: %w", packName, err)
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return 0, ErrClosed
	}
	if len(m.runs) >= m.opts.Concurrency {
		m.mu.Unlock()
		return 0, ErrAtCapacity
	}
	// Remember the runtime workers override: resumeTask re-reads it per
	// resume (the same per-launch read StartTask performs here).
	m.runtimeWorkers = workers
	m.mu.Unlock()

	task, err := st.CreateTask(context.Background(), packName, goal, description)
	if err != nil {
		return 0, fmt.Errorf("manager: creating task: %w", err)
	}
	// Main-channel seed: the task goal IS the user's opening message on the
	// main chat channel — without this row the channel renders empty until
	// the user actually chats. No Event emit: SSE replay covers the row.
	if _, err := st.AppendActivity(context.Background(), task.ID, 0, "main", "user", "", goal, description); err != nil {
		m.logf("manager: seeding main-channel goal message for task %d: %v", task.ID, err)
	}
	if workDir == "" {
		workDir = m.opts.WorkDir
	}

	if err := m.launchRun(engineLaunch{
		pack: p, packDir: dir, packName: packName, store: st, guard: g, provider: prov,
		taskID: task.ID, workDir: workDir, workers: workers,
		startedBy: "StartTask",
	}); err != nil {
		return 0, err
	}

	m.logf("task %d started (pack %s, goal %q)", task.ID, packName, goal)
	return task.ID, nil
}

// engineLaunch carries everything one engine launch needs over an existing
// task — the shared input of StartTask and resumeTask.
type engineLaunch struct {
	pack     *pack.Pack
	packDir  string
	packName string
	store    store.GraphStore
	guard    *guard.Evaluator
	provider llm.Provider
	taskID   int64
	// workDir is the agents' working directory (StartTask's override or the
	// manager default; resumeTask replays the remembered one).
	workDir string
	// workers is the runtime worker-count override; 0 = follow the pack's
	// tuning.workers.
	workers   int
	startedBy string // log/observability note: who launched the run
}

// launchRun spawns one engine goroutine over an existing task — the shared
// tail of StartTask and resumeTask. Worker-pool sizing from the pack tuning
// plus the runtime override, a fresh Control handle + planner hint channel +
// transcript store per launch, run-map bookkeeping under the manager lock
// (re-checked: never two live runs for one task), and the settle goroutine
// (canceled-status correction, settle journal row, result retention).
func (m *Manager) launchRun(l engineLaunch) error {
	// Role routing (worker model override): when the pack (roles[].model) or
	// the environment (ARTEX_WORKER_MODEL) names a worker model that differs
	// from the host model, wrap the shared provider in loop.RoleRouter —
	// worker-role calls dispatch to the worker model's provider, everything
	// else stays on the base. loop.Run mirrors the same resolution for usage
	// attribution (rows name the model that actually served the call).
	prov := l.provider
	if wm := loop.WorkerModel(l.pack); wm != "" && wm != m.opts.Model {
		factory := m.opts.ProviderForModel
		if factory == nil {
			factory = engine.ProviderFromEnv
		}
		prov = loop.NewRoleRouter(prov, wm, factory)
		m.logf("role routing: worker model %s (pack/env override)", wm)
	}

	// Worker pool: the live settings read wins (fresh per launch, survives
	// server restarts), then the explicit per-call override, then the pack's
	// tuning (the loop falls back to its own default when zero).
	tuning := l.pack.Tuning
	override := 0
	if m.opts.Workers != nil {
		override = m.opts.Workers()
	}
	if override <= 0 {
		override = l.workers
	}
	if override > 0 {
		tuning.Workers = override
	}
	pool := tuning.Workers
	if pool <= 0 {
		pool = loop.DefaultWorkers
	}

	// Supervision + transcripts (S3): a Control handle bound by loop.Run for
	// the run's lifetime (intents API, main-chat steer_work), the planner
	// hint channel (the "planner" chat channel), and the per-pack JSONL
	// transcript store keyed by the deterministic per-intent session id
	// (paused intents resume their conversation; removed with the task).
	// Fresh per launch: a resumed run must not inherit the settled run's
	// half-drained hint channel or its unbound Control.
	ctl := &loop.Control{}
	hints := make(chan engine.HintEvent, hintChannelSize)
	transcripts := transcript.NewStore(filepath.Join(m.opts.DataDir, "transcripts", l.packName))

	ctx, cancel := context.WithCancelCause(context.Background())
	run := &Run{
		TaskID: l.taskID, Pack: l.packName, Cancel: cancel,
		done: make(chan struct{}),
		ctl:  ctl, hints: hints, workers: pool,
	}
	cfg := loop.Config{
		Pack:     l.pack,
		PackDir:  l.packDir,
		Store:    l.store,
		TaskID:   l.taskID,
		Provider: prov,
		WorkDir:  l.workDir,
		Model:    m.opts.Model,
		// Pack engine constants (heartbeat, planner wake policy, worker
		// count, …): the loop resolves zero/empty values to its defaults,
		// so this only ever tightens what the pack declares.
		Tuning: tuning,
		// SettleGrace 0 = the engine default; servers may shorten it later.
		SettleGrace: 0,
		// Planner round budget: the host's override when set (long-horizon
		// campaigns; 0 = the loop's own default of 25).
		MaxRounds: m.opts.MaxRounds,
		// Free-text goals seed the origin goal so the run can settle as
		// goal_met instead of a goalless stop that verifies nothing. On a
		// resumed task the graph already carries goals, so the seed is a
		// no-op there (the loop seeds only when no goal node exists).
		SeedOriginGoal: true,
		Events:         m.emit,
		Guard:          l.guard,
		AskPolicy:      loop.AskQueue,
		Approvals:      loop.StoreApprovalSink{Store: l.store},
		Logf:           m.logf,
		// User-level MCP registry (fresh read per run): merged under the
		// pack's mcp.json in the run's MCP pool (pack wins on conflicts).
		UserMCPServers: m.userMCPServers(),
		// Worker supervision (S3): per-intent pause/resume/steer/kill and
		// detached chat-message runs; the planner's hint channel; per-intent
		// transcripts for pause→resume/chat continuation.
		Control:     ctl,
		Hints:       hints,
		Transcripts: transcripts,
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ErrClosed
	}
	// Final guard under the lock: a resumed task must never end up with two
	// live engine goroutines (the auto-resume path races user actions); the
	// concurrency cap applies to resumes exactly like StartTask.
	if _, live := m.runs[l.taskID]; live {
		m.mu.Unlock()
		return fmt.Errorf("%w: task %d already has a live run", ErrTaskRunning, l.taskID)
	}
	if len(m.runs) >= m.opts.Concurrency {
		m.mu.Unlock()
		return ErrAtCapacity
	}
	m.runs[l.taskID] = run
	m.taskPack[l.taskID] = l.packName
	m.workDirs[l.taskID] = l.workDir
	m.mu.Unlock()

	go func() {
		res, rerr := loop.Run(ctx, cfg)

		qctx := context.WithoutCancel(context.Background())
		// A named user/shutdown cancel maps to reason "stopped" whose engine
		// status is "done" (the engine's taxonomy conflates them); the
		// manager corrects the persisted status to `stopped` so a canceled
		// task never reads as successfully complete.
		if run.canceled.Load() && rerr == nil {
			if err := l.store.SetTaskStatus(qctx, l.taskID, "stopped"); err != nil {
				m.logf("task %d: correcting canceled status to stopped: %v", l.taskID, err)
			}
		}
		// Journal the settle line: the engine logs it but writes no terminal
		// activity row, and the SSE transcript should end with one.
		reason := string(res.Reason)
		if rerr != nil {
			reason += " (" + rerr.Error() + ")"
		}
		summary := fmt.Sprintf("task settled: reason=%s in %s", reason, res.Duration.Truncate(time.Millisecond))
		if id, err := l.store.AppendActivity(qctx, l.taskID, 0, "engine", "result", "", summary, ""); err == nil {
			m.emit(loop.Event{
				ID: id, TaskID: l.taskID, TS: time.Now(),
				Kind: loop.EventResult, Worker: "engine", Summary: summary,
			})
		}

		m.mu.Lock()
		delete(m.runs, l.taskID)
		// Retain the settled result past the run's lifetime: GET
		// /api/tasks/:id must keep reporting it after the run entry is
		// forgotten (survives until the task is deleted; a result settled by
		// a PREVIOUS process is unrecoverable — see SettledResult).
		m.results[l.taskID] = settledResult{res: res, err: rerr}
		m.mu.Unlock()
		run.result, run.err = res, rerr
		close(run.done)
	}()

	m.logf("task %d started (%s; pack %s, %d workers)", l.taskID, l.startedBy, l.packName, pool)
	return nil
}

// CancelTask cancels a live run with a named cause ("canceled by user") and
// reports whether a live run was found.
func (m *Manager) CancelTask(taskID int64) (bool, error) {
	m.mu.Lock()
	run, ok := m.runs[taskID]
	m.mu.Unlock()
	if !ok {
		return false, ErrUnknownTask
	}
	run.canceled.Store(true)
	run.Cancel(errors.New("canceled by user"))
	return true, nil
}

// RunOf returns the live run for a task, or nil.
func (m *Manager) RunOf(taskID int64) *Run {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runs[taskID]
}

// SettledResult returns the EngineResult retained from the task's last run
// in THIS server process (ok=false when no run has settled here). Runs are
// forgotten from the live table on settle, but their result is retained so
// the task read keeps reporting it; boot reconciliation cannot recover a
// result settled by a previous process — that history lives only in the
// graph and the activity ledger. Retention ends with DeleteTask.
func (m *Manager) SettledResult(taskID int64) (engine.EngineResult, error, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sr, ok := m.results[taskID]
	return sr.res, sr.err, ok
}

// TaskStatus returns the persisted task and whether a run is live.
func (m *Manager) TaskStatus(taskID int64) (engine.Task, bool, error) {
	packName, err := m.packOf(taskID)
	if err != nil {
		return engine.Task{}, false, err
	}
	st, err := m.Store(packName)
	if err != nil {
		return engine.Task{}, false, err
	}
	t, err := st.GetTask(context.Background(), taskID)
	if err != nil {
		return engine.Task{}, false, fmt.Errorf("%w: %d", ErrUnknownTask, taskID)
	}
	m.mu.Lock()
	_, live := m.runs[taskID]
	m.mu.Unlock()
	return t, live, nil
}

// packOf resolves the owning pack of a task (live registry first, then the
// boot-time index).
func (m *Manager) packOf(taskID int64) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if run, ok := m.runs[taskID]; ok {
		return run.Pack, nil
	}
	if name, ok := m.taskPack[taskID]; ok {
		return name, nil
	}
	return "", fmt.Errorf("%w: %d", ErrUnknownTask, taskID)
}

// StoreForTask resolves the graph store of a task's owning pack.
func (m *Manager) StoreForTask(taskID int64) (store.GraphStore, error) {
	name, err := m.packOf(taskID)
	if err != nil {
		return nil, err
	}
	return m.Store(name)
}

// Tasks lists tasks across every pack store, newest-first (id DESC),
// optionally filtered by status and capped at limit (<=0 = no limit).
func (m *Manager) Tasks(status string, limit int) ([]engine.Task, error) {
	ctx := context.Background()
	var out []engine.Task
	m.mu.Lock()
	packNames := make([]string, 0, len(m.stores))
	for name := range m.stores {
		packNames = append(packNames, name)
	}
	m.mu.Unlock()

	for _, name := range packNames {
		st, err := m.Store(name)
		if err != nil {
			return nil, err
		}
		ts, err := st.ListTasks(ctx, status, 0)
		if err != nil {
			return nil, fmt.Errorf("manager: listing tasks for pack %s: %w", name, err)
		}
		out = append(out, ts...)
	}
	// Merged newest-first with a TOTAL comparator: task ids restart at 1
	// per pack, so id alone ties across packs — and packNames comes from a
	// Go map whose iteration order is randomized per call, which made the
	// whole list reshuffle on every refresh (user-reported). Order:
	// created_at desc, then pack name asc, then id desc — deterministic.
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.After(b.CreatedAt)
		}
		if a.Pack != b.Pack {
			return a.Pack < b.Pack
		}
		return a.ID > b.ID
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// DeleteTask removes a task and everything hanging off it. Refused while a
// run is live (ErrTaskRunning).
func (m *Manager) DeleteTask(taskID int64) error {
	m.mu.Lock()
	if _, live := m.runs[taskID]; live {
		m.mu.Unlock()
		return ErrTaskRunning
	}
	name, ok := m.taskPack[taskID]
	m.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %d", ErrUnknownTask, taskID)
	}
	st, err := m.Store(name)
	if err != nil {
		return err
	}
	if err := st.DeleteTask(context.Background(), taskID); err != nil {
		return err
	}
	m.removeTranscripts(name, taskID)
	m.mu.Lock()
	delete(m.taskPack, taskID)
	delete(m.workDirs, taskID)
	delete(m.results, taskID)
	m.mu.Unlock()
	return nil
}

// removeTranscripts deletes the task's per-intent transcript files
// (<DataDir>/transcripts/<pack>/exp<taskID>-*). File-by-file os.Remove (no
// recursive delete): sidechain DIRECTORIES that still hold files fail the
// remove and are logged, never fatal — deleting a task must succeed even if
// a transcript file is locked or a directory lingers.
func (m *Manager) removeTranscripts(packName string, taskID int64) {
	dir := filepath.Join(m.opts.DataDir, "transcripts", packName)
	matches, err := filepath.Glob(filepath.Join(dir, fmt.Sprintf("exp%d-*", taskID)))
	if err != nil {
		m.logf("task %d: globbing transcripts in %s: %v", taskID, dir, err)
		return
	}
	for _, path := range matches {
		if err := os.Remove(path); err != nil {
			m.logf("task %d: removing transcript %s: %v", taskID, path, err)
		}
	}
}

// Running returns the ids of tasks with live engine goroutines.
func (m *Manager) Running() []int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]int64, 0, len(m.runs))
	for id := range m.runs {
		out = append(out, id)
	}
	return out
}

// Subscribe registers a live event subscriber for one task (the SSE live
// tail; replay comes from store.TailActivity). buf <= 0 uses the default.
func (m *Manager) Subscribe(taskID int64, buf int) *Subscription {
	return m.subs.Subscribe(taskID, buf)
}

// emit is the loop.Config.Events sink (and the manager's own journal rows).
func (m *Manager) emit(ev loop.Event) { m.subs.emit(ev) }

// Shutdown cancels every live run (named cause → stopped) and waits, bounded
// by ctx, for them to settle before closing the pack stores.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	runs := make([]*Run, 0, len(m.runs))
	for _, r := range m.runs {
		runs = append(runs, r)
	}
	m.mu.Unlock()

	for _, r := range runs {
		r.canceled.Store(true)
		r.Cancel(errors.New("server shutting down"))
	}
	for _, r := range runs {
		select {
		case <-r.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}

	// In-flight conversation turns drain under the same bound (their rows are
	// journalled synchronously by the runners, so a timed-out drain loses only
	// the final reply row).
	if err := m.shutdownConversations(ctx); err != nil {
		return err
	}

	m.mu.Lock()
	stores := m.stores
	m.stores = map[string]store.GraphStore{}
	m.mu.Unlock()
	var firstErr error
	for _, st := range stores {
		if err := st.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}
