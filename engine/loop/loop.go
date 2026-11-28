// Package loop implements the ARTEX-anything event-driven planner/worker
// engine loop (Phase 2 port of ARTEX server/engine.go + server/manager.go).
//
// Process model (docs/design/02-architecture.md): one process, one engine
// instance per task — 1 planner loop + N worker goroutines; event-driven wake
// on graph change with debounce, heartbeat fallback, CAS frontier claiming,
// named cancellation causes.
//
// NOTE on package placement: the loop consumes store.GraphStore and
// graphtools, and both frozen packages import package engine — so this code
// cannot itself live in package engine (import cycle). It lives in
// engine/loop (package loop) instead; ProviderFromEnv stays in package
// engine (engine/provider.go).
package loop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/graphtools"
	"github.com/artex-anything/artex-anything/engine/guard"
	"github.com/artex-anything/artex-anything/engine/provers"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/textutil"
	"github.com/artex-anything/artex-anything/pack"
)

// AbortCause names why the engine cancelled agent runs.
type AbortCause struct {
	Code  string
	Short string
	Text  string
}

func (c *AbortCause) Error() string { return c.Text }

var (
	// AbortGoalMet fires when every goal is met (possibly via autoProve):
	// running workers are cancelled; after a bounded settle grace the loop
	// sweeps intents still `running` to `stopped` (see complete) so a
	// settled task never shows intents stuck in flight.
	AbortGoalMet = &AbortCause{Code: "goal_met", Short: "all goals met",
		Text: "planner judged all goals met; task complete"}
	// AbortMaxRounds fires when the planner exhausts Config.MaxRounds.
	AbortMaxRounds = &AbortCause{Code: "max_rounds", Short: "planner round budget exhausted",
		Text: "planner round budget exhausted"}
	// AbortGoalless fires when the task has no open goal and no active
	// intent (goalless branch: nothing left to wait for or plan).
	AbortGoalless = &AbortCause{Code: "goalless", Short: "no open goal, no active intent",
		Text: "no open goal and no active intent; task settled"}
	// AbortEngineError fires when session construction fails (prompt render,
	// tool wiring): an engine bug or misconfiguration, not a task outcome.
	AbortEngineError = &AbortCause{Code: "engine_error", Short: "engine infrastructure error",
		Text: "engine infrastructure error; task failed"}
	// AbortBudgetExhausted fires when the pack's token budget
	// (tuning.budgetTokens) is spent and nothing is running anymore: it
	// cancels the worker pool AFTER running intents settled naturally —
	// claims were barred at the budget boundary, the planner got its
	// prove-or-wrap-up round, and the run settles budget_exhausted.
	AbortBudgetExhausted = &AbortCause{Code: "budget_exhausted", Short: "token budget exhausted",
		Text: "token budget exhausted; no new intents, running work settled"}
)

// Tuning defaults (docs/design/00-domainpack.md §4). The heartbeat default
// here is 60s — sized for interactive runs; packs wanting long heartbeats
// declare it explicitly. Note the pack SCHEMA's suggested values (see
// pack.schema.json) are documentation only — the loader never applies them;
// a zero tuning value always resolves to these engine constants.
const (
	DefaultDebounceMs       = 800
	DefaultHeartbeatSeconds = 60
	DefaultWorkers          = 2
	DefaultFrontierTopN     = 20
	DefaultMaxRounds        = 25
	// DefaultMaxIntentDuration bounds each planner/worker session's wall
	// clock (norma MaxDuration, checked at the turn boundary). Zero
	// Config.MaxIntentDuration resolves to this in tune().
	DefaultMaxIntentDuration = 20 * time.Minute
)

// Planner wake policies (pack tuning: plannerWakePolicy).
const (
	// WakePolicyFixed wakes the planner on every heartbeat tick — the
	// original behavior, and the engine default ("" resolves to it).
	WakePolicyFixed = "fixed"
	// WakePolicyAdaptive skips heartbeat wakes while at least one worker
	// holds a claimed (running) intent: a tick landing mid-intent has no
	// new state to plan over and only burns a planner round. Edge-triggered
	// wakes (done events, human hints) are never suppressed, and when
	// nothing is running the heartbeat fires exactly as before — which is
	// precisely the hard-floor anti-stall condition (open goal + no active
	// intent), so stall safety is preserved by construction.
	WakePolicyAdaptive = "adaptive"
)

// doneChannelSize bounds the loop's notifyDone buffer: the loop's own
// callback performs the buffered non-blocking send (graphtools declares
// Deps.NotifyDone but does not invoke it today — DoneEvent wakes come from
// settleIntent); overflow is dropped with a log line.
const doneChannelSize = 64

// settleGrace bounds how long complete waits for cancelled workers to land
// intents they can still finish before sweeping the leftovers (a worker
// between turns settles its intent normally; one stuck inside a
// ctx-ignoring tool is swept instead of hanging the run).
const settleGrace = 2 * time.Second

// Config configures one engine run over one pre-created task.
//
// The task must already exist: the caller calls store.CreateTask and
// passes TaskID — Run does not create it. graphtools
// seeds the origin fact if absent.
type Config struct {
	// Pack is the loaded domain pack.
	Pack *pack.Pack
	// PackDir is the pack bundle directory (prompt paths resolve against
	// it). Leave empty when roles declare no prompt files.
	PackDir string
	// Store is the graph store (sqlite in Phase 2; tests may fake it).
	Store store.GraphStore
	// TaskID is the pre-created task to run.
	TaskID int64
	// Provider is the LLM backend shared by planner and workers
	// (engine.ProviderFromEnv, or a fake in tests).
	Provider llm.Provider
	// WorkDir is the agents' bash/tool working directory (the target repo
	// for the dev pack). Empty defaults to the process working directory.
	WorkDir string
	// ArtifactsDir is where agents spill bulky outputs (rendered into the
	// code-owned prompt tail). Empty defaults to <WorkDir>/.artex/task-<id>.
	ArtifactsDir string
	// MaxRounds caps planner rounds; <=0 uses DefaultMaxRounds (25).
	MaxRounds int
	// MaxIntentDuration bounds each planner/worker session's wall-clock time
	// (norma agentcore Options.MaxDuration, checked at the turn boundary).
	// A session that hits it enters the wrap-up settlement (see
	// sessionOptions) instead of dying mid-flight. <=0 uses
	// DefaultMaxIntentDuration (20m) — resolved in tune() next to the other
	// tuning constants.
	MaxIntentDuration time.Duration
	// Tuning carries the pack's engine constants; zero values fall back to
	// the defaults above.
	Tuning pack.TuningSpec
	// PlannerWakePolicy overrides Tuning.PlannerWakePolicy when set:
	// "fixed" (every heartbeat tick wakes the planner) or "adaptive"
	// (heartbeat ticks are skipped while at least one worker holds a
	// claimed intent). Empty resolves from Tuning, then to the engine
	// default "fixed" — behavior-preserving; see wakePolicy constants.
	PlannerWakePolicy string
	// SeedOriginGoal seeds an open goal node from the task's Goal when the
	// graph has none (criteria=task goal, prover=pack goalTemplate.prover),
	// so the run can settle as goal_met instead of a goalless stop that
	// verifies nothing. Off by default: callers that drive tasks from free
	// text goals opt in; goalless exploration tasks keep
	// their no-goal semantics.
	SeedOriginGoal bool
	// Logf receives progress logs; nil defaults to the standard logger.
	Logf func(format string, args ...any)
	// SettleGrace bounds how long complete (and the final Run backstop) wait
	// for cancelled workers to land in-flight intents before sweeping or
	// abandoning them. <=0 uses the default (2s). Servers and tests may
	// shorten it.
	SettleGrace time.Duration
	// Model is the model name recorded on usage rows. llm.CompletionRequest
	// carries no model, so the usage decorator cannot read it from the
	// request; attribution only (empty = "unknown").
	Model string
	// Control, when non-nil, turns on per-intent worker supervision: Run
	// binds the (caller-allocated) handle to the run's live state for the
	// duration of the run — pause/resume/steer/kill intents and deliver a
	// chat message into a paused intent (Control.SendMessage). nil = off:
	// the supervision tools are absent from the planner session, no hook
	// wrapper is wired, and behavior is byte-identical to a run without it.
	// Every Control method errors after Run returns.
	Control *Control
	// Transcripts, when non-nil, persists each worker conversation to a
	// JSONL transcript keyed by the deterministic per-intent session id
	// (WorkerSessionID), so a resumed intent (pause→resume, chat message)
	// continues its prior conversation instead of restarting. nil = off:
	// no transcripts, no resume, no per-intent working directories.
	Transcripts *transcript.Store

	// Events receives one Event per activity row the loop appends (Event.ID
	// is the persisted row id) — the live event stream for SSE consumers.
	// nil (default) = no events, current CLI behavior.
	Events func(Event)
	// Hints is an optional channel of human hints injected mid-run. A
	// arriving hint is a wake trigger selected alongside done events and
	// the heartbeat; the pending texts are drained into the next planner
	// wake message as "HUMAN HINT: <text>" lines. nil = never fires.
	Hints <-chan engine.HintEvent
	// Guard evaluates pack.GuardSpec rules against non-graph tool calls
	// (pack CLI tools and the norma built-ins). nil = allow-all.
	Guard *guard.Evaluator
	// AskPolicy decides what guard "ask" rules do: AskDeny (default, CLI
	// headless) denies; AskQueue blocks on a persisted approval.
	AskPolicy AskPolicy
	// Approvals is the persistence + decision surface for queued ask rules.
	// Used only when AskPolicy == AskQueue; nil degrades queue mode to
	// allow. See StoreApprovalSink for the store-backed implementation.
	Approvals ApprovalSink
	// MCPConnect overrides MCP transport dialing (tests inject
	// mcp.InProcessServer-backed dialers; hosts could add transports).
	// nil = the real transports (stdio subprocess, Streamable HTTP, SSE).
	MCPConnect func(ctx context.Context, spec pack.MCPServerSpec) (MCPDialer, error)
	// UserMCPServers is the user-level MCP registry (the caller loads
	// <DataDir>/mcp_servers.json fresh per run), merged UNDER
	// Pack.MCPServers: pack wins on name conflicts, user servers scope by
	// Roles (empty = all roles). nil = pack servers only.
	UserMCPServers map[string]pack.MCPServerSpec
}

// findingNote is one mid-flight report_finding notification queued for the
// next planner wake message.
type findingNote struct {
	intentID int64
	summary  string
}

type tuned struct {
	debounce          time.Duration
	heartbeat         time.Duration
	workers           int
	frontierTopN      int
	plannerWakePolicy string
	maxIntentDuration time.Duration
}

func tune(t pack.TuningSpec, wakePolicy string, maxIntentDuration time.Duration) tuned {
	out := tuned{
		debounce:          time.Duration(t.DebounceMs) * time.Millisecond,
		heartbeat:         time.Duration(t.HeartbeatSeconds) * time.Second,
		workers:           t.Workers,
		frontierTopN:      t.FrontierTopN,
		plannerWakePolicy: wakePolicy,
		maxIntentDuration: maxIntentDuration,
	}
	if out.debounce <= 0 {
		out.debounce = DefaultDebounceMs * time.Millisecond
	}
	if out.maxIntentDuration <= 0 {
		out.maxIntentDuration = DefaultMaxIntentDuration
	}
	if out.heartbeat <= 0 {
		out.heartbeat = DefaultHeartbeatSeconds * time.Second
	}
	if out.heartbeat < time.Second {
		out.heartbeat = time.Second // floor: sub-second heartbeats burn LLM rounds
	}
	if out.workers <= 0 {
		out.workers = DefaultWorkers
	}
	if out.frontierTopN <= 0 {
		out.frontierTopN = DefaultFrontierTopN
	}
	return out
}

// state is one engine instance (one task).
type state struct {
	cfg          Config
	tuning       tuned
	store        store.GraphStore
	gt           *graphtools.GraphTools
	taskGoal     string
	taskDesc     string
	artifactsDir string
	doneCh       chan engine.DoneEvent
	// findingCh carries mid-flight report_finding notifications to the
	// planner loop (edge-triggered wake, mirroring the hints channel).
	findingCh chan findingNote
	errCh     chan error // fatal infrastructure errors (prompt render etc.)
	// droppedErrs counts infrastructure errors that arrived after errCh was
	// already full (the planner aborts on the first one it receives; the
	// rest cannot be delivered). They are logged at drop time and reported
	// on the settle line so a silent drop is impossible.
	droppedErrs atomic.Int64
	cancel      context.CancelCauseFunc
	workers     *workerSet // set by Run before the first worker starts
	grace       time.Duration
	start       time.Time
	logf        func(format string, args ...any)
	askPolicy   AskPolicy
	usage       *UsageRecorder
	// mcp is the run's MCP client pool (D1): lazily connected per referenced
	// server, shared by every planner/worker session of the run, torn down
	// in complete and on every error path (the defer in Run).
	mcp   *MCPPool
	hints []string // drained into the next planner wake message
	// findings parks mid-flight finding notes for the next planner wake
	// message. Same goroutine (the planner loop) writes and reads; no lock.
	findings []findingNote
	// proverSkips records the pack prover specs the registry build filtered
	// out (manual/scheduled/custom — no builtin). Each entry was journalled
	// as a warning activity row at Run start (see the skip loop below); the
	// list is repeated on the settle line so the skip survives after the log
	// has scrolled away. Same goroutine writes and reads; no lock.
	proverSkips []string
	// runCtx is the run's root context, kept so a detached intent run
	// (Control.SendMessage → runDetachedIntent) roots its goroutine at the
	// RUN lifetime rather than its caller's (an HTTP request may vanish
	// mid-run; task settle must still stop the run).
	runCtx context.Context
	// budgetSpent accumulates the run's reported output + reported input
	// tokens (cache-read is a subset of input on every provider format and
	// is NOT added again; calls whose provider reports no input count
	// contribute output only — UsageDetail.InputReported gates it).
	// Written from the usage decorator's emit path, read from the planner
	// loop and worker claims: atomic.
	budgetSpent atomic.Int64
	// budgetWrapPending / budgetWrapDone schedule and latch the planner's
	// ONE prove-or-wrap-up round under an exhausted budget (spending on
	// verification is the point — an already-provable goal may still settle
	// goal_met). Pending means "the next round runs with the BUDGET
	// EXHAUSTED line"; done means "that round ran" — the run settles
	// budget_exhausted only after it. Planner-loop-goroutine only.
	budgetWrapPending bool
	budgetWrapDone    bool
	// work is the per-intent supervision registry (live work executions),
	// steerBox the queued course-corrections. Guarded by their own mutexes;
	// see control.go. Both are built per Run.
	workMu   sync.Mutex
	work     map[int64]*workExecution
	steerMu  sync.Mutex
	steerBox map[int64][]string
}

// Run drives the task to a terminal state and returns its result. See
// Config for the contract (pre-created task, pack, store, provider).
func Run(ctx context.Context, cfg Config) (engine.EngineResult, error) {
	if cfg.Pack == nil {
		return engine.EngineResult{}, errors.New("loop: Config.Pack is nil")
	}
	if cfg.Store == nil {
		return engine.EngineResult{}, errors.New("loop: Config.Store is nil")
	}
	if cfg.Provider == nil {
		return engine.EngineResult{}, errors.New("loop: Config.Provider is nil")
	}
	if cfg.TaskID <= 0 {
		return engine.EngineResult{}, errors.New("loop: Config.TaskID must be a pre-created task id")
	}
	if cfg.WorkDir == "" {
		cfg.WorkDir, _ = os.Getwd()
	}
	if cfg.MaxRounds <= 0 {
		cfg.MaxRounds = DefaultMaxRounds
	}
	if cfg.AskPolicy == "" {
		cfg.AskPolicy = AskDeny
	}
	if cfg.SettleGrace <= 0 {
		cfg.SettleGrace = settleGrace
	}
	logf := cfg.Logf
	if logf == nil {
		logf = func(format string, args ...any) { fmt.Printf("[engine] "+format+"\n", args...) }
	}
	// Planner wake policy: explicit Config override wins, then the pack's
	// tuning, then the engine default (fixed). Anything unrecognized is
	// treated as fixed with a warning — pack validation rejects bad values
	// at load time; this only guards programmatically-built configs.
	if cfg.PlannerWakePolicy == "" {
		cfg.PlannerWakePolicy = cfg.Tuning.PlannerWakePolicy
	}
	switch cfg.PlannerWakePolicy {
	case "", WakePolicyFixed:
		cfg.PlannerWakePolicy = WakePolicyFixed
	case WakePolicyAdaptive:
	default:
		logf("unknown planner wake policy %q; using fixed", cfg.PlannerWakePolicy)
		cfg.PlannerWakePolicy = WakePolicyFixed
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	s := &state{
		cfg:       cfg,
		tuning:    tune(cfg.Tuning, cfg.PlannerWakePolicy, cfg.MaxIntentDuration),
		store:     cfg.Store,
		doneCh:    make(chan engine.DoneEvent, doneChannelSize),
		findingCh: make(chan findingNote, doneChannelSize),
		errCh:     make(chan error, 8),
		grace:     cfg.SettleGrace,
		cancel:    cancel,
		start:     time.Now(),
		logf:      logf,
		askPolicy: cfg.AskPolicy,
		work:      map[int64]*workExecution{},
		steerBox:  map[int64][]string{},
	}
	s.runCtx = ctx

	// Supervision handle: live for exactly the duration of the run. Unbound
	// on every exit path so a request arriving after Run returned fails
	// explicitly instead of touching dead state.
	if cfg.Control != nil {
		cfg.Control.bind(s)
		defer cfg.Control.unbind()
	}
	s.usage = NewUsageRecorder(cfg.Store, cfg.TaskID, s.emit, logf)

	// Usage tracking: every provider call the loop makes — planner and
	// worker sessions (role-tagged in their context, see WithRole) and the
	// judge prover (tagged judge below) — routes through the decorator,
	// which appends one usage ledger row and emits the usage Event per
	// model call. When a worker model override is resolved (pack roles[].model,
	// else ARTEX_WORKER_MODEL — see loop.WorkerModel), worker-role rows are
	// attributed to the model the manager's role router actually dispatched
	// them to; norma exposes no per-response model, so this role-side
	// attribution IS the per-call model record (documented in routing.go).
	workerModel := WorkerModel(cfg.Pack)
	if workerModel != "" {
		s.cfg.Provider = WithUsageTrackingRoles(cfg.Provider, cfg.Model, workerModel, s.recordUsage)
	} else {
		s.cfg.Provider = WithUsageTracking(cfg.Provider, cfg.Model, s.recordUsage)
	}

	// Artifacts directory: agents spill bulky outputs here (prompt tail).
	s.artifactsDir = cfg.ArtifactsDir
	if s.artifactsDir == "" {
		s.artifactsDir = filepath.Join(cfg.WorkDir, ".artex", fmt.Sprintf("task-%d", cfg.TaskID))
	}
	if err := os.MkdirAll(s.artifactsDir, 0o755); err != nil {
		return engine.EngineResult{}, fmt.Errorf("loop: creating artifacts dir: %w", err)
	}

	// Task context for prompts ({{.Task.Goal}} etc.); best-effort.
	if t, err := cfg.Store.GetTask(ctx, cfg.TaskID); err == nil {
		s.taskGoal = t.Goal
		s.taskDesc = t.Description
	}

	// Prover registry: provers.NewRegistry is strict — kinds without a
	// builtin implementation (manual/scheduled/custom) fail the whole
	// build, so filter to the builtin kinds first and journal the skips as
	// persistent task warnings (bug 11 fix: a pack relying on manual
	// approval must be able to see why its goals can never auto-prove,
	// not just read a log line). The judge kind shares the run's LLM
	// provider and resolves its rubric against the pack dir.
	buildable := make([]pack.ProverSpec, 0, len(cfg.Pack.Provers))
	for _, sp := range cfg.Pack.Provers {
		switch sp.Kind {
		case "command", "test-parser", "judge":
			buildable = append(buildable, sp)
		default:
			summary := fmt.Sprintf("prover %q (kind %s) skipped: kind %s has no builtin implementation; goals bound to it can never auto-prove (manual/approval-based acceptance needs a human or host runner)", sp.Name, sp.Kind, sp.Kind)
			s.proverSkips = append(s.proverSkips, fmt.Sprintf("%s (%s)", sp.Name, sp.Kind))
			s.warnTask(summary)
		}
	}
	reg, err := provers.NewRegistry(buildable,
		provers.WithArtifactsDir(s.artifactsDir),
		provers.WithTimeout(10*time.Minute),
		provers.WithProvider(withSessionRole(s.cfg.Provider, "judge")),
		// Judge model binding (bug 13 fix): a judge spec that explicitly
		// declares spec.Model["model"] gets a provider built for that model.
		// The host provider is reused when the declared model IS the host
		// model (usage tracking + role tagging stay on the shared path);
		// anything else resolves from the environment like the host did.
		provers.WithProviderForModel(func(model string) (llm.Provider, error) {
			if model == cfg.Model {
				return s.cfg.Provider, nil
			}
			return engine.ProviderFromEnv(model)
		}),
		provers.WithPackDir(cfg.PackDir))
	if err != nil {
		return engine.EngineResult{}, fmt.Errorf("loop: building prover registry: %w", err)
	}

	// One GraphTools per task; NotifyDone wakes the planner loop (edge
	// trigger), Provers plugs the pack-declared provers into prove_goal.
	gt, err := graphtools.Build(cfg.Pack, cfg.Store, cfg.TaskID, graphtools.Deps{
		NotifyDone:    s.notifyDone,
		NotifyFinding: s.notifyFinding,
		// Judge dedup (D4): Memoize wraps the registry so a re-prove with an
		// identical evidence set reuses the cached verdict (zero model calls)
		// and only evidence growth re-judges.
		Provers: &proverResolver{provers: provers.Memoize(reg), pack: cfg.Pack, logf: logf},
		// Phantom role-tool bindings warn per unresolved name (bug 3 fix)
		// into the same persistent warning ledger as the prover skips.
		Warn: func(format string, args ...any) {
			s.warnTask(fmt.Sprintf(format, args...))
		},
	})
	if err != nil {
		return engine.EngineResult{}, fmt.Errorf("loop: building graphtools: %w", err)
	}
	s.gt = gt

	// MCP pool (D1): pack-declared servers connect lazily — only when a
	// role's assembled toolset references them — and one connection is
	// shared across every session of the run. Connect failures are
	// journalled as warning rows and skip the server (ARTEX semantics);
	// they never fail the run. Teardown happens in complete (normal settle)
	// and here on every other exit path, so stdio children never outlive
	// the run.
	s.mcp = NewMCPPoolFor(cfg.Pack, cfg.UserMCPServers, func(format string, args ...any) { s.warnTask(fmt.Sprintf(format, args...)) }, logf)
	if cfg.MCPConnect != nil {
		s.mcp.connect = cfg.MCPConnect
	}
	defer s.mcp.Close()

	// Seed the origin goal (mirror of graphtools' origin fact): every task
	// has a top-level goal, and without at least one goal node the run can
	// never settle as goal_met — only as a goalless stop that verifies
	// nothing. The pack's goalTemplate supplies the default prover, so
	// autoProve can verify this goal exactly like any planner-set one.
	// Planner-created goals (set_goals) suppress the seed.
	if cfg.SeedOriginGoal && s.taskGoal != "" {
		if goals, err := cfg.Store.ListByKind(ctx, cfg.TaskID, "goal", 1); err == nil && len(goals) == 0 {
			payload := map[string]any{"criteria": s.taskGoal}
			if prover := cfg.Pack.Domain.Nodes.GoalTemplate.Prover; prover != "" {
				payload["prover"] = prover
			}
			if _, err := cfg.Store.AddNode(ctx, cfg.TaskID, "goal", payload, 0, "open", "origin"); err != nil {
				logf("seeding origin goal: %v", err)
			} else {
				logf("seeded origin goal: %s", textutil.TruncRunes(s.taskGoal, 120))
			}
		}
	}

	if err := cfg.Store.SetTaskStatus(ctx, cfg.TaskID, "running"); err != nil {
		// Bug 6 fix (start site): a failed status write would leave the task
		// visually "open" while the engine plans over it. Journal the failure
		// as an error row and fail the run BEFORE any session runs — at this
		// point no workers exist yet, so returning is clean.
		s.journalError(ctx, fmt.Sprintf("setting task status running: %v", err))
		return engine.EngineResult{}, fmt.Errorf("loop: setting task status running: %w", err)
	}

	// Workers: N goroutines claiming from the frontier (CAS; first success
	// wins). They exit when the run context is cancelled.
	ws := newWorkerSet()
	s.workers = ws
	ws.start(s.tuning.workers)
	for i := 0; i < s.tuning.workers; i++ {
		go func(n int) {
			defer ws.finish()
			s.workerLoop(ctx, fmt.Sprintf("worker-%d", n))
		}(i)
	}
	// Journal the spawn: the activity trail should show the pool came up
	// (and at what size), not start mid-story with the first claim.
	spawnSummary := fmt.Sprintf("worker pool started: %d workers", s.tuning.workers)
	if id, err := cfg.Store.AppendActivity(ctx, cfg.TaskID, 0, "engine", "result", "", spawnSummary, ""); err != nil {
		s.logf("pool spawn activity: %v", err)
	} else {
		s.emit(Event{
			ID: id, TaskID: cfg.TaskID, TS: time.Now(),
			Kind: EventResult, Worker: "engine", Summary: spawnSummary,
		})
	}

	res, rerr := s.plannerLoop(ctx)

	// Backstop: complete() already cancelled the workers under a named
	// cause, waited the settle grace, and swept leftover running intents;
	// this bounds any path that ever returns without completing.
	cancel(completionCause(res.Reason, rerr))
	waitTimeout(s.workers, s.grace, logf)
	return res, rerr
}

// workerSet tracks the worker pool. done is closed by the LAST worker to
// exit, so the bounded wait below is a plain select with no monitor
// goroutine of its own — a timed-out wait leaves nothing behind, and
// repeated runs whose workers are stuck in ctx-ignoring tools accumulate
// only the stuck workers themselves (the old sync.WaitGroup + wg.Wait()
// monitor leaked one blocked goroutine per Run).
type workerSet struct {
	mu   sync.Mutex
	live int
	// busy counts workers currently holding a claimed (state=running)
	// intent — the in-memory "someone is mid-intent" signal the adaptive
	// planner wake policy reads (busyUp/busyDown bracket runIntent).
	busy int
	done chan struct{}
}

func newWorkerSet() *workerSet {
	return &workerSet{done: make(chan struct{})}
}

// busyUp marks a worker as holding a claimed intent. Called on the worker
// goroutine right after a successful claim, before runIntent.
func (ws *workerSet) busyUp() {
	ws.mu.Lock()
	ws.busy++
	ws.mu.Unlock()
}

// busyDown releases the claim hold (after runIntent returns).
func (ws *workerSet) busyDown() {
	ws.mu.Lock()
	ws.busy--
	ws.mu.Unlock()
}

// busyCount reports how many workers currently hold a claimed intent.
func (ws *workerSet) busyCount() int {
	if ws == nil {
		return 0
	}
	ws.mu.Lock()
	defer ws.mu.Unlock()
	return ws.busy
}

// start registers n workers before any of them is spawned.
func (ws *workerSet) start(n int) {
	ws.mu.Lock()
	ws.live += n
	ws.mu.Unlock()
}

// finish is each worker's exit path; the last one closes done.
func (ws *workerSet) finish() {
	ws.mu.Lock()
	ws.live--
	last := ws.live == 0
	ws.mu.Unlock()
	if last {
		close(ws.done)
	}
}

// waitTimeout waits up to d for the worker pool to drain, reporting whether
// it did. A worker stuck in a ctx-ignoring tool is abandoned rather than
// hanging the run; because ws.done is closed by the exiting worker itself,
// the abandoned wait leaves no goroutine behind.
func waitTimeout(ws *workerSet, d time.Duration, logf func(string, ...any)) bool {
	if ws == nil {
		return true
	}
	select {
	case <-ws.done:
		return true
	case <-time.After(d):
		logf("workers did not settle within %s; abandoning", d)
		return false
	}
}

func completionCause(reason engine.TerminalReason, rerr error) error {
	if rerr != nil {
		return rerr
	}
	switch reason {
	case engine.TerminalGoalMet:
		return AbortGoalMet
	case engine.TerminalMaxTurns:
		return AbortMaxRounds
	case engine.TerminalStopped:
		return AbortGoalless
	case engine.TerminalBudgetExhausted:
		return AbortBudgetExhausted
	}
	return nil
}

// budgetExceeded reports whether the run's token budget
// (Tuning.BudgetTokens) is configured and fully spent. Budget accounting
// lives in recordUsage (the usage decorator's emit path — it sees every
// completed model call); enforcement: claimAndRun bars new claims,
// wake() suspends the stall floor and settles budget_exhausted.
func (s *state) budgetExceeded() bool {
	limit := s.cfg.Tuning.BudgetTokens
	return limit > 0 && s.budgetSpent.Load() >= int64(limit)
}

// notifyDone is the graphtools Deps.NotifyDone callback: buffered,
// non-blocking send; the planner loop drains it with a debounce window.
func (s *state) notifyDone(ev engine.DoneEvent) {
	select {
	case s.doneCh <- ev:
	default:
		s.logf("done channel full; dropping DoneEvent for intent #%d", ev.IntentID)
	}
}

// notifyFinding is the graphtools Deps.NotifyFinding callback: a mid-flight
// report_finding from a running worker. Buffered, non-blocking send; the
// planner loop drains it as an edge-triggered wake (overflow is dropped with
// a log line).
func (s *state) notifyFinding(intentID int64, summary string) {
	select {
	case s.findingCh <- findingNote{intentID: intentID, summary: summary}:
	default:
		s.logf("finding channel full; dropping finding from intent #%d", intentID)
	}
}

// queueFinding parks a finding note for the next planner wake message.
// Called from the planner loop's finding branch only — single goroutine, no
// lock needed.
func (s *state) queueFinding(f findingNote) {
	s.findings = append(s.findings, f)
	s.logf("finding from intent #%d: %s", f.intentID, textutil.TruncRunes(f.summary, 120))
}

// takeFindings drains the pending findings (single consumer).
func (s *state) takeFindings() []findingNote {
	if len(s.findings) == 0 {
		return nil
	}
	out := s.findings
	s.findings = nil
	return out
}

// failInfra records a worker infrastructure failure (prompt render, tool
// wiring). Every failure is logged HERE — not only the one the planner
// drains — because errCh has a fixed buffer and the planner aborts on the
// first error it receives: any further failure would vanish silently. A
// failure that found no buffer room is additionally counted and reported
// on the settle line (infra_errors_dropped), so a drop is never invisible.
func (s *state) failInfra(err error) {
	s.logf("infrastructure failure: %v", err)
	select {
	case s.errCh <- err:
		return
	default:
	}
	n := s.droppedErrs.Add(1)
	s.logf("error channel full; infrastructure error #%d never reached the planner (surfaced on the settle line)", n)
}

// rearmHeartbeat drains and resets the heartbeat timer. Used after every
// wake and after a skipped adaptive heartbeat tick.
func rearmHeartbeat(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}

// workerActive reports whether the store reports any active intent (open,
// running, or paused). Primary signal is the in-memory busy counter
// (workerSet brackets runIntent) — which IS running-only; when it reads
// zero the store is consulted, closing the claim→counter race window and
// covering open (pending dispatch) and paused (user-held) intents outside
// the busy counter's view.
func (s *state) workerActive(ctx context.Context) bool {
	if s.workers.busyCount() > 0 {
		return true
	}
	active, err := s.store.HasActiveIntent(ctx, s.cfg.TaskID)
	return err == nil && active
}

// plannerLoop is the event-driven wake loop: seed round at entry, then edge
// (DoneEvent) with debounce drain and heartbeat fallback.
func (s *state) plannerLoop(ctx context.Context) (result engine.EngineResult, err error) {
	// Panic containment: a panicking planner session (provider, hook, tool)
	// must abort the run cleanly — surfaced as an infra error through Run's
	// normal error path — not unwind into the server process.
	defer func() {
		if r := recover(); r != nil {
			s.logf("planner: PANIC recovered: %v", r)
			infErr := fmt.Errorf("loop: planner panic recovered: %v", r)
			s.failInfra(infErr)
			// Settle the task like every other terminal path (the wake
			// infra branch): without complete() the store keeps
			// status='running' with unswept intents, and boot recovery
			// would treat the dead run as in-flight forever (code-review
			// finding on the v1.0.0 hardening).
			result, err = s.complete(context.WithoutCancel(ctx), engine.TerminalError, "failed", AbortEngineError), infErr
		}
	}()
	heartbeat := time.NewTimer(s.tuning.heartbeat)
	defer heartbeat.Stop()

	var pending []engine.DoneEvent
	rounds := 0

	// Seed round: a fresh task has no events and no heartbeat due, so the
	// first wake happens here, unconditionally.
	if done, res, rerr := s.wake(ctx, nil, true, &rounds); done {
		return res, rerr
	}

	for {
		var events []engine.DoneEvent
		select {
		case <-ctx.Done():
			cause := context.Cause(ctx)
			return s.complete(ctx, reasonForCause(cause), statusForReason(reasonForCause(cause)), nil), nil
		case err := <-s.errCh:
			// A worker hit an infrastructure failure (prompt render, tool
			// wiring): abort the run as failed rather than idling. The error
			// itself was already logged where it occurred (failInfra — every
			// failure, delivered or dropped).
			s.logf("aborting run on worker infrastructure failure")
			return s.complete(ctx, engine.TerminalError, "failed", AbortEngineError), fmt.Errorf("loop: %v", err)
		case ev := <-s.doneCh:
			pending = append(pending, ev)
			// Debounce: coalesce the burst of completions into one round
			// (fixed window from drain start).
			timer := time.NewTimer(s.tuning.debounce)
		drain:
			for {
				select {
				case ev := <-s.doneCh:
					pending = append(pending, ev)
				case <-timer.C:
					break drain
				case <-ctx.Done():
					timer.Stop()
					cause := context.Cause(ctx)
					return s.complete(ctx, reasonForCause(cause), statusForReason(reasonForCause(cause)), nil), nil
				}
			}
			events = pending
			pending = nil
		case <-heartbeat.C:
			// Adaptive wake policy: a heartbeat tick landing while at least
			// one worker holds a claimed intent has no new state to plan
			// over (nothing completed since the last wake) — skip the wake
			// entirely and re-arm. Edge-triggered wakes (done events above,
			// hints below) are never suppressed, and when NOTHING is running
			// the tick falls through to a normal wake — which is precisely
			// the hard-floor anti-stall condition (open goal + no active
			// intent), so stall safety is preserved by construction.
			if s.tuning.plannerWakePolicy == WakePolicyAdaptive && s.workerActive(ctx) {
				s.logf("adaptive planner wake policy: worker mid-intent; skipping heartbeat wake")
				rearmHeartbeat(heartbeat, s.tuning.heartbeat)
				continue
			}
			events = nil
		case f := <-s.findingCh:
			// Mid-flight finding: an edge-triggered wake like done events and
			// hints — the adaptive policy never suppresses it (it only gates
			// the heartbeat case above). Drain everything already queued,
			// then wake with no done events; the pending notes reach the
			// planner as "FINDING (mid-flight from intent #X)" lines.
			s.queueFinding(f)
			for {
				select {
				case more := <-s.findingCh:
					s.queueFinding(more)
					continue
				default:
				}
				break
			}
			events = nil
		case ev := <-s.cfg.Hints:
			// Human hint: a wake trigger alongside done events and the
			// heartbeat. Drain everything already queued, then wake with no
			// done events — the pending texts reach the planner as
			// "HUMAN HINT: <text>" lines in the wake message.
			s.queueHint(ev.Text)
			for {
				select {
				case more := <-s.cfg.Hints:
					s.queueHint(more.Text)
					continue
				default:
				}
				break
			}
			events = nil
		}

		rearmHeartbeat(heartbeat, s.tuning.heartbeat)

		done, res, rerr := s.wake(ctx, events, false, &rounds)
		if done {
			return res, rerr
		}
	}
}

// wake runs one planner round (or settles the task without one).
func (s *state) wake(ctx context.Context, events []engine.DoneEvent, first bool, rounds *int) (bool, engine.EngineResult, error) {
	// 1. Goal check first: a fully-met goal graph settles the task no
	// matter what fired this wake (also guards the goalless branch below
	// from misreading met goals as "no open goal").
	if met, gm, gt, err := s.gt.GoalMet(ctx); err != nil {
		s.logf("goal check: %v", err)
	} else if met && gt > 0 {
		s.logf("all goals met (%d/%d)", gm, gt)
		return true, s.complete(ctx, engine.TerminalGoalMet, "done", AbortGoalMet), nil
	}

	// 2. Goalless branch: no open goal at all. On the very
	// first wake we still force one planner round (the seed round — the
	// planner turns the task description into goals/intents).
	active, activeErr := s.store.HasActiveIntent(ctx, s.cfg.TaskID)
	openGoal, goalErr := s.store.HasOpenGoal(ctx, s.cfg.TaskID)
	if activeErr != nil || goalErr != nil {
		// A transient store error must never read as "nothing left" — that
		// settles tasks with live work as goalless (repo-audit self-campaign
		// finding). Treat the state as active and wait for the next wake.
		s.logf("wake state probe failed (active: %v, goal: %v); treating state as active", activeErr, goalErr)
		active, openGoal = true, true
	}
	if !first && !openGoal && !active {
		return true, s.complete(ctx, engine.TerminalStopped, "done", AbortGoalless), nil
	}

	// 3. Round budget.
	if *rounds >= s.cfg.MaxRounds {
		s.logf("planner round budget (%d) exhausted", s.cfg.MaxRounds)
		return true, s.complete(ctx, engine.TerminalMaxTurns, "stopped", AbortMaxRounds), nil
	}

	// 4. Budget exhaustion (tuning.budgetTokens): claims are already barred
	// (claimAndRun), so with nothing running the only remaining spend is
	// planner rounds. Give the planner exactly ONE prove-or-wrap-up round
	// (spending on verification is the point — an already-provable goal may
	// still settle goal_met), then settle with the distinct
	// budget_exhausted reason instead of idling on the heartbeat. The hard
	// stall floor below is suspended for that round: forcing new intents
	// against an exhausted budget is precisely what the budget exists to
	// prevent (documented tradeoff — planner dispatch enforcement is
	// prompt-level only).
	exhausted := s.budgetExceeded()
	if exhausted && openGoal && !active && s.budgetWrapDone {
		s.logf("token budget exhausted (%d of %d tokens spent); settling",
			s.budgetSpent.Load(), s.cfg.Tuning.BudgetTokens)
		return true, s.complete(ctx, engine.TerminalBudgetExhausted, statusForReason(engine.TerminalBudgetExhausted), AbortBudgetExhausted), nil
	}
	if exhausted && openGoal && !active && !s.budgetWrapPending && !s.budgetWrapDone {
		s.budgetWrapPending = true // the round below is the prove-or-wrap-up round
	}

	// 5. Hard floor: goal still open, nothing running or queued → the task
	// is stalled; the planner MUST emit an intent this round — unless the
	// budget is exhausted, which suspends the floor (see above).
	stalled := openGoal && !active && !exhausted

	// 6. Run the round.
	*rounds++
	roundSummary := fmt.Sprintf("planner round %d (%s)", *rounds, wakeSource(events, stalled))
	if id, err := s.store.AppendActivity(ctx, s.cfg.TaskID, 0, "planner", "round", "", roundSummary, ""); err != nil {
		s.logf("round activity: %v", err)
	} else {
		s.emit(Event{
			ID: id, TaskID: s.cfg.TaskID, TS: time.Now(),
			Kind: EventRound, Worker: "planner", Summary: roundSummary,
		})
	}
	if err := s.runPlannerRound(ctx, events, stalled); err != nil {
		if ctx.Err() != nil {
			return true, s.complete(ctx, reasonForCause(context.Cause(ctx)), statusForReason(reasonForCause(context.Cause(ctx))), nil), nil
		}
		if isInfra(err) {
			// Session construction failed (prompt render, tool wiring): this
			// is an engine bug or misconfiguration — fail the task instead of
			// settling it as a normal stop.
			s.logf("planner round %d infrastructure failure: %v", *rounds, err)
			return true, s.complete(ctx, engine.TerminalError, "failed", AbortEngineError), fmt.Errorf("loop: planner round %d failed: %w", *rounds, err)
		}
		// Provider/API-level errors stay round-level: the next wake (edge or
		// heartbeat) retries.
		s.logf("planner round %d failed: %v", *rounds, err)
	}

	// 6.5 Cold-graph digesting (wave-2): fold the oldest facts beyond the
	// overview's fact window into digest nodes so the capped windows never
	// silently hide history. Loop-owned (folding writes state) and
	// deterministic — graphtools.FoldColdFacts is a no-op below the fold
	// threshold (facts_total <= caps.facts + DigestBatchSize) and once the
	// beyond-window tail is fully digested, so small graphs — e.g. the soak's
	// single evidence fact — are untouched. A fold failure is maintenance
	// breakage, never planning breakage: log and continue; the next wake
	// retries.
	if fold, err := s.gt.FoldColdFacts(ctx, int64(*rounds)); err != nil {
		s.logf("digest fold failed: %v", err)
	} else if fold.Folded > 0 {
		s.logf("digest fold: archived %d facts into digest #%d", fold.Folded, fold.DigestID)
		summary := fmt.Sprintf("cold-graph digest: archived facts #%d…#%d into digest #%d (%d facts, round %d)",
			fold.FromID, fold.ToID, fold.DigestID, fold.Folded, *rounds)
		if id := s.appendActivityRow(ctx, fold.DigestID, "engine", EventDigest, "", summary, ""); id != 0 {
			s.emit(Event{
				ID: id, TaskID: s.cfg.TaskID, TS: time.Now(),
				Kind: EventDigest, Worker: "engine", NodeID: fold.DigestID, Summary: summary,
			})
		}
	}

	// 7. Post-round settle check: goal met → done (also the wrap-up round's
	// proving outcome); planner added nothing and nothing is running →
	// goalless done (avoids idling until the next heartbeat just to notice
	// the frontier drained); budget exhausted and the wrap-up round has run
	// → budget_exhausted.
	if met, gm, gt, err := s.gt.GoalMet(ctx); err == nil && met && gt > 0 {
		s.logf("all goals met after round %d (%d/%d)", *rounds, gm, gt)
		return true, s.complete(ctx, engine.TerminalGoalMet, "done", AbortGoalMet), nil
	}
	active, activeErr = s.store.HasActiveIntent(ctx, s.cfg.TaskID)
	openGoal, goalErr = s.store.HasOpenGoal(ctx, s.cfg.TaskID)
	if activeErr != nil || goalErr != nil {
		s.logf("wake state probe failed (active: %v, goal: %v); treating state as active", activeErr, goalErr)
		active, openGoal = true, true
	}
	if !openGoal && !active {
		return true, s.complete(ctx, engine.TerminalStopped, "done", AbortGoalless), nil
	}
	if s.budgetExceeded() && openGoal && !active {
		if s.budgetWrapPending {
			// The round that just ran WAS the prove-or-wrap-up round.
			s.budgetWrapPending = false
			s.budgetWrapDone = true
			s.logf("token budget exhausted (%d of %d tokens spent); settling",
				s.budgetSpent.Load(), s.cfg.Tuning.BudgetTokens)
			return true, s.complete(ctx, engine.TerminalBudgetExhausted, statusForReason(engine.TerminalBudgetExhausted), AbortBudgetExhausted), nil
		}
		// Spend landed mid-round (the round's own call, or a worker's): the
		// next wake is the wrap-up round.
		s.budgetWrapPending = true
	}
	return false, engine.EngineResult{}, nil
}

func wakeSource(events []engine.DoneEvent, stalled bool) string {
	switch {
	case len(events) > 0:
		return fmt.Sprintf("edge, %d done event(s)", len(events))
	case stalled:
		return "stalled"
	default:
		return "heartbeat/startup"
	}
}

// complete settles the task: cancels workers (via the run context cause),
// gives them a bounded grace to land finishable intents, sweeps any intent
// still `running` to `stopped`, THEN persists the terminal status and
// assembles the result from graphtools counts + store queries.
func (s *state) complete(ctx context.Context, reason engine.TerminalReason, status string, cause error) engine.EngineResult {
	s.cancel(cause)
	// Settle grace: cancelled workers get a short window to finish intents
	// they can still land (a worker between turns settles its intent
	// normally through this window). Bounded: a worker stuck in a
	// ctx-ignoring tool must not hang the run.
	if s.workers != nil {
		waitTimeout(s.workers, s.grace, s.logf)
	}
	// Sweep before the task is marked done: after the grace there is no
	// worker left that could progress a running intent, so leaving it
	// `running` would make the trail claim work is in flight on a finished
	// task. Paused intents are swept too: on a settled task nothing can ever
	// resume them again, so leaving them `paused` would strand an
	// unresumable, forever-active intent (HasActiveIntent).
	s.sweepRunningIntents()
	s.sweepPausedIntents()
	// Workers have settled (or been abandoned): tear down the run's MCP
	// connections now rather than at Run's defer — a stdio child is killed
	// the moment nothing can still call it.
	s.mcp.Close()
	qctx := context.WithoutCancel(ctx) // queries outlive the cancelled run context
	// Bug 6 fix (settle site): the run is already terminal and its result
	// assembled — returning an error here would discard good work, so the
	// failure is journaled as an error activity row, logged, and named on
	// the settle line instead. (The caller-visible error stays reserved for
	// infrastructure failures that abort the run, like the start site.)
	statusErr := s.store.SetTaskStatus(qctx, s.cfg.TaskID, status)
	if statusErr != nil {
		s.journalError(qctx, fmt.Sprintf("setting task status %s at settle: %v", status, statusErr))
	}
	res := engine.EngineResult{
		TaskID:   s.cfg.TaskID,
		Reason:   reason,
		Duration: time.Since(s.start),
	}
	if _, gm, gt, err := s.gt.GoalMet(qctx); err == nil {
		res.GoalsMet, res.GoalsTotal = gm, gt
	}
	wc := s.gt.WriteCounts()
	res.Facts, res.Findings = wc.Facts, wc.Findings
	if intents, err := s.store.ListByKind(qctx, s.cfg.TaskID, "intent", 1000); err == nil {
		for _, in := range intents {
			switch in.State {
			case "done":
				res.IntentsDone++
			case "blocked", "exhausted", "stopped":
				res.IntentsFailed++
			}
		}
	}
	if reason == engine.TerminalBudgetExhausted {
		// Budget journal: the ledger must state what the run spent against
		// its limit (the accounting rule: reported input+output; calls with
		// unreported input contribute output only).
		spent := s.budgetSpent.Load()
		summary := fmt.Sprintf("token budget exhausted: spent %d of %d tokens (reported input+output; calls with unreported input count output only)", spent, s.cfg.Tuning.BudgetTokens)
		if id := s.appendActivityRow(qctx, 0, "engine", EventResult, "", summary, ""); id != 0 {
			s.emit(Event{ID: id, TaskID: s.cfg.TaskID, TS: time.Now(), Kind: EventResult, Worker: "engine", Summary: summary})
		}
	}
	settle := fmt.Sprintf("task %d settled: reason=%s status=%s intents done=%d failed=%d facts=%d findings=%d infra_errors_dropped=%d in %s",
		s.cfg.TaskID, reason, status, res.IntentsDone, res.IntentsFailed, res.Facts, res.Findings, s.droppedErrs.Load(), res.Duration)
	if limit := s.cfg.Tuning.BudgetTokens; limit > 0 {
		settle += fmt.Sprintf("; budget spent=%d/%d tokens", s.budgetSpent.Load(), limit)
	}
	if statusErr != nil {
		settle += fmt.Sprintf("; task status write FAILED: %v (task left in its previous status)", statusErr)
	}
	if len(s.proverSkips) > 0 {
		settle += fmt.Sprintf("; provers skipped: %s", strings.Join(s.proverSkips, ", "))
	}
	s.logf("%s", settle)
	return res
}

// sweepRunningIntents CASes every intent still in state `running` to
// `stopped` (no new state). Called
// from complete after the worker pool has been cancelled and its settle
// grace expired: a `running` intent at this point belongs to a worker that
// will never return (cancelled mid-intent, or stuck in a ctx-ignoring
// tool), and leaving it `running` strands the trail with phantom in-flight
// work. Each sweep is logged and journalled to the activity log. CAS (not a
// blind write) so an intent a worker lands concurrently in the grace window
// is left untouched.
func (s *state) sweepRunningIntents() {
	qctx := context.WithoutCancel(context.Background()) // outlives the cancelled run context
	intents, err := s.store.ListByKind(qctx, s.cfg.TaskID, "intent", 1000)
	if err != nil {
		s.logf("sweep: listing intents: %v", err)
		return
	}
	for _, in := range intents {
		if in.State != "running" {
			continue
		}
		ok, err := s.store.CompareAndSetIntentState(qctx, s.cfg.TaskID, in.ID, "running", "stopped")
		if err != nil {
			s.logf("sweep: intent #%d running→stopped: %v", in.ID, err)
			continue
		}
		if !ok {
			continue // a worker landed it during the grace window after all
		}
		s.logf("sweep: intent #%d (%s) running→stopped: worker did not settle before task completion", in.ID, nodeSummary(in))
		sweepSummary := fmt.Sprintf("intent #%d swept running→stopped at task settle", in.ID)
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

// queueHint parks a human hint text for the next planner wake message
// (plannerWakeMessage drains it). Called from the planner loop's Hints
// branch only — single goroutine, no lock needed.
func (s *state) queueHint(text string) {
	if text == "" {
		return
	}
	s.hints = append(s.hints, text)
	s.logf("hint received: %s", textutil.TruncRunes(text, 120))
}

// takeHints drains the pending hints (single consumer).
func (s *state) takeHints() []string {
	if len(s.hints) == 0 {
		return nil
	}
	out := s.hints
	s.hints = nil
	return out
}

// reasonForCause maps a cancellation cause to a terminal reason.
func reasonForCause(err error) engine.TerminalReason {
	if errors.Is(err, context.DeadlineExceeded) {
		return engine.TerminalTimeout
	}
	var ab *AbortCause
	if errors.As(err, &ab) {
		switch ab.Code {
		case AbortGoalMet.Code:
			return engine.TerminalGoalMet
		case AbortMaxRounds.Code:
			return engine.TerminalMaxTurns
		case AbortBudgetExhausted.Code:
			return engine.TerminalBudgetExhausted
		case "engine_error":
			return engine.TerminalError
		}
	}
	// A bare cancellation (host cancelled the parent context without a
	// named cause) is an INTERRUPTION, not a completion — distinct status
	// downstream so it is never recorded as "done" (repo-audit finding).
	if errors.Is(err, context.Canceled) {
		return engine.TerminalInterrupted
	}
	return engine.TerminalStopped
}

func statusForReason(reason engine.TerminalReason) string {
	switch reason {
	case engine.TerminalGoalMet, engine.TerminalStopped:
		return "done"
	case engine.TerminalError, engine.TerminalTimeout:
		return "failed"
	case engine.TerminalInterrupted:
		// Externally interrupted: not success ("done"), not failure — the
		// campaign can be resumed (boot recovery / explicit resume).
		return "stopped"
	default:
		// budget_exhausted and anything unrecognized: "stopped" — the run
		// ended by policy, not by success or failure.
		return "stopped"
	}
}

// --- prover resolution adapter ------------------------------------------------
//
// graphtools.ProverRunner.Run carries no prover name; the goal's payload
// (or the pack goalTemplate default) names it. proverResolver bridges the
// two against a named-prover runner built from the pack's builtin-runnable
// specs (kind command | test-parser | judge) — a *provers.Registry wrapped
// in provers.Memoize for the judge dedup (D4).

// namedProverRunner runs a prover resolved by name. Satisfied by both
// *provers.Registry and *provers.MemoRegistry.
type namedProverRunner interface {
	Run(ctx context.Context, name string, taskID int64, goal engine.Node, evidence []engine.Node) (bool, string, error)
}

type proverResolver struct {
	provers namedProverRunner
	pack    *pack.Pack
	logf    func(format string, args ...any)
}

// Run resolves the goal's prover name and executes it.
func (r *proverResolver) Run(ctx context.Context, taskID int64, goal engine.Node, evidence []engine.Node) (bool, string, error) {
	name, _ := goal.Payload["prover"].(string)
	if name == "" {
		name = r.pack.Domain.Nodes.GoalTemplate.Prover
	}
	if name == "" {
		return false, "goal declares no prover and the pack has no goalTemplate.prover default; cannot measure acceptance", nil
	}
	return r.provers.Run(ctx, name, taskID, goal, evidence)
}

// --- pack tools ----------------------------------------------------------

// assembleSession renders nothing itself: it runs the shared role assembly
// (pack cli/mcp tools, deferred disclosure, skills) over the role's graph
// tools and folds the result into opts. A collision (two tools resolving to
// one name) is an infrastructure error — the caller aborts the run.
func (s *state) assembleSession(ctx context.Context, role pack.RoleSpec, graphTools []tool.CoreTool, opts *agentcore.Options) error {
	asm := NewSessionAssembler(s.cfg.Pack, s.cfg.PackDir, role, s.mcp,
		&GuardPolicy{inner: s.runPolicy()}, s.cfg.WorkDir, s.logf)
	assembled, err := asm.Assemble(ctx, graphTools)
	if err != nil {
		return infraWrap(err)
	}
	assembled.Apply(opts)
	return nil
}

func roleMatches(roleList []string, role string) bool {
	if len(roleList) == 0 {
		return true
	}
	for _, r := range roleList {
		if r == role {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// cliTool wraps one pack ToolSpec (kind:cli) as a norma CoreTool: fixed
// command from the spec, optional "args" array appended, run in the agents'
// working directory, output captured and size-bounded via tool.Capture.
// Guard rules (policy) govern the call: allow passes, deny replies with the
// rule's reason, ask denies headless or blocks on a persisted approval.
func cliTool(spec pack.ToolSpec, policy *guardPolicy, workDir string, logf func(string, ...any)) tool.CoreTool {
	schema := spec.Schema
	if schema == nil {
		schema = map[string]any{
			"type": "object",
			"properties": map[string]any{
				"args": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string"},
					"description": "extra arguments appended to the fixed command",
				},
			},
		}
	}
	timeout := time.Duration(spec.TimeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 120 * time.Second
	}
	readOnly := spec.ReadOnly != nil && *spec.ReadOnly
	return tool.Build(tool.Spec{
		Name:        spec.Name,
		Description: spec.Description,
		Prompt:      spec.Description,
		Schema:      schema,
		ReadOnly:    func(json.RawMessage) bool { return readOnly },
		Permissions: func(ctx context.Context, in json.RawMessage, _ permission.Context) permission.Decision {
			return policy.decide(ctx, spec.Name, in)
		},
		Run: func(ctx context.Context, in json.RawMessage, tc *tool.ToolContext) (tool.Result, error) {
			var parsed struct {
				Args []string `json:"args"`
			}
			if len(in) > 0 {
				if err := json.Unmarshal(in, &parsed); err != nil {
					return tool.Errorf(fmt.Sprintf("invalid input: %v", err)), nil
				}
			}
			argv := append(append([]string{}, spec.Command...), parsed.Args...)
			dir := workDir
			if tc != nil && tc.WorkingDir != "" {
				dir = tc.WorkingDir
			}
			if spec.Workdir != "" {
				dir = filepath.Join(dir, filepath.FromSlash(spec.Workdir))
			}
			out, runErr := runCommand(ctx, argv, dir, timeout)
			text := out
			if runErr != nil {
				text += "\n[exit] " + runErr.Error()
				return tool.Errorf(tool.Capture(tc, text)), nil
			}
			return tool.Text(tool.Capture(tc, text)), nil
		},
	})
}

// --- shared helpers ----------------------------------------------------------

// runCommand executes argv in dir with a timeout, capturing combined output.
// The error (when non-nil) carries the exit status; output is returned
// separately either way.
func runCommand(ctx context.Context, argv []string, dir string, timeout time.Duration) (string, error) {
	if len(argv) == 0 {
		return "", errors.New("empty command")
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(cctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	cmd.Env = os.Environ()
	runErr := cmd.Run()
	out := buf.String()
	if runErr != nil {
		return out, fmt.Errorf("%w (dir=%s)", runErr, dir)
	}
	return out, nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// nodeSummary extracts an intent's one-line summary from its payload.
func nodeSummary(n engine.Node) string {
	if s, ok := n.Payload["summary"].(string); ok && s != "" {
		return s
	}
	if s, ok := n.Payload["title"].(string); ok && s != "" {
		return s
	}
	if len(n.Payload) > 0 {
		if b, err := json.Marshal(n.Payload); err == nil {
			return textutil.TruncRunes(string(b), 200)
		}
	}
	return "?"
}
