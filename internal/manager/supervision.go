// supervision.go: the manager's supervision surface over a live run's
// loop.Control handle (S3). The engine owns every state transition — pause
// settles the intent `paused`, resume CASes paused→open, SendMessage CASes
// paused→running and runs the intent detached — so these methods are thin
// task→run→control delegates that fail closed when no live run exists (the
// Control handle itself errors after Run returns, so a run settling between
// the lookup and the call still errors explicitly).
//
// The HTTP layer (internal/server/intents.go) maps ErrNotLive and engine
// control errors to 409; nothing here journals the human chat turn: the
// engine's detached run journals the user activity row itself (worker="user")
// BEFORE the run starts, so the ledger order is pause → user row → worker
// steps.
package manager

import (
	"context"
	"errors"
	"fmt"

	"github.com/artex-anything/artex-anything/engine"
)

// hintChannelSize bounds the planner hint channel (the "planner" chat
// channel). Overflow is refused by SendHint (an HTTP 503-ish backpressure
// signal), never dropped silently.
const hintChannelSize = 16

// ErrNotLive — a supervision request named a task with no live run
// (HTTP 409; the intent may exist on a settled task, but there is nothing to
// control without a run).
var ErrNotLive = errors.New("manager: task has no live run")

// liveRun returns the live run for a task, or ErrNotLive.
func (m *Manager) liveRun(taskID int64) (*Run, error) {
	m.mu.Lock()
	run, ok := m.runs[taskID]
	m.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("%w: %d", ErrNotLive, taskID)
	}
	return run, nil
}

// Steer queues a course-correction for a RUNNING intent (the main-chat
// steer_work path and the intents API). Errors when the intent has no live
// work.
func (m *Manager) Steer(taskID, intentID int64, message string) error {
	run, err := m.liveRun(taskID)
	if err != nil {
		return err
	}
	return run.ctl.SteerWork(intentID, message)
}

// Kill cancels a RUNNING intent's work; the intent settles `stopped`.
func (m *Manager) Kill(taskID, intentID int64) error {
	run, err := m.liveRun(taskID)
	if err != nil {
		return err
	}
	return run.ctl.KillWork(intentID)
}

// PauseIntent pauses a RUNNING intent (bounded wait until the worker has
// fully stopped writing and the `paused` state is durable).
func (m *Manager) PauseIntent(ctx context.Context, taskID, intentID int64) error {
	run, err := m.liveRun(taskID)
	if err != nil {
		return err
	}
	return run.ctl.PauseIntent(ctx, intentID)
}

// ResumeIntent returns a PAUSED intent to the frontier (paused→open; the
// pool re-claims it and, with transcripts configured, the worker resumes its
// prior conversation).
func (m *Manager) ResumeIntent(ctx context.Context, taskID, intentID int64) error {
	run, err := m.liveRun(taskID)
	if err != nil {
		return err
	}
	return run.ctl.ResumeIntent(ctx, intentID)
}

// RunningIntents lists the task's intents with live registered work (nil
// when the task has no live run).
func (m *Manager) RunningIntents(taskID int64) []int64 {
	run, err := m.liveRun(taskID)
	if err != nil {
		return nil
	}
	return run.ctl.RunningIntents()
}

// SendWorkerMessage delivers a human chat message into a PAUSED intent: the
// engine CASes paused→running, re-attributes the intent to "chat", journals
// the user activity row (worker="user") BEFORE the run starts, and resumes
// the intent's conversation in a dedicated goroutine OUTSIDE the worker pool.
// The engine validates the paused state internally and errors (mapped to 409
// by the server) when the intent is not paused.
func (m *Manager) SendWorkerMessage(ctx context.Context, taskID, intentID int64, requestID, message string) error {
	run, err := m.liveRun(taskID)
	if err != nil {
		return err
	}
	return run.ctl.SendMessage(ctx, intentID, requestID, message)
}

// SendHint delivers a human hint to the LIVE run's planner (the engine
// drains pending hints into the next planner wake as "HUMAN HINT" lines; a
// hint is itself a wake trigger). Refused when no run is live; refused with
// an error when the hint buffer is full (backpressure, not silent drop).
func (m *Manager) SendHint(taskID int64, text string) error {
	if text == "" {
		return errors.New("manager: empty hint")
	}
	run, err := m.liveRun(taskID)
	if err != nil {
		return err
	}
	select {
	case run.hints <- engine.HintEvent{Text: text}:
		return nil
	default:
		return fmt.Errorf("manager: hint buffer full (%d pending); retry shortly", hintChannelSize)
	}
}

// PlannerChat is the "planner" chat channel: the human turn is journalled on
// the planner transcript (worker="planner", kind="user", node 0 — the hint
// ledger mirrors the main channel's) and delivered to the planner as a hint.
// Requires a live run (ErrNotLive): a hint with no planner to wake is a
// conflict, not a silent no-op. The turn is journalled only after the
// liveness check, so a refused hint never leaves an orphan user row.
func (m *Manager) PlannerChat(taskID int64, text string) error {
	if _, err := m.liveRun(taskID); err != nil {
		return err
	}
	if _, err := m.journalRow(taskID, 0, "planner", "user", "", text, ""); err != nil {
		return fmt.Errorf("manager: journalling planner-channel turn: %w", err)
	}
	return m.SendHint(taskID, text)
}
