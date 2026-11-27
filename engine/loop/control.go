// control.go: per-intent worker supervision.
// Ported from ARTEX server/engine.go:389-633 (AGPL-3.0); adapted: methods live on
// the loop's unexported `state` behind an exported Control handle, pause
// settles to the store's `paused` state instead of ARTEX's work-pause
// barrier, the bounded control wait reuses our SettleGrace scale, and the
// detached chat-message run roots its goroutine at the run context.
//
// Model: each runIntent registers a workExecution (cancel + done channel)
// under the intent id for its whole execution and detaches on return. The
// supervision entry points cancel the work context under a NAMED cause;
// runIntent classifies context.Cause(workCtx) before its normal terminal
// mapping and settles the intent accordingly (killed→stopped, paused→paused).
// Steering never cancels: messages queue in steerBox and are drained at the
// next PreToolUse boundary (see steer.go) — the SDK has no mid-stream
// injection, so the pending tool call is blocked with the drained message
// handed back to the model.
package loop

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// workExecution is the live control handle for one intent's run.
type workExecution struct {
	cancel context.CancelCauseFunc
	// action reserves an in-flight pause/cancel so two concurrent control
	// calls cannot both wait on the same completion; "" = unreserved.
	action string
	// done receives the control outcome once the worker has fully stopped
	// writing (buffered size 1: a caller that timed out must not block the
	// worker's deferred complete).
	done chan error
}

// errWorkControlConflict marks a supervision request that collides with a
// concurrent one on the same intent, or finds no live work to control.
var errWorkControlConflict = errors.New("loop: work control conflict")

// registerWork records the cancel for the work currently running intentID.
func (s *state) registerWork(intentID int64, cancel context.CancelCauseFunc) {
	s.workMu.Lock()
	s.work[intentID] = &workExecution{cancel: cancel, done: make(chan error, 1)}
	s.workMu.Unlock()
}

// detachWork removes the live control handle once runIntent has returned.
// complete must be called after the final intent state write so a waiting
// pause/cancel caller can only observe the run after its outcome is durable.
// Any undelivered steering for the finished work is dropped: steering a
// dead intent must error, not linger.
func (s *state) detachWork(intentID int64) (action string, complete func(error)) {
	s.workMu.Lock()
	run := s.work[intentID]
	if run != nil {
		delete(s.work, intentID)
		action = run.action
		run.cancel(AbortWorkFinished) // release resources (no-op if already cancelled)
	}
	s.workMu.Unlock()
	s.steerMu.Lock()
	delete(s.steerBox, intentID)
	s.steerMu.Unlock()
	if run == nil {
		return action, func(error) {}
	}
	return action, func(err error) { run.done <- err }
}

// SteerWork queues a mid-run course-correction for the work running intentID
// (the planner's steer_work tool). The worker delivers it before its next
// tool call and re-plans — no kill. Errors if no work is currently running
// that intent.
func (s *state) SteerWork(intentID int64, msg string) error {
	if msg == "" {
		return errors.New("loop: steer message must not be empty")
	}
	s.workMu.Lock()
	running := s.work[intentID] != nil
	s.workMu.Unlock()
	if !running {
		return fmt.Errorf("%w: intent %d has no running work (finished, or never claimed)", errWorkControlConflict, intentID)
	}
	s.steerMu.Lock()
	s.steerBox[intentID] = append(s.steerBox[intentID], msg)
	s.steerMu.Unlock()
	return nil
}

// drainSteer pops the oldest queued steering message for intentID (FIFO), if
// any.
func (s *state) drainSteer(intentID int64) (string, bool) {
	s.steerMu.Lock()
	defer s.steerMu.Unlock()
	q := s.steerBox[intentID]
	if len(q) == 0 {
		return "", false
	}
	msg := q[0]
	if len(q) == 1 {
		delete(s.steerBox, intentID)
	} else {
		s.steerBox[intentID] = q[1:]
	}
	return msg, true
}

// KillWork cancels the in-flight work running intentID (planner's kill_work
// tool). The worker's session honors ctx cancellation and aborts promptly;
// runIntent then settles the intent `stopped` under the named cause and
// emits the DoneEvent. Does not wait — the settle is asynchronous.
func (s *state) KillWork(intentID int64) error {
	s.workMu.Lock()
	run := s.work[intentID]
	s.workMu.Unlock()
	if run == nil {
		return fmt.Errorf("%w: intent %d has no running work (finished, or never claimed)", errWorkControlConflict, intentID)
	}
	run.cancel(AbortKilledByPlanner)
	return nil
}

// PauseIntent requests a user-visible pause and waits until the worker has
// fully stopped writing (bounded by the run's settle grace — the same
// window complete() gives cancelled workers to land, so pause latency never
// exceeds the engine's own settle scale). runIntent commits the `paused`
// state itself before signalling done.
func (s *state) PauseIntent(ctx context.Context, intentID int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.workMu.Lock()
	run := s.work[intentID]
	if run == nil {
		s.workMu.Unlock()
		return fmt.Errorf("%w: intent %d has no running work (finished, or never claimed)", errWorkControlConflict, intentID)
	}
	if run.action != "" {
		s.workMu.Unlock()
		return fmt.Errorf("%w: intent %d already has a %s in flight", errWorkControlConflict, intentID, run.action)
	}
	run.action = "pause"
	done := run.done
	run.cancel(AbortPausedByUser)
	s.workMu.Unlock()

	timer := time.NewTimer(s.grace)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		s.releaseWorkControl(intentID, run, "pause")
		return fmt.Errorf("waiting for intent %d pause to settle: %w", intentID, ctx.Err())
	case <-timer.C:
		s.releaseWorkControl(intentID, run, "pause")
		return fmt.Errorf("waiting for intent %d pause to settle: %w", intentID, context.DeadlineExceeded)
	}
}

// releaseWorkControl drops only this caller's reservation after its wait was
// abandoned. The work context stays cancelled: runIntent recognizes the
// named cause and still settles the intent into the recoverable `paused`
// state even though the caller is gone.
func (s *state) releaseWorkControl(intentID int64, run *workExecution, action string) {
	s.workMu.Lock()
	if current := s.work[intentID]; current == run && current.action == action {
		current.action = ""
	}
	s.workMu.Unlock()
}

// ResumeIntent returns a paused intent to the frontier (paused→open): the
// pool re-claims it, and with transcripts configured the worker resumes the
// prior session from its deterministic per-intent transcript (worker.go).
func (s *state) ResumeIntent(ctx context.Context, taskID, intentID int64) error {
	ok, err := s.store.CompareAndSetIntentState(ctx, taskID, intentID, "paused", "open")
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("loop: intent %d is not paused (resume refused)", intentID)
	}
	return nil
}

// RunningIntents snapshots the intent ids with live registered work.
func (s *state) RunningIntents() []int64 {
	s.workMu.Lock()
	defer s.workMu.Unlock()
	out := make([]int64, 0, len(s.work))
	for id := range s.work {
		out = append(out, id)
	}
	return out
}

// sweepPausedIntents CASes every intent still in state `paused` to
// `stopped`, journalling each sweep like sweepRunningIntents. Called from
// complete after the run has settled: a paused intent on a settled task can
// never be resumed (the pool is gone, the run's context is cancelled), and
// leaving it `paused` would keep HasActiveIntent true forever — the trail
// would show live, unresumable work. CAS so an intent a concurrent resume
// lands in the settle window is left untouched (resume then re-claims into
// the grace window like any open intent; the sweep only wins on intents
// nothing reclaimed).
func (s *state) sweepPausedIntents() {
	qctx := context.WithoutCancel(context.Background()) // outlives the cancelled run context
	intents, err := s.store.ListByKind(qctx, s.cfg.TaskID, "intent", 1000)
	if err != nil {
		s.logf("sweep: listing intents: %v", err)
		return
	}
	for _, in := range intents {
		if in.State != "paused" {
			continue
		}
		ok, err := s.store.CompareAndSetIntentState(qctx, s.cfg.TaskID, in.ID, "paused", "stopped")
		if err != nil {
			s.logf("sweep: intent #%d paused→stopped: %v", in.ID, err)
			continue
		}
		if !ok {
			continue // a concurrent resume landed it during the settle window
		}
		s.logf("sweep: intent #%d (%s) paused→stopped: task settled while paused; no longer resumable", in.ID, nodeSummary(in))
		sweepSummary := fmt.Sprintf("intent #%d swept paused→stopped at task settle", in.ID)
		if id, err := s.store.AppendActivity(qctx, s.cfg.TaskID, in.ID, "engine", "sweep", "", sweepSummary, ""); err != nil {
			s.logf("sweep: activity for intent #%d: %v", in.ID, err)
		} else {
			s.emit(Event{
				ID: id, TaskID: s.cfg.TaskID, TS: time.Now(),
				Kind: EventSweep, Worker: "engine", NodeID: in.ID, Summary: sweepSummary,
			})
		}
	}
}

// Control is the ONLY external entry point into a Run's supervision: pause /
// resume / steer / kill individual intents and deliver a chat message into a
// paused intent's resumed conversation. A host creates one (zero value is
// ready), passes it as Config.Control, and uses it while the run lives.
//
// Every method errors once Run has returned (or if it was never bound):
// supervision state is per-run and dies with it — guard against
// use-after-Run with a liveness flag rather than leaking the loop's
// internals past Run's return.
type Control struct {
	mu   sync.Mutex
	st   *state
	live bool
}

// errControlClosed is returned by every Control method after Run returned or
// before Run bound the handle.
var errControlClosed = errors.New("loop: control is not live (run not started, or already returned)")

func (c *Control) bind(s *state) {
	c.mu.Lock()
	c.st = s
	c.live = true
	c.mu.Unlock()
}

func (c *Control) unbind() {
	c.mu.Lock()
	c.st = nil
	c.live = false
	c.mu.Unlock()
}

// Live reports whether the handle is currently bound to a running Run. A
// host uses it to route requests to the live control or to a persistence
// layer instead of racing Run's return.
func (c *Control) Live() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.live
}

func (c *Control) loop() (*state, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.live || c.st == nil {
		return nil, errControlClosed
	}
	return c.st, nil
}

// SteerWork queues a course-correction for a running intent (see
// state.SteerWork).
func (c *Control) SteerWork(intentID int64, message string) error {
	st, err := c.loop()
	if err != nil {
		return err
	}
	return st.SteerWork(intentID, message)
}

// KillWork cancels a running intent's work; it settles `stopped` (see
// state.KillWork).
func (c *Control) KillWork(intentID int64) error {
	st, err := c.loop()
	if err != nil {
		return err
	}
	return st.KillWork(intentID)
}

// PauseIntent pauses a running intent (see state.PauseIntent).
func (c *Control) PauseIntent(ctx context.Context, intentID int64) error {
	st, err := c.loop()
	if err != nil {
		return err
	}
	return st.PauseIntent(ctx, intentID)
}

// ResumeIntent returns a paused intent to the frontier (see
// state.ResumeIntent).
func (c *Control) ResumeIntent(ctx context.Context, intentID int64) error {
	st, err := c.loop()
	if err != nil {
		return err
	}
	return st.ResumeIntent(ctx, st.cfg.TaskID, intentID)
}

// RunningIntents lists the intents with live work (see state.RunningIntents).
func (c *Control) RunningIntents() []int64 {
	st, err := c.loop()
	if err != nil {
		return nil
	}
	return st.RunningIntents()
}

// SendMessage delivers a human chat message into a PAUSED intent: it CASes
// paused→running (never through `open`, so the pool can never race it), re
// -attributes the intent to "chat", and resumes the intent's conversation in
// a dedicated goroutine OUTSIDE the worker pool — the user message continues
// the worker immediately even when every pool slot is busy (Ported from
// ARTEX server/engine.go runDetachedIntent (AGPL-3.0); adapted: roots the
// goroutine at the run context rather than a server root, admission
// bookkeeping is not applicable to the loop's process model). The message
// becomes the next user turn, marker-deduplicated (worker.go) so a retried
// delivery never replays the same instruction. Requires Config.Transcripts
// for the conversation resume; without transcripts the message still lands
// but the prior context is lost.
func (c *Control) SendMessage(ctx context.Context, intentID int64, requestID, message string) error {
	st, err := c.loop()
	if err != nil {
		return err
	}
	return st.runDetachedIntent(ctx, st.cfg.TaskID, intentID, requestID, message)
}
