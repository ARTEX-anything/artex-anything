// resume.go: settled-task auto-resume (ARTEX parity). ARTEX's main agent
// injects intents into a done task and resumeTask() restarts the engine —
// the task flips back to running and the planner loop consumes the new
// goals/intents. Here the same contract is split in two:
//
//   - resumeTask revives one settled task (new planner loop, worker pool,
//     Control handle, hint channel). Guarded: the task must exist, must not
//     have a live run, must be in a settled status, and the concurrency cap
//     applies.
//   - maybeAutoResume runs at the end of a main-chat turn: when the turn
//     wrote goals/intents into the graph (set_goals / add_intent) AND the
//     task is settled, the engine is restarted for the task. A turn that
//     only chatted or steered never resumes anything.
package manager

import (
	"context"
	"fmt"
	"time"

	"github.com/artex-anything/artex-anything/engine/guard"
	"github.com/artex-anything/artex-anything/engine/loop"
)

// settledStatus reports whether a task status is terminal — the only status
// a resume may revive. open means never run (StartTask's job); running means
// a run is (or was) live.
func settledStatus(status string) bool {
	switch status {
	case "done", "stopped", "failed":
		return true
	}
	return false
}

// resumeTask restarts the engine for one SETTLED task: a fresh planner loop
// + worker pool + Control handle + hint channel over the same task id, in
// the same pack, working directory, and (re-read) runtime workers setting
// the task last launched with. The engine seeds nothing new — the planner
// picks the new goals/intents up from the graph on its seed round.
//
// Guards (mapped to 409 upstream): unknown task (ErrUnknownTask), live run
// (ErrTaskRunning), status not settled (ErrTaskRunning — includes open
// tasks, which have never run, and running tasks, which are live), capacity
// full (ErrAtCapacity), shut-down manager (ErrClosed).
func (m *Manager) resumeTask(taskID int64) error {
	packName, err := m.packOf(taskID)
	if err != nil {
		return err
	}
	p, dir, err := m.pack(packName)
	if err != nil {
		return err
	}
	st, err := m.Store(packName)
	if err != nil {
		return err
	}
	prov, err := m.Provider()
	if err != nil {
		return fmt.Errorf("manager: building LLM provider: %w", err)
	}
	g, err := guard.New(p.Guard)
	if err != nil {
		return fmt.Errorf("manager: compiling guard for pack %s: %w", packName, err)
	}
	task, err := st.GetTask(context.Background(), taskID)
	if err != nil {
		return fmt.Errorf("%w: %d", ErrUnknownTask, taskID)
	}
	if !settledStatus(task.Status) {
		return fmt.Errorf("%w: task %d is %q, not settled — nothing to resume", ErrTaskRunning, taskID, task.Status)
	}

	// Per-launch reads, identical to StartTask: the runtime workers override
	// (the server's stored settings value at the last StartTask) and the
	// working directory the task launched with.
	m.mu.Lock()
	workers := m.runtimeWorkers
	workDir := m.opts.WorkDir
	if wd, ok := m.workDirs[taskID]; ok && wd != "" {
		workDir = wd
	}
	m.mu.Unlock()

	// Journal the resume line before launch: the engine's Events sink only
	// exists once loop.Run starts emitting, so the row is written through
	// the store here and SSE replay covers it.
	summary := "task resumed: new goals/intents picked up from main chat"
	if id, err := st.AppendActivity(context.Background(), taskID, 0, "engine", "result", "", summary, ""); err != nil {
		m.logf("task %d: journalling resume row: %v", taskID, err)
	} else {
		m.emit(loop.Event{
			ID: id, TaskID: taskID, TS: time.Now(),
			Kind: loop.EventResult, Worker: "engine", Summary: summary,
		})
	}

	return m.launchRun(engineLaunch{
		pack: p, packDir: dir, packName: packName, store: st, guard: g, provider: prov,
		taskID: taskID, workDir: workDir, workers: workers,
		startedBy: "resume: new goals/intents from main chat",
	})
}

// chatResumeTools are the main-agent graph writes that constitute NEW work
// on a settled task — the auto-resume trigger. Anything else a chat turn
// does (answering, reading, steering a live run) never restarts the engine.
var chatResumeTools = map[string]bool{"set_goals": true, "add_intent": true}

// maybeAutoResume runs at the end of a main-chat turn (turnStartID is the
// activity id of the turn's user row; only rows beyond it count). When the
// turn journalled set_goals/add_intent tool_use rows AND the task is settled,
// the engine is restarted for the task. Failures are logged and journalled
// as an engine warning row so the user sees why nothing happened — never a
// panic, and never surfaced to the long-gone HTTP caller.
func (m *Manager) maybeAutoResume(taskID, turnStartID int64) {
	st, err := m.StoreForTask(taskID)
	if err != nil {
		m.logf("chat task %d: auto-resume check: %v", taskID, err)
		return
	}
	rows, err := st.TailActivity(context.Background(), taskID, turnStartID, 0)
	if err != nil {
		m.logf("chat task %d: auto-resume check: %v", taskID, err)
		return
	}
	wrote := false
	for _, r := range rows {
		if r.Worker == "main" && r.Kind == loop.EventToolUse && chatResumeTools[r.Tool] {
			wrote = true
			break
		}
	}
	if !wrote {
		return // the turn chatted or steered; not new work
	}
	// Live run (status running) → the writes are steering, not new work;
	// unreadable task → skip rather than guess.
	if t, err := st.GetTask(context.Background(), taskID); err != nil || !settledStatus(t.Status) {
		return
	}
	if err := m.resumeTask(taskID); err != nil {
		m.logf("chat task %d: auto-resume after graph writes: %v", taskID, err)
		if _, jerr := m.journalRow(taskID, 0, "engine", loop.EventWarning, "", fmt.Sprintf("auto-resume after chat failed: %v", err), ""); jerr != nil {
			m.logf("chat task %d: journalling auto-resume warning: %v", taskID, jerr)
		}
		return
	}
	m.logf("chat task %d: engine resumed after main-chat graph writes", taskID)
}
