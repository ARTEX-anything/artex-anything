// cancelcause.go: the per-intent supervision causes. Every cancellation site
// that stops ONE intent's work attaches one of these so the worker's cause
// classification (runIntent) can settle the intent into the right state.
// Ported from ARTEX agent/cancelcause.go (AGPL-3.0); adapted: our AbortCause
// type in loop.go is structurally identical to ARTEX's, so only the new
// supervision causes are ported here instead of the whole file.
package loop

// Additional supervision causes. Task-level causes (AbortGoalMet,
// AbortMaxRounds, AbortGoalless, AbortEngineError) live in loop.go; these
// target a single intent's work execution, never the whole run.
var (
	// AbortKilledByPlanner fires from Control.KillWork (the planner's
	// kill_work tool): runIntent settles the intent `stopped` — it does not
	// auto-reclaim, and the DoneEvent tells the planner the direction died.
	AbortKilledByPlanner = &AbortCause{Code: "killed_by_planner", Short: "planner killed this intent",
		Text: "the planner killed this intent (kill_work); it is marked stopped and will not be re-claimed"}
	// AbortPausedByUser fires from Control.PauseIntent: runIntent CASes the
	// intent to the recoverable `paused` state (kept active by
	// HasActiveIntent) and emits NO DoneEvent — a paused intent is invisible
	// to the frontier until Control.ResumeIntent returns it to `open`.
	AbortPausedByUser = &AbortCause{Code: "paused_by_user", Short: "user paused this intent",
		Text: "the intent was paused; its state and graph writes are kept and it can be resumed"}
	// AbortWorkFinished fires in detachWork as the resource-release cancel
	// after runIntent has returned. It must never be observed by the cause
	// classification (the classification reads the cause before detaching);
	// if it ever shows up in an interruption message, a cancel raced the
	// normal finish.
	AbortWorkFinished = &AbortCause{Code: "work_finished", Short: "work finished and released its context",
		Text: "work finished; the engine released its context"}
)
