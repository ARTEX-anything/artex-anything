// worker.go: the worker pool. Each worker goroutine claims intents from the
// frontier via CAS (first success wins), executes one intent per fresh
// agentcore session (single mandate), settles the intent's terminal state,
// and emits a DoneEvent that wakes the planner.
//
// Supervision: each run registers a work execution under the intent id
// (control.go) and classifies the work context's cancellation cause BEFORE
// the terminal mapping — killed-by-planner → stopped (+DoneEvent),
// paused-by-user → the recoverable `paused` state (no DoneEvent). Task-level
// cancellation keeps the original grace-land/sweep semantics.
// Ported from ARTEX agent/worker.go + server/engine.go:1060-1160 settle
// branches (AGPL-3.0); adapted: settles through our store CAS.
//
// Transcripts: the session id is deterministic per intent, a resumed intent
// continues its prior conversation, and the intent rides in the SYSTEM
// prompt (it is the run's invariant — never compacted away), leaving the
// first user turn a short execution instruction.
// Ported from ARTEX agent/worker.go:90-112, 495-525 (AGPL-3.0); adapted: packed
// behind Config.Transcripts so a transcript-less run behaves exactly as
// before.
package loop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/tool"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/textutil"
)

// claimPollInterval is the idle sleep between frontier polls when nothing
// was claimable.
const claimPollInterval = time.Second

// maxActivityDetail bounds the activity-log detail blob (the planner
// consumes DoneEvents, not raw traces).
const maxActivityDetail = 8000

// WorkerSessionID returns the stable transcript key used by a worker intent.
// Worker slots are reusable, so the intent id (rather than worker-N) is the
// session identity. Pack scoping lives in the transcript store's directory,
// not the id. (Ported verbatim from ARTEX agent/worker.go:90-96.)
func WorkerSessionID(explorationID, intentID int64) string {
	return fmt.Sprintf("exp%d-worker-i%d", explorationID, intentID)
}

// Provider-failure retry (ARTEX server/engine.go:1030-1046 parity, where a
// model_error was retried twice with backoff before the run settled it).
// The live failure mode this exists for: concurrent worker sessions dying on
// provider errors — some before ANY model response — with zero retry, so
// every death wasted a session and forced the planner to re-dispatch.
//
// maxIntentAttempts caps TOTAL attempts per claim (the first run plus up to
// two transient-failure retries). retryBackoffs is the exponential backoff
// before retry N (1s, then 3s — constants, not config: the schedule must be
// stable enough to reason about in the ledger and tests, and provider bursts
// outlast any in-process tuning anyway).
const (
	maxIntentAttempts = 3
)

var retryBackoffs = [maxIntentAttempts - 1]time.Duration{1 * time.Second, 3 * time.Second}

// classifyTerminal is the terminal-outcome classifier behind the retry: a
// small transient/terminal predicate over the session outcome.
//
// Transient — the provider failed, not the work; the intent's transcript
// resumes on retry, so progress carries over:
//   - model_error (provider/API failure surfaced by the harness);
//   - no terminal at all (the provider transport died mid-session; runSession
//     surfaces the error as rerr with term == nil);
//   - completed with NO output: empty text and zero tool_use this attempt
//     (the other live-observed death mode — "completed" with nothing done
//     would otherwise read as a legitimate done and strand the intent).
//
// Terminal — never retried:
//   - completed with text or tool_use: work happened; retrying would redo it;
//   - max_turns / timeout: Settlement already wrapped the session up (facts
//     were checkpointed), so a retry would re-do recorded work;
//   - prompt_too_long: the input itself is the problem; a retry repeats it;
//   - aborted_* (and every other reason): a control/shutdown cancellation is
//     classified before this predicate ever runs; anything left here is an
//     upstream abort — retrying would fight the canceller.
func classifyTerminal(term *harness.Terminal, rerr error, didWork bool) (transient bool, why string) {
	if term == nil {
		if rerr != nil {
			return true, "transport error: " + firstLine(rerr.Error())
		}
		return true, "session ended without a terminal"
	}
	switch term.Reason {
	case harness.ReasonModelError:
		return true, "model_error"
	case harness.ReasonCompleted:
		if strings.TrimSpace(term.Text) == "" && !didWork {
			return true, "completed with empty text and no tool_use"
		}
		return false, "completed"
	default:
		return false, string(term.Reason)
	}
}

// workerChatMarkerPrefix opens the marker embedded in a human chat message's
// user turn (Ported from ARTEX agent/worker.go:98-112; renamed: our engine
// namespace is not ARTEX's). hasWorkerChatMessage dedups a RETRIED delivery:
// if the same requestID was already recorded into the transcript, the retry
// injects a continuation instruction instead of replaying the message.
const workerChatMarkerPrefix = "<!-- WORKER_CHAT:"

func workerChatMarker(requestID string) string {
	return workerChatMarkerPrefix + requestID + " -->"
}

func hasWorkerChatMessage(messages []llm.Message, requestID string) bool {
	marker := workerChatMarker(requestID)
	for _, message := range messages {
		if message.Role == llm.RoleUser && strings.Contains(message.Text(), marker) {
			return true
		}
	}
	return false
}

// Worker launch inputs. The intent context rides in the system prompt
// (renderIntentTask), so the first user turn is only the execution
// instruction; a resumed session (prior transcript messages, no new chat
// message) gets the bare continue instruction. Engine-authored prompt text
// is English with an explicit match-the-task-language rule, so the output
// language follows the task, not the engine's locale.
const (
	workerLaunchInstruction     = "Execute the intent assigned in your system prompt: this one intent only, record facts via record_fact as you go, and stop when done or provably stuck."
	workerResumeInstruction     = "Continue execution."
	workerChatRepeatInstruction = "Continue executing the new instruction from the last human chat message. Do not repeat actions you have already completed."
)

// renderIntentTask formats the claimed intent for the worker's system prompt
// (Ported from ARTEX agent/worker.go renderIntentTask, AGPL-3.0; adapted:
// uses nodeSummary instead of the raw payload JSON, matching this engine's
// prompt summaries). The intent is the worker's whole job and the run's
// invariant — it must survive compaction, so it rides in the system prompt,
// not the first user turn.
func renderIntentTask(intent engine.Node) string {
	return fmt.Sprintf("\n\n[Your assigned intent — your single mandate for this run: do only this, produce facts, stop when done]:\n%s\nIntent id: %d (pass it when writing back via record_fact / report_finding)",
		nodeSummary(intent), intent.ID)
}

// workerLoop claims and executes intents until the run context is cancelled.
func (s *state) workerLoop(ctx context.Context, name string) {
	for {
		if ctx.Err() != nil {
			return
		}
		claimed := s.claimAndRun(ctx, name)
		if claimed {
			continue
		}
		if !sleepCtx(ctx, claimPollInterval) {
			return
		}
	}
}

// claimAndRun claims one intent from the frontier (CAS; first success wins)
// and fully settles it. Returns false when nothing was claimable.
//
// Budget gate: once the run's token budget (tuning.budgetTokens) is
// exhausted, NEW claims are barred — the graceful-degradation contract.
// Running intents finish and settle naturally (a claim already held is
// never revoked); the worker pool goes idle until the run settles
// budget_exhausted (wake()). This is the enforcement point the mission
// chose over shrinking sessionOptions.MaxTurns: cutting MaxTurns would
// trip norma's Settlement mid-intent on every running worker at once and
// misattribute the exhaustion to a turn budget.
func (s *state) claimAndRun(ctx context.Context, name string) bool {
	if s.budgetExceeded() {
		return false
	}
	intents, err := s.store.Frontier(ctx, s.cfg.TaskID, s.tuning.frontierTopN)
	if err != nil {
		if ctx.Err() == nil {
			s.logf("%s: frontier: %v", name, err)
		}
		return false
	}
	for _, intent := range intents {
		ok, err := s.store.ClaimIntent(ctx, s.cfg.TaskID, intent.ID, name)
		if err != nil {
			if ctx.Err() == nil {
				s.logf("%s: claim #%d: %v", name, intent.ID, err)
			}
			continue
		}
		if !ok {
			continue // lost the CAS race
		}
		s.logf("%s claimed intent #%d", name, intent.ID)
		// Journal the claim: the trail shows who took the intent and when,
		// not only how it ended (a claim row per successful CAS; the Event
		// carries the persisted row id, like every other emitter).
		claimSummary := fmt.Sprintf("claimed intent #%d: %s", intent.ID, nodeSummary(intent))
		if id, err := s.store.AppendActivity(ctx, s.cfg.TaskID, intent.ID, name, EventClaim, "", claimSummary, ""); err != nil {
			s.logf("%s: claim activity for intent #%d: %v", name, intent.ID, err)
		} else {
			s.emit(Event{
				ID: id, TaskID: s.cfg.TaskID, TS: time.Now(),
				Kind: EventClaim, Worker: name, NodeID: intent.ID, Summary: claimSummary,
			})
		}
		s.workers.busyUp()
		s.runIntentGuarded(ctx, name, intent, "", "")
		s.workers.busyDown()
		return true
	}
	return false
}

// runIntentGuarded contains panics from a worker session. A panicking tool,
// provider, or hook would otherwise unwind the pool goroutine and take the
// whole server process down (repo-audit self-campaign finding: no panic
// containment in package loop). The intent settles blocked with the panic
// recorded in the ledger; the pool keeps claiming.
func (s *state) runIntentGuarded(ctx context.Context, name string, intent engine.Node, chatRequestID, chatMessage string) {
	defer func() {
		if r := recover(); r != nil {
			s.logf("%s: PANIC recovered in intent #%d: %v", name, intent.ID, r)
			// runIntent's detachWork is straight-line (not deferred), so a
			// panic skips it — detach here or the workExecution registry
			// entry + steer box leak and control calls hang on the dead
			// handle (code-review finding on the v1.0.0 hardening).
			_, fin := s.detachWork(intent.ID)
			if fin != nil {
				fin(fmt.Errorf("worker session panic"))
			}
			s.settleIntent(context.WithoutCancel(ctx), intent, name, "blocked",
				fmt.Sprintf("panic recovered in worker session: %v", r))
		}
	}()
	s.runIntent(ctx, name, intent, chatRequestID, chatMessage)
}

// runIntent executes and fully settles one already-claimed (state=running)
// intent. chatRequestID/chatMessage are empty for pool runs; the detached
// chat path (runDetachedIntent) passes them to inject a human turn into the
// resumed conversation.
func (s *state) runIntent(ctx context.Context, name string, intent engine.Node, chatRequestID, chatMessage string) {
	// Tag with this session's worker role BEFORE deriving the work context,
	// so usage attribution rides every provider call the session makes (and
	// concurrent workers cannot cross-tag each other's rows).
	ctx = WithRole(ctx, name)
	workCtx, workCancel := context.WithCancelCause(ctx)
	defer workCancel(nil)
	// Live control handle for the whole execution: pause/steer/kill target
	// this registration; detachWork (every exit path below) removes it and
	// drops any undelivered steering.
	s.registerWork(intent.ID, workCancel)

	// Per-intent working dir (Ported from ARTEX agent/worker.go
	// ensureRunDir; adapted: lives under the run's artifacts dir). ALWAYS
	// created — the intent's scratch space is a property of the intent, not
	// of transcript persistence — and set as the session's WorkingDir, so
	// pack CLI tools and the norma built-ins (Bash & co.) run inside it.
	// Best-effort mkdir: on failure, tools fall back to the run workdir the
	// same way an unwritable working directory would.
	runDir := filepath.Join(s.artifactsDir, fmt.Sprintf("i%d", intent.ID))
	_ = os.MkdirAll(runDir, 0o755)

	// Worker-scoped toolset view with this intent pinned as owner: yields
	// and anchors are attributed to THIS
	// session's intent. One view per claim, never shared — concurrent
	// workers must not share a mutable owner (the old SetOwnerNode field
	// raced and misattributed facts across workers).
	gt := s.gt.ForWorker(intent.ID)

	role := RoleFor(s.cfg.Pack, "worker")
	system, err := s.renderPrompt(role, defaultWorkerPrompt)
	if err != nil {
		// Infrastructure failure: settle the intent so the graph stays
		// consistent, but also fail the whole run — a prompt render error is
		// an engine bug/misconfiguration, not a task outcome.
		s.detachWork(intent.ID)
		s.settleIntent(ctx, intent, name, "blocked", fmt.Sprintf("worker prompt render failed: %v", err))
		s.failInfra(err)
		return
	}
	// The intent rides in the SYSTEM prompt (see renderIntentTask): it is
	// the run's invariant and must survive compaction — ARTEX parity.
	system += renderIntentTask(intent)

	tools := gt.WorkerTools()
	if len(tools) == 0 {
		s.logf("warning: pack role %q binds no graph tools (graphtools binds strictly by role.Tools); the worker cannot write back", role.Key)
	}
	opts := s.sessionOptions(system, role.MaxTurns)
	opts.WorkingDir = runDir
	if err := s.assembleSession(ctx, role, tools, &opts); err != nil {
		// Tool-name collision at assembly: an infrastructure failure — settle
		// the intent so the graph stays consistent, then fail the run.
		s.detachWork(intent.ID)
		s.settleIntent(ctx, intent, name, "blocked", fmt.Sprintf("worker tool assembly failed: %v", err))
		s.failInfra(err)
		return
	}
	opts.Tools = append(opts.Tools, guardTools(tool.DefaultTools(), s.runPolicy())...)

	// Supervision hooks only when a Control handle exists: without one the
	// steer box can never receive a message and wiring the Stop nudge would
	// still change empty-turn behavior — nil must mean byte-identical.
	if s.cfg.Control != nil {
		nudges := &atomic.Int64{} // shared across the harness's value copies
		opts.Hooks = steerHooks{
			drain:  func() (string, bool) { return s.drainSteer(intent.ID) },
			nudges: nudges,
			limit:  defaultEmptyTurnNudges,
			loop: &loopDetector{
				interventions: &atomic.Int64{},
				label:         fmt.Sprintf("%s #%d", name, intent.ID),
				logf:          s.logf,
			},
			label: fmt.Sprintf("%s #%d", name, intent.ID),
			logf:  s.logf,
		}
	}
	if s.cfg.Transcripts != nil {
		// Persist the raw conversation; the id is deterministic per intent,
		// so a resumed intent continues exactly the conversation that will
		// be resumed again.
		opts.Transcript = s.cfg.Transcripts
		opts.SessionID = WorkerSessionID(s.cfg.TaskID, intent.ID)
	}

	// Attempt loop (provider-failure retry). Control causes classify BEFORE
	// any retry decision: a killed/paused/task-cancelled attempt never
	// retries. Each attempt is a fresh session object over the SAME session
	// id — the per-intent transcript resume picks up the prior records, so a
	// retry continues the conversation instead of restarting the work.
	var (
		term    *harness.Terminal
		rerr    error
		retries int
	)
	paused, killed, abandoned := false, false, false
	tracer := (&toolTracer{s: s, ctx: ctx, worker: name, nodeID: intent.ID}).event
	for attempt := 1; ; {
		var didWork bool
		term, rerr, didWork = s.promptIntentSession(workCtx, opts, chatRequestID, chatMessage, tracer)

		// Read the work cause BEFORE detaching — detachWork cancels with the
		// work-finished release cause, which must never be classified.
		workCause := context.Cause(workCtx)
		if ctx.Err() == nil && errors.Is(workCause, AbortPausedByUser) {
			paused = true
			break
		}
		if workCtx.Err() != nil && ctx.Err() == nil {
			killed = true
			break
		}
		// Task-level cancellation (goal met / shutdown / parent cancel) with
		// nothing to show: left to complete()'s sweep, which re-classifies
		// stragglers running→stopped.
		if ctx.Err() != nil && term == nil {
			abandoned = true
			break
		}

		transient, why := classifyTerminal(term, rerr, didWork)
		if transient && attempt < maxIntentAttempts {
			backoff := retryBackoffs[attempt-1]
			s.logf("%s: intent #%d attempt %d/%d ended in a transient provider failure (%s); retrying in %s",
				name, intent.ID, attempt, maxIntentAttempts, why, backoff)
			// Journal the retry so the ledger shows the provider storm (a
			// warning row per retry, attributed to the worker and the intent).
			summary := fmt.Sprintf("intent #%d attempt %d/%d after transient provider failure (%s); retrying in %s",
				intent.ID, attempt, maxIntentAttempts, why, backoff)
			if id, err := s.store.AppendActivity(context.WithoutCancel(ctx), s.cfg.TaskID, intent.ID, name, EventWarning, "", summary, ""); err != nil {
				s.logf("%s: retry activity for intent #%d: %v", name, intent.ID, err)
			} else {
				s.emit(Event{
					ID: id, TaskID: s.cfg.TaskID, TS: time.Now(),
					Kind: EventWarning, Worker: name, NodeID: intent.ID, Summary: summary, IsError: true,
				})
			}
			if !sleepCtx(workCtx, backoff) {
				// Cancelled during the backoff: reclassify ONCE against the
				// same outcome — the control cause now fires.
				workCause = context.Cause(workCtx)
				if ctx.Err() == nil && errors.Is(workCause, AbortPausedByUser) {
					paused = true
				} else if workCtx.Err() != nil && ctx.Err() == nil {
					killed = true
				} else if term == nil {
					abandoned = true
				}
				break
			}
			attempt++
			retries++
			continue
		}
		break
	}

	_, complete := s.detachWork(intent.ID)
	var controlErr error
	defer func() { complete(controlErr) }()

	// Control-cause classification, BEFORE today's terminal mapping. Only a
	// work-level cancel classifies: a cancelled RUN context keeps today's
	// grace-land/sweep semantics exactly (complete() owns those intents —
	// sweep running→stopped, paused→stopped).
	if paused {
		// Recoverable pause: commit `paused` (done signalling via controlErr
		// unblocks the waiting PauseIntent caller only after the state is
		// durable). NO DoneEvent: a paused intent must not wake the planner,
		// and HasActiveIntent keeps the task from settling goalless.
		qctx := context.WithoutCancel(ctx)
		ok, err := s.store.CompareAndSetIntentState(qctx, s.cfg.TaskID, intent.ID, "running", "paused")
		if err != nil {
			s.logf("%s: pausing intent #%d: %v", name, intent.ID, err)
			controlErr = err
			return
		}
		if !ok {
			s.logf("%s: intent #%d no longer running at pause; state write skipped", name, intent.ID)
		} else {
			s.logf("%s: intent #%d (%s) paused", name, intent.ID, nodeSummary(intent))
		}
		return
	}
	// Killed by the planner: mark stopped (DoneEvent IsError tells the
	// planner the direction died); not auto-reclaimed.
	if killed {
		s.settleIntent(ctx, intent, name, "stopped", AbortKilledByPlanner.Text)
		return
	}
	if abandoned {
		s.logf("%s: intent #%d abandoned mid-flight (task settling): %v", name, intent.ID, context.Cause(workCtx))
		return
	}

	state := "blocked"
	if term != nil {
		switch term.Reason {
		case harness.ReasonCompleted:
			if rerr == nil {
				state = "done"
			}
		case harness.ReasonMaxTurns, harness.ReasonTimeout:
			state = "exhausted"
		default: // model_error, aborted_*, prompt_too_long, …
			state = "blocked"
		}
	}
	text := ""
	if term != nil {
		text = term.Text
	} else if rerr != nil {
		text = rerr.Error()
	}
	if strings.TrimSpace(text) == "" && rerr != nil {
		// An error-class terminal (model_error, prompt_too_long, …) carries
		// no final text — surface the provider failure itself, or the settle
		// row would say "blocked" with nothing to block it.
		text = rerr.Error()
	}
	if retries > 0 {
		// The intent's usage story carries the storm: the settle conclusion
		// (and the DoneEvent the planner reads) names the survived retries.
		text += fmt.Sprintf(" [survived %d transient provider failure(s) via retry]", retries)
	}
	s.settleIntent(ctx, intent, name, state, text)
}

// promptIntentSession runs ONE attempt of an intent's session: a fresh
// agentcore session over the shared options, the per-intent transcript
// resume, the launch/resume input selection, and a single prompt. Returns
// the session terminal, the surfaced error, and whether the attempt executed
// any tool_use (the empty-completed retry classifier's progress signal —
// scoped to THIS attempt's transcript additions, so a retry is judged on its
// own output, not the resumed history).
func (s *state) promptIntentSession(ctx context.Context, opts agentcore.Options, chatRequestID, chatMessage string, onTool func(harness.Event)) (*harness.Terminal, error, bool) {
	sess := agentcore.NewSession(opts)
	defer sess.Close()

	// Launch input. With a transcript, resume any prior conversation for
	// this intent FIRST — a paused/retried intent continues instead of
	// restarting (Ported from ARTEX agent/worker.go:495-525 resume flow;
	// norma tolerates resume-after-error: cleanResumed drops a dangling
	// trailing tool_use a mid-stream death may have left).
	base := 0
	input := workerLaunchInstruction
	if s.cfg.Transcripts != nil {
		_ = sess.Resume(opts.SessionID)
		base = len(sess.Messages())
		alreadyRecorded := chatRequestID != "" && hasWorkerChatMessage(sess.Messages(), chatRequestID)
		switch {
		case chatMessage == "" && len(sess.Messages()) > 0:
			input = workerResumeInstruction
		case chatMessage != "" && alreadyRecorded:
			input = workerChatRepeatInstruction
		case chatMessage != "" && len(sess.Messages()) > 0:
			input = workerChatMarker(chatRequestID) + "\n[New instruction from human chat]\n" + chatMessage +
				"\n\nExecute this human input now; afterwards decide from context whether the original intent still needs continuing."
		case chatMessage != "":
			input = workerLaunchInstruction + "\n\n" + workerChatMarker(chatRequestID) + "\n[New instruction from human chat]\n" + chatMessage +
				"\n\nExecute this human input first."
		}
	}

	// Wall-clock time rides the first user turn (moved out of the default
	// worker system prompt so it stays byte-identical across claims — prompt
	// caching; pack prompts rendering {{.Now}} are unaffected).
	input += fmt.Sprintf("\nCurrent time: %s", time.Now().Format("2006-01-02 15:04:05"))

	term, rerr := runSession(ctx, sess, input, onTool)
	didWork := false
	for _, m := range sess.Messages()[base:] {
		if m.Role == llm.RoleAssistant && len(m.ToolUses()) > 0 {
			didWork = true
			break
		}
	}
	return term, rerr, didWork
}

// runDetachedIntent runs one PAUSED intent OUTSIDE the worker pool in its
// own goroutine — the human chat-message path (Ported from ARTEX
// server/engine.go runDetachedIntent, AGPL-3.0; adapted: roots the goroutine
// at the run context — the loop's process model has no server root or
// admission accounting — and the message activity rides the shared
// appendActivityRow path). It transitions the intent paused→running itself,
// never through `open`, so the pool, which only claims `open`, can never
// race it; the at-most-one-run-per-intent invariant holds because winning
// the CAS is the sole entry and the work registry was cleared when the pause
// settled. Called by Control.SendMessage (the human-worker chat path);
// runIntentGuarded contains session panics the same way pool runs are.
func (s *state) runDetachedIntent(ctx context.Context, taskID, intentID int64, requestID, message string) error {
	if taskID != s.cfg.TaskID {
		return fmt.Errorf("loop: task %d is not this run's task %d", taskID, s.cfg.TaskID)
	}
	if strings.TrimSpace(message) == "" {
		return errors.New("loop: chat message must not be empty")
	}
	node, err := s.store.GetNode(ctx, taskID, intentID)
	if err != nil {
		return err
	}
	if node.Kind != "intent" {
		return fmt.Errorf("loop: node %d is not an intent", intentID)
	}
	ok, err := s.store.CompareAndSetIntentState(ctx, taskID, intentID, "paused", "running")
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("loop: intent %d is not paused (chat message refused)", intentID)
	}
	if err := s.store.SetIntentOwner(ctx, taskID, intentID, "chat"); err != nil {
		s.logf("chat: intent #%d owner→chat: %v", intentID, err)
	}
	// Record the human turn as a visible activity BEFORE the run starts, so
	// it is ordered ahead of any worker step and never appears without the
	// run happening (ARTEX parity).
	if row := s.appendActivityRow(ctx, intentID, "user", EventUser, "", message, message); row != 0 {
		s.emit(Event{
			ID: row, TaskID: s.cfg.TaskID, TS: time.Now(),
			Kind: EventUser, Worker: "user", NodeID: intentID, Summary: message, Detail: message,
		})
	}
	go s.runIntentGuarded(s.runCtx, "chat", node, requestID, message)
	return nil
}

// settleIntent CASes running→terminal state, appends the result activity,
// and emits the DoneEvent that wakes the planner. Store writes use a
// non-cancelled context so a worker landing its intent during the settle
// grace (run context already cancelled) still persists.
func (s *state) settleIntent(ctx context.Context, intent engine.Node, workerName, state, text string) {
	qctx := context.WithoutCancel(ctx)
	summary := nodeSummary(intent)
	conclusion := textutil.TruncRunes(text, 800)
	ok, err := s.store.CompareAndSetIntentState(qctx, s.cfg.TaskID, intent.ID, "running", state)
	if err != nil {
		s.logf("%s: settling intent #%d → %s: %v", workerName, intent.ID, state, err)
	} else if !ok {
		s.logf("%s: intent #%d no longer running; state write to %s skipped", workerName, intent.ID, state)
	}
	detail := textutil.TruncRunes(text, maxActivityDetail)
	if id, err := s.store.AppendActivity(qctx, s.cfg.TaskID, intent.ID, workerName, "result", "", conclusion, detail); err != nil {
		s.logf("%s: activity for intent #%d: %v", workerName, intent.ID, err)
	} else {
		s.emit(Event{
			ID: id, TaskID: s.cfg.TaskID, TS: time.Now(),
			Kind: EventResult, Worker: workerName, NodeID: intent.ID,
			Summary: conclusion, Detail: detail, IsError: state != "done",
		})
	}
	s.notifyDone(engine.DoneEvent{
		IntentID:      intent.ID,
		IntentSummary: summary,
		Conclusion:    conclusion,
		IsError:       state != "done",
	})
	s.logf("%s: intent #%d (%s) → %s", workerName, intent.ID, summary, state)
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
