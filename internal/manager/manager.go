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
	"sync"
	"sync/atomic"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/guard"
	"github.com/artex-anything/artex-anything/engine/loop"
	"github.com/artex-anything/artex-anything/engine/store"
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
	// ErrUnknownPack — the named pack is not under PacksDir (HTTP 404).
	ErrUnknownPack = errors.New("manager: unknown pack")
	// ErrUnknownTask — no task with this id in any pack store (HTTP 404).
	ErrUnknownTask = errors.New("manager: unknown task")
	// ErrTaskRunning — the task has a live engine goroutine (HTTP 409).
	ErrTaskRunning = errors.New("manager: task is running")
	// ErrBadPack — the pack directory exists but fails to load (HTTP 422/500).
	ErrBadPack = errors.New("manager: pack failed to load")
)

// Options configure the manager. Everything except PacksDir/DataDir has a
// workable zero value; NewProvider and OpenStore exist for tests (scripted
// provider; in-memory store) and default to the real engine backends.
type Options struct {
	// PacksDir is the pack bundle root: PacksDir/<name>/pack.yaml.
	PacksDir string
	// DataDir is the per-pack database root: DataDir/<pack>.db.
	DataDir string
	// Model is the model name recorded on usage rows (attribution only).
	Model string
	// Concurrency caps live engine runs; <=0 uses DefaultConcurrency.
	Concurrency int
	// WorkDir is the default agents' working directory for tasks that do
	// not carry their own (StartTask override).
	WorkDir string
	// NewProvider builds the shared LLM backend; nil → engine.ProviderFromEnv
	// (built lazily on first use, once). Injectable for tests.
	NewProvider func() (llm.Provider, error)
	// OpenStore opens (and generates the schema of) one pack's database;
	// nil → store.Open at DBPath(pack). Injectable for tests.
	OpenStore func(packName string) (store.GraphStore, error)
	// DBPath maps a pack name to its sqlite file; nil → DataDir/<pack>.db.
	DBPath func(packName string) string
	// Logf receives progress logs; nil discards.
	Logf func(format string, args ...any)
}

// Run is one live (or just-finished) engine run tracked by the manager.
type Run struct {
	TaskID   int64
	Pack     string
	Cancel   context.CancelCauseFunc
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
	taskPack map[int64]string // task id → pack name (rebuilds on boot)
	closed   bool

	subs *fanout

	providerOnce sync.Once
	provider     llm.Provider
	providerErr  error
}

type loadedPack struct {
	p   *pack.Pack
	dir string
}

// New builds a manager and reconciles boot state: tasks persisted as
// `running` with no live goroutine (i.e. every task — nothing is live at
// boot) are swept to `stopped` with a journalled sweep row, so a crashed
// process never leaves phantom in-flight work.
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
		taskPack: map[int64]string{},
		subs:     newFanout(),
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

// Pack returns the loaded pack manifest by name (ErrUnknownPack for a name
// with no directory, ErrBadPack when it fails to load).
func (m *Manager) Pack(name string) (*pack.Pack, error) {
	p, _, err := m.pack(name)
	return p, err
}

// PackDir returns the bundle directory of a pack.
func (m *Manager) PackDir(name string) string {
	_, dir, _ := m.pack(name)
	return dir
}

// pack opens (and caches) a pack bundle by name.
func (m *Manager) pack(name string) (*pack.Pack, string, error) {
	m.mu.Lock()
	if lp, ok := m.packs[name]; ok {
		m.mu.Unlock()
		return lp.p, lp.dir, nil
	}
	m.mu.Unlock()
	dir := filepath.Join(m.opts.PacksDir, name)
	if _, err := os.Stat(filepath.Join(dir, "pack.yaml")); err != nil {
		return nil, "", fmt.Errorf("%w: %s", ErrUnknownPack, name)
	}
	p, err := pack.Load(dir)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %s: %v", ErrBadPack, name, err)
	}
	m.mu.Lock()
	m.packs[name] = loadedPack{p: p, dir: dir}
	m.mu.Unlock()
	return p, dir, nil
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

// reconcile sweeps boot orphans and rebuilds the task→pack index.
func (m *Manager) reconcile() {
	ctx := context.Background()
	for _, dir := range m.listPackDirs() {
		name := filepath.Base(dir)
		p, err := pack.Load(dir)
		if err != nil {
			m.logf("reconcile: pack %s failed to load: %v", name, err)
			continue
		}
		m.mu.Lock()
		m.packs[name] = loadedPack{p: p, dir: dir}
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
			if err := st.SetTaskStatus(ctx, t.ID, "stopped"); err != nil {
				m.logf("reconcile: task %d → stopped: %v", t.ID, err)
				continue
			}
			summary := "task marked stopped at boot: no live run survived the previous process"
			if id, err := st.AppendActivity(ctx, t.ID, 0, "engine", "sweep", "", summary, ""); err != nil {
				m.logf("reconcile: sweep row for task %d: %v", t.ID, err)
			} else {
				m.emit(loop.Event{
					ID: id, TaskID: t.ID, TS: time.Now(),
					Kind: loop.EventSweep, Worker: "engine", Summary: summary,
				})
			}
			m.logf("reconcile: orphaned running task %d (pack %s) swept to stopped", t.ID, name)
		}
	}
}

// StartTask creates a task (store.CreateTask), builds the engine Config per
// A1's notes, and spawns loop.Run in a tracked goroutine. Returns
// ErrAtCapacity when the concurrency cap is busy, ErrUnknownPack/ErrBadPack
// for a bad pack.
func (m *Manager) StartTask(packName, goal, description, workDir string) (int64, error) {
	p, dir, err := m.pack(packName)
	if err != nil {
		return 0, err
	}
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
	m.mu.Unlock()

	task, err := st.CreateTask(context.Background(), packName, goal, description)
	if err != nil {
		return 0, fmt.Errorf("manager: creating task: %w", err)
	}
	if workDir == "" {
		workDir = m.opts.WorkDir
	}

	ctx, cancel := context.WithCancelCause(context.Background())
	run := &Run{TaskID: task.ID, Pack: packName, Cancel: cancel, done: make(chan struct{})}
	cfg := loop.Config{
		Pack:     p,
		PackDir:  dir,
		Store:    st,
		TaskID:   task.ID,
		Provider: prov,
		WorkDir:  workDir,
		Model:    m.opts.Model,
		// SettleGrace 0 = the engine default; servers may shorten it later.
		SettleGrace: 0,
		// Free-text goals seed the origin goal so the run can settle as
		// goal_met instead of a goalless stop that verifies nothing.
		SeedOriginGoal: true,
		Events:         m.emit,
		Guard:          g,
		AskPolicy:      loop.AskQueue,
		Approvals:      loop.StoreApprovalSink{Store: st},
		Logf:           m.logf,
	}

	m.mu.Lock()
	m.runs[task.ID] = run
	m.taskPack[task.ID] = packName
	m.mu.Unlock()

	go func() {
		res, rerr := loop.Run(ctx, cfg)

		qctx := context.WithoutCancel(context.Background())
		// A named user/shutdown cancel maps to reason "stopped" whose engine
		// status is "done" (the engine's taxonomy conflates them); the
		// manager corrects the persisted status to `stopped` so a canceled
		// task never reads as successfully complete.
		if run.canceled.Load() && rerr == nil {
			if err := st.SetTaskStatus(qctx, task.ID, "stopped"); err != nil {
				m.logf("task %d: correcting canceled status to stopped: %v", task.ID, err)
			}
		}
		// Journal the settle line: the engine logs it but writes no terminal
		// activity row, and the SSE transcript should end with one.
		reason := string(res.Reason)
		if rerr != nil {
			reason += " (" + rerr.Error() + ")"
		}
		summary := fmt.Sprintf("task settled: reason=%s in %s", reason, res.Duration.Truncate(time.Millisecond))
		if id, err := st.AppendActivity(qctx, task.ID, 0, "engine", "result", "", summary, ""); err == nil {
			m.emit(loop.Event{
				ID: id, TaskID: task.ID, TS: time.Now(),
				Kind: loop.EventResult, Worker: "engine", Summary: summary,
			})
		}

		m.mu.Lock()
		delete(m.runs, task.ID)
		m.mu.Unlock()
		run.result, run.err = res, rerr
		close(run.done)
	}()

	m.logf("task %d started (pack %s, goal %q)", task.ID, packName, goal)
	return task.ID, nil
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
	// Merged newest-first (each store's list is already id DESC; sort the
	// concatenation so cross-pack interleave is correct).
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].ID > out[j-1].ID; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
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
	m.mu.Lock()
	delete(m.taskPack, taskID)
	m.mu.Unlock()
	return nil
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
