// chat.go: the HITL main role. One chat turn per POST /api/chat: a fresh
// agentcore session over the pack's main-role tools — assembled by the SAME
// engine/loop assembly pass the planner and worker sessions use (graph
// tools, pack cli/mcp tools over a per-turn MCP pool, deferred disclosure,
// skills), plus the norma built-ins wrapped in the pack's guard policy, and
// token-usage tracking into the same usage ledger the engine writes (bug
// 2/7 parity).
//
// Conversation continuity is carried by a per-task message history built
// from the persisted main transcript (activity rows worker="main", kinds
// user|result — the same rows the SSE chat stream renders). Fresh session
// per turn, last MaxChatHistoryTurns turns of context; durable context lives
// in the reasoning graph, which the main tools read. Because every turn is a
// new session with a fresh UnlockSet, the transcript's Skill tool_use rows
// are replayed before the prompt so skills invoked on prior turns unlock
// their MCP tools again (SeedUnlockFromHistory).
//
// Both the human turn and the assistant reply are journalled as activity
// rows and emitted through the manager fan-out, so the chat stream (and the
// task transcript) shows the conversation with the same ids the ledger has.
// Tool traffic is journalled too (tool_use/tool_result rows) — that is what
// makes the skill replay possible and gives the transcript parity with
// engine sessions.
package manager

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"

	"github.com/artex-anything/artex-anything/engine/graphtools"
	"github.com/artex-anything/artex-anything/engine/guard"
	"github.com/artex-anything/artex-anything/engine/loop"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/textutil"
	"github.com/artex-anything/artex-anything/pack"
)

// MaxChatHistoryTurns bounds how many prior main-transcript turns are fed
// into a fresh session's input (verbatim, in order; older durable context
// lives in the graph, which the main tools can read).
const MaxChatHistoryTurns = 20

// chatMaxTurns bounds one chat session when the pack main role declares no
// MaxTurns (a HITL reply must not wander into a long autonomous run).
const chatMaxTurns = 12

// defaultMainPrompt is the built-in main-role system prompt when the pack
// declares none.
const defaultMainPrompt = `You are the {{.Pack.Name}} main assistant (role {{.Role}}) — the human-in-the-loop
counterpart of an autonomous exploration run over this domain pack. The human
talks to you directly; you can see and write the reasoning graph.

Current time: {{.Now}}

Working rules:
- Answer the human's question directly and concisely.
- Use the graph tools to record durable facts the run should know, to add goals
  or intents when the human steers the work, and to read the current state.
- Be honest about what the graph actually contains; never invent findings.`

// resumeContractBlock is appended to EVERY main-chat system prompt after the
// rendered body (default OR pack-supplied). It is engine-owned on purpose:
// the auto-resume trigger keys on set_goals/add_intent tool calls, so the
// contract must reach the model regardless of what a pack's main prompt
// happens to say.
const resumeContractBlock = `

## New work on a settled task
- When the human requests NEW work and the task has already settled (its run
  finished), bring the work to the GRAPH: call set_goals for each new outcome
  (with acceptance criteria the pack provers can verify) and add_intent for
  the first concrete steps (batch independent steps in one call). After your
  reply the engine resumes the run automatically and the planner takes over
  from the graph — no further action needed.
- Do NOT write instruction files to disk expecting the planner to read them:
  the planner reads the graph, not the workspace. Without set_goals the
  engine will NOT resume — intent-only writes settle immediately because the
  met-goal graph settles regardless of open intents.
- While a run is live, steer it with steer_work / kill_work and the planner
  hint channel instead; goals/intents written during a live run are steering,
  not a restart.`

// chatPromptData mirrors the engine loop's prompt template fields so pack
// prompts written for the loop render identically here.
type chatPromptData struct {
	Now          string
	Role         string
	ArtifactsDir string
	Task         struct {
		ID          int64
		Goal        string
		Description string
	}
	Pack struct {
		Name    string
		Version string
	}
}

// Chat appends the human turn to the main transcript and runs one main-role
// session in a goroutine; the assistant reply is journalled as activity rows
// (worker="main") and emitted on the fan-out. Returns after the human turn
// is persisted; session errors land as error rows on the same transcript.
func (m *Manager) Chat(taskID int64, text string) error {
	if strings.TrimSpace(text) == "" {
		return errors.New("manager: empty chat message")
	}
	packName, err := m.packOf(taskID)
	if err != nil {
		return err
	}
	if _, err := m.Store(packName); err != nil {
		return err
	}
	if _, err := m.Provider(); err != nil {
		return fmt.Errorf("manager: building LLM provider: %w", err)
	}

	// Human turn first: persisted + emitted, so the chat stream shows the
	// question while the assistant is still thinking. Its row id is the
	// turn's start marker: the auto-resume check only considers tool_use
	// rows journalled after it.
	turnStart, err := m.journalRow(taskID, 0, "main", "user", "", text, "")
	if err != nil {
		return fmt.Errorf("manager: journalling chat turn: %w", err)
	}

	go m.runChatTurn(taskID, turnStart, text)
	return nil
}

// runChatTurn executes one fresh main session over the transcript history.
// Runs in its own goroutine; every failure is journalled, never surfaced to
// the HTTP caller. turnStartID is the activity id of this turn's user row
// (the auto-resume detection window). When the turn settles, the settled-task
// auto-resume check runs (resume.go): graph writes on a settled task restart
// the engine.
func (m *Manager) runChatTurn(taskID int64, turnStartID int64, text string) {
	packName, _ := m.packOf(taskID)
	p, dir, err := m.pack(packName)
	if err != nil {
		m.journalError(taskID, err)
		return
	}
	st, err := m.Store(packName)
	if err != nil {
		m.journalError(taskID, err)
		return
	}
	prov, err := m.Provider()
	if err != nil {
		m.journalError(taskID, err)
		return
	}
	// Usage attribution: every model call this turn makes is tagged main
	// (WithRole) and journalled into the same usage ledger the engine
	// writes (bug 2 parity).
	ctx := loop.WithRole(context.Background(), "main")
	rec := loop.NewUsageRecorder(st, taskID, m.emit, m.logf)
	tracked := loop.WithUsageTracking(prov, m.opts.Model, rec.Record)

	// The main role's graph tools. Build seeds the origin fact when absent
	// (idempotent, and the same write the engine run performs), so chat
	// before a run still has graph context.
	gt, err := graphtools.Build(p, st, taskID, graphtools.Deps{
		NotifyFinding: func(intentID int64, summary string) {},
		Warn:          m.chatWarn(taskID),
	})
	if err != nil {
		m.journalError(taskID, fmt.Errorf("building graph tools: %w", err))
		return
	}

	// Guard policy over the pack's rules (bug 7 parity): pack cli/mcp tools
	// route through it in their Spec, the norma built-ins through WrapDefaults.
	// Ask rules queue on the same persisted approval ledger engine runs use.
	eval, err := guard.New(p.Guard)
	if err != nil {
		m.journalError(taskID, fmt.Errorf("compiling guard: %w", err))
		return
	}
	policy := loop.NewGuardPolicy(eval, loop.AskQueue, loop.StoreApprovalSink{Store: st}, taskID, m.logf)

	// Per-turn MCP pool (D1): one connection per referenced server for this
	// turn, closed when the turn ends (stdio children killed). The user-level
	// registry merges under the pack's mcp.json (pack wins on conflicts) and
	// is loaded fresh per turn, so CRUD edits apply immediately.
	warn := m.chatWarn(taskID)
	pool := loop.NewMCPPoolFor(p, m.userMCPServers(), warn, m.logf)
	defer pool.Close()

	role := loop.RoleFor(p, "main")
	system, err := renderChatPrompt(role, dir, p, taskID, st)
	if err != nil {
		m.journalError(taskID, err)
		return
	}

	maxTurns := role.MaxTurns
	if maxTurns <= 0 {
		maxTurns = chatMaxTurns
	}
	assembler := loop.NewSessionAssembler(p, dir, role, pool, policy, m.opts.WorkDir, m.logf)
	assembled, err := assembler.Assemble(ctx, gt.MainTools())
	if err != nil {
		m.journalError(taskID, fmt.Errorf("assembling chat toolset: %w", err))
		return
	}
	opts := agentcore.Options{
		Provider:               tracked,
		SystemPrompt:           []string{system},
		Tools:                  gt.MainTools(),
		PermissionMode:         permission.ModeDefault,
		MaxTurns:               maxTurns,
		WorkingDir:             m.opts.WorkDir,
		DisableBackgroundTasks: true,
		OnWarn:                 func(msg string) { m.logf("chat task %d: %s", taskID, msg) },
	}
	assembled.Apply(&opts)
	opts.Tools = append(opts.Tools, policy.WrapDefaults(tool.DefaultTools())...)
	// ARTEX mainagent parity (S3): while a run is live, the human's
	// main-chat agent holds the supervision tools (steer_work) over the
	// run's running workers via the run's Control handle — the human's
	// proxy can course-correct a worker mid-intent. Skipped when the run is
	// settled (the Control handle is closed and every call would error) or
	// when a name collides with an already-assembled tool (warn-and-skip,
	// the engine's supervision collision rule).
	if run := m.RunOf(taskID); run != nil && run.ctl != nil && run.ctl.Live() {
		for _, sup := range loop.NewSupervisionTools(run.ctl, st, taskID) {
			taken := false
			for _, t := range opts.Tools {
				if t.Name() == sup.Name() {
					taken = true
					break
				}
			}
			if taken {
				m.logf("chat task %d: supervision tool %q collides with an assembled tool; skipped", taskID, sup.Name())
				continue
			}
			opts.Tools = append(opts.Tools, sup)
		}
	}
	sess := agentcore.NewSession(opts)
	defer sess.Close()

	// Transcript history: prior main turns feed the input; Skill tool_use
	// rows replay the unlocks a fresh session would otherwise lose.
	rows, input, ok := chatInput(st, taskID, text)
	if !ok {
		m.journalError(taskID, errors.New("chat session: reading transcript history"))
		return
	}
	assembled.SeedUnlockFromHistory(rows)

	// Tool traffic lands on the same transcript (kind tool_use/tool_result),
	// both for transcript parity with engine sessions and because the skill
	// replay above reads these rows.
	tracer := &chatTracer{m: m, taskID: taskID, names: map[string]string{}}

	var reply strings.Builder
	term := false
	for ev, err := range sess.Prompt(ctx, input) {
		if err != nil {
			m.journalError(taskID, fmt.Errorf("chat session: %w", err))
			return
		}
		switch ev.Kind {
		case harness.KindText:
			reply.WriteString(ev.Text)
		case harness.KindToolUse, harness.KindToolResult:
			tracer.event(ev)
		case harness.KindResult:
			if ev.Terminal != nil {
				term = true
				if ev.Terminal.Err != nil {
					m.journalError(taskID, fmt.Errorf("chat session failed: %v", ev.Terminal.Err))
					return
				}
				if strings.TrimSpace(reply.String()) == "" {
					reply.WriteString(ev.Terminal.Text)
				}
			}
		}
	}
	if !term && strings.TrimSpace(reply.String()) == "" {
		m.journalError(taskID, errors.New("chat session ended without a reply"))
		return
	}
	out := textutil.TruncRunes(reply.String(), maxChatReplyRunes)
	if _, err := m.journalRow(taskID, 0, "main", "result", "", out, ""); err != nil {
		m.logf("chat task %d: journalling reply: %v", taskID, err)
	}
	// The turn settled: new work the main agent wrote to the graph on a
	// settled task restarts the engine (a failed turn never reaches here).
	m.maybeAutoResume(taskID, turnStartID)
}

// maxChatReplyRunes bounds one journalled assistant reply.
const maxChatReplyRunes = 8000

// chatWarn journals a chat-side warning (MCP connect failures, phantom
// bindings) on the main transcript and mirrors it to the log.
func (m *Manager) chatWarn(taskID int64) func(format string, args ...any) {
	return func(format string, args ...any) {
		m.logf("chat task %d warning: %s", taskID, fmt.Sprintf(format, args...))
		if _, err := m.journalRow(taskID, 0, "main", loop.EventWarning, "", fmt.Sprintf(format, args...), ""); err != nil {
			m.logf("chat task %d: journalling warning row: %v", taskID, err)
		}
	}
}

// chatTracer journals one chat session's harness tool_use / tool_result
// events onto the main transcript (worker="main", node 0).
type chatTracer struct {
	m      *Manager
	taskID int64

	mu    sync.Mutex
	names map[string]string // tool_use id → tool name (to name results)
}

func (t *chatTracer) event(ev harness.Event) {
	switch ev.Kind {
	case harness.KindToolUse:
		t.toolUse(ev.ToolUse)
	case harness.KindToolResult:
		t.toolResult(ev.ToolResult)
	}
}

func (t *chatTracer) toolUse(tu *llm.ContentBlock) {
	if tu == nil {
		return
	}
	t.mu.Lock()
	t.names[tu.ID] = tu.Name
	t.mu.Unlock()
	detail := textutil.TruncRunes(string(tu.Input), maxChatActivityDetail)
	summary := textutil.TruncRunes(tu.Name+"("+guard.SerializeInput(tu.Input)+")", maxChatReplyRunes)
	if _, err := t.m.journalRow(t.taskID, 0, "main", loop.EventToolUse, tu.Name, summary, detail); err != nil {
		t.m.logf("chat task %d: journalling tool_use row: %v", t.taskID, err)
	}
}

func (t *chatTracer) toolResult(tr *llm.ContentBlock) {
	if tr == nil {
		return
	}
	var b bytes.Buffer
	for _, c := range tr.Content {
		if c.Type == llm.BlockText {
			b.WriteString(c.Text)
		}
	}
	text := b.String()
	t.mu.Lock()
	name := t.names[tr.ToolUseID]
	t.mu.Unlock()
	if _, err := t.m.journalRow(t.taskID, 0, "main", loop.EventToolResult, name,
		textutil.TruncRunes(text, maxChatReplyRunes), textutil.TruncRunes(text, maxChatActivityDetail)); err != nil {
		t.m.logf("chat task %d: journalling tool_result row: %v", t.taskID, err)
	}
}

// maxChatActivityDetail bounds a chat-side tool_use/tool_result detail blob.
const maxChatActivityDetail = 8000

// journalError lands a chat-side failure on the main transcript as an error
// row (the stream renders it; the HTTP caller is long gone).
func (m *Manager) journalError(taskID int64, err error) {
	m.logf("chat task %d: %v", taskID, err)
	if _, jerr := m.journalRow(taskID, 0, "main", "error", "", textutil.TruncRunes(err.Error(), 500), ""); jerr != nil {
		m.logf("chat task %d: journalling error row: %v", taskID, err)
	}
}

// chatInput builds the session input from the prior main transcript (last
// MaxChatHistoryTurns turns, oldest first) followed by the new human turn,
// and returns the full transcript rows for the skill replay. ok=false when
// the transcript cannot be read.
func chatInput(st store.GraphStore, taskID int64, text string) (rows []store.ActivityRow, input string, ok bool) {
	all, err := st.TailActivity(context.Background(), taskID, 0, 0)
	if err != nil {
		return nil, text, false
	}
	var b strings.Builder
	var turns []store.ActivityRow
	for _, r := range all {
		if r.Worker == "main" && (r.Kind == "user" || r.Kind == "result") {
			turns = append(turns, r)
		}
	}
	if len(turns) > MaxChatHistoryTurns {
		turns = turns[len(turns)-MaxChatHistoryTurns:]
	}
	if len(turns) > 0 {
		// The just-persisted human row is the last turn; feed only the
		// PRIOR turns as context and the text itself as the live input.
		turns = turns[:len(turns)-1]
	}
	if len(turns) > 0 {
		b.WriteString("## Conversation so far\n\n")
		for _, t := range turns {
			if t.Kind == "user" {
				b.WriteString("HUMAN: ")
			} else {
				b.WriteString("ASSISTANT: ")
			}
			b.WriteString(strings.ReplaceAll(strings.TrimSpace(t.Summary), "\n", " "))
			b.WriteString("\n")
		}
		b.WriteString("\n## New human message\n\n")
	}
	b.WriteString(text)
	return all, b.String(), true
}

// renderChatPrompt renders the main role's prompt like the engine loop
// renders a worker's: pack file (or built-in default) via text/template,
// with the task/pack context the loop injects.
func renderChatPrompt(role pack.RoleSpec, packDir string, p *pack.Pack, taskID int64, st store.GraphStore) (string, error) {
	data := chatPromptData{Now: time.Now().Format("2006-01-02 15:04:05"), Role: role.Key}
	data.Pack.Name, data.Pack.Version = p.Name, p.Version
	if t, err := st.GetTask(context.Background(), taskID); err == nil {
		data.Task.ID, data.Task.Goal, data.Task.Description = t.ID, t.Goal, t.Description
	}

	// Missing prompt file → keep the built-in default (pack validation
	// catches it); any other read error fails the turn.
	body := defaultMainPrompt
	if role.Prompt != "" {
		raw, err := os.ReadFile(filepath.Join(packDir, filepath.FromSlash(role.Prompt)))
		if err == nil {
			body = string(raw)
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("manager: reading main prompt for pack %s: %w", p.Name, err)
		}
	}
	tpl, err := template.New("main-" + role.Key).Option("missingkey=error").Parse(body)
	if err != nil {
		return "", fmt.Errorf("manager: parsing main prompt for pack %s: %w", p.Name, err)
	}
	var buf bytes.Buffer
	if err := tpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("manager: rendering main prompt for pack %s: %w", p.Name, err)
	}
	// The resume contract rides every prompt, engine-owned (see
	// resumeContractBlock) — pack prompts cannot accidentally omit it.
	buf.WriteString(resumeContractBlock)
	return buf.String(), nil
}

// journalRow appends one activity row and emits the matching fan-out event.
// Used by the chat path (the loop journals its own rows).
func (m *Manager) journalRow(taskID, nodeID int64, worker, kind, toolName, summary, detail string) (int64, error) {
	st, err := m.StoreForTask(taskID)
	if err != nil {
		return 0, err
	}
	id, err := st.AppendActivity(context.Background(), taskID, nodeID, worker, kind, toolName, summary, detail)
	if err != nil {
		return 0, err
	}
	m.emit(loop.Event{
		ID: id, TaskID: taskID, TS: time.Now(),
		Kind: kind, Worker: worker, NodeID: nodeID, Tool: toolName,
		Summary: summary, Detail: detail,
	})
	return id, nil
}
