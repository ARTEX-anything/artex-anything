// worker.go: the worker pool. Each worker goroutine claims intents from the
// frontier via CAS (first success wins), executes one intent per fresh
// agentcore session (single mandate), settles the intent's terminal state,
// and emits a DoneEvent that wakes the planner.
package loop

import (
	"context"
	"fmt"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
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
func (s *state) claimAndRun(ctx context.Context, name string) bool {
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
		s.workers.busyUp()
		s.runIntent(ctx, name, intent)
		s.workers.busyDown()
		return true
	}
	return false
}

// runIntent executes and fully settles one already-claimed (state=running)
// intent.
func (s *state) runIntent(ctx context.Context, name string, intent engine.Node) {
	// Tag with this session's worker role BEFORE deriving the work context,
	// so usage attribution rides every provider call the session makes (and
	// concurrent workers cannot cross-tag each other's rows).
	ctx = WithRole(ctx, name)
	workCtx, workCancel := context.WithCancelCause(ctx)
	defer workCancel(nil)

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
		s.settleIntent(ctx, intent, name, "blocked", fmt.Sprintf("worker prompt render failed: %v", err))
		s.failInfra(err)
		return
	}
	tools := gt.WorkerTools()
	if len(tools) == 0 {
		s.logf("warning: pack role %q binds no graph tools (graphtools binds strictly by role.Tools); the worker cannot write back", role.Key)
	}
	opts := s.sessionOptions(system, role.MaxTurns)
	if err := s.assembleSession(ctx, role, tools, &opts); err != nil {
		// Tool-name collision at assembly: an infrastructure failure — settle
		// the intent so the graph stays consistent, then fail the run.
		s.settleIntent(ctx, intent, name, "blocked", fmt.Sprintf("worker tool assembly failed: %v", err))
		s.failInfra(err)
		return
	}
	opts.Tools = append(opts.Tools, guardTools(tool.DefaultTools(), s.runPolicy())...)

	sess := agentcore.NewSession(opts)
	defer sess.Close()

	summary := nodeSummary(intent)
	input := fmt.Sprintf("Intent #%d: %s\n\nExecute it fully, record facts as you go (record_fact with evidence), then stop.", intent.ID, summary)
	// Journal the session's tool traffic against the owning intent.
	term, rerr := runSession(workCtx, sess, input, (&toolTracer{s: s, ctx: ctx, worker: name, nodeID: intent.ID}).event)

	// Task-level cancellation (goal met / shutdown / parent cancel): if the
	// session already reached a terminal result, land it — the settle grace
	// in complete() exists precisely so genuinely-finishable work is not
	// lost (settleIntent writes through a non-cancelled context). Only an
	// intent cancelled mid-flight with nothing to show is left to complete()'s
	// sweep, which re-classifies stragglers running→stopped.
	if ctx.Err() != nil && term == nil {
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
	s.settleIntent(ctx, intent, name, state, text)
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
