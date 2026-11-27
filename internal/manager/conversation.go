// conversation.go: standalone conversations (S4b) — ChatGPT-style chat
// threads bound to an agent key (planner | mainagent | worker), independent
// of any task/pack. Ported from ARTEX server/conversations.go semantics
// (AGPL-3.0), adapted to this codebase:
//
//   - One in-flight turn per conversation (ARTEX's chatBusy/chatCancel pair,
//     keyed "conv-<id>"): a POST while a turn runs is refused (ErrConvBusy →
//     HTTP 409) and the run's cancel is registered BEFORE the caller is
//     released, so an immediate stop can never miss the goroutine.
//   - The turn is one agentcore session per POST with REAL multi-turn
//     persistence via Session.Resume("conv-<id>") over a dedicated
//     transcript store (<DataDir>/transcripts/conversations/ — separate from
//     the per-pack stores). Transcripts live forever: conversations have no
//     DeleteTask-style cleanup (documented parity deviation).
//   - Tools are the norma built-ins wrapped in the same guard policy
//     mechanics the task chat uses (GuardPolicy.WrapDefaults) — but there is
//     no pack here, so the policy compiles Options.ConversationGuardSpec
//     (zero value = allow-all; documented deviation: no pack guard rules, no
//     graph tools on conversation turns).
//   - Usage: model calls are role-tagged "conv:<agentKey>" via loop.WithRole.
//     Conversation turns do NOT write usage rows — the usage ledger lives on
//     a pack's task store, which a standalone conversation has no
//     counterpart of (documented deviation).
//   - Every step is journalled into conversation_activities (worker="user"
//     user row on receipt, worker=<agentKey> result row on completion,
//     tool_use/tool_result rows for tool traffic) and emitted on the
//     conversation fan-out, so the SSE stream shows rows with the same ids
//     the ledger has.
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
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/permission"
	"github.com/Autumn-27/norma/tool"
	"github.com/Autumn-27/norma/transcript"

	"github.com/artex-anything/artex-anything/engine/guard"
	"github.com/artex-anything/artex-anything/engine/loop"
	"github.com/artex-anything/artex-anything/engine/textutil"
	"github.com/artex-anything/artex-anything/internal/db"
)

// Conversation sentinel errors the server maps to HTTP statuses:
// ErrUnknownConversation → 404, ErrConvBusy → 409, ErrNoConvStore → 503.
var (
	// ErrUnknownConversation — no conversation with this id in the app db.
	ErrUnknownConversation = errors.New("manager: unknown conversation")
	// ErrConvBusy — the conversation already has a turn in flight
	// (ARTEX's one-in-flight-turn-per-conversation rule).
	ErrConvBusy = errors.New("manager: conversation already has a turn in flight")
	// ErrNoConvStore — the manager was built without a conversations store
	// (AttachConversations not called); the conversations API is unavailable.
	ErrNoConvStore = errors.New("manager: conversations store unavailable")
)

// convMaxTurns bounds one conversation turn session (the chat.go HITL cap: a
// reply must not wander into a long autonomous run).
const convMaxTurns = 12

// maxConvReplyRunes bounds one journalled assistant reply.
const maxConvReplyRunes = 8000

// maxConvActivityDetail bounds a conversation row's detail blob.
const maxConvActivityDetail = 8000

// convSummaryRunes bounds a row's list summary (the UI shows summaries and
// lazy-loads detail for the full text).
const convSummaryRunes = 200

// convRun is one in-flight conversation turn: the cancel handle a stop
// request needs and the done channel shutdown waits on.
type convRun struct {
	cancel context.CancelCauseFunc
	done   chan struct{}
}

// conversationStore returns the app db (nil-safe), or ErrNoConvStore when
// AttachConversations was never called (tests / embeddings without the
// conversations feature).
func (m *Manager) conversationStore() (*db.DB, error) {
	m.mu.Lock()
	d, closed := m.convDB, m.closed
	m.mu.Unlock()
	if closed {
		return nil, ErrClosed
	}
	if d == nil {
		return nil, ErrNoConvStore
	}
	return d, nil
}

// ConversationStore returns the attached app db (ErrNoConvStore when
// AttachConversations was never called; ErrClosed after shutdown) — the
// server's conversations handlers read rows directly through it.
func (m *Manager) ConversationStore() (*db.DB, error) {
	return m.conversationStore()
}

// AttachConversations binds the app database's conversation store to the
// manager. The server calls it once after opening <DataDir>/app.db (the SAME
// handle the settings API uses); tests attach their own.
func (m *Manager) AttachConversations(d *db.DB) {
	m.mu.Lock()
	m.convDB = d
	m.mu.Unlock()
}

// conversationTranscripts lazily builds the conversation transcript store
// (<DataDir>/transcripts/conversations/): deliberately a SEPARATE store
// instance from the per-pack ones — conversation sessions are pack-free and
// keyed "conv-<id>".
func (m *Manager) conversationTranscripts() *transcript.Store {
	m.convTxOnce.Do(func() {
		m.convTranscripts = transcript.NewStore(
			filepath.Join(m.opts.DataDir, "transcripts", "conversations"))
	})
	return m.convTranscripts
}

// JournalConvActivity appends one conversation row and emits it on the
// conversation fan-out (Event.ID == the persisted row id, matching the task
// fan-out's invariant).
func (m *Manager) JournalConvActivity(convID int64, a db.ConvActivity) (int64, error) {
	d, err := m.conversationStore()
	if err != nil {
		return 0, err
	}
	id, err := d.AppendConvActivity(convID, a)
	if err != nil {
		return 0, err
	}
	m.emitConv(loop.Event{
		ID: id, TaskID: convID, TS: time.Now(),
		Kind: a.Kind, Worker: a.Worker, Tool: a.Tool,
		Summary: a.Summary, Detail: a.Detail, IsError: a.IsError,
	})
	return id, nil
}

// emitConv is the conversation fan-out sink.
func (m *Manager) emitConv(ev loop.Event) { m.convSubs.emit(ev) }

// SubscribeConversation registers a live subscriber for one conversation's
// activity events (the SSE live tail; replay comes from ConvActivityList).
func (m *Manager) SubscribeConversation(convID int64, buf int) *Subscription {
	return m.convSubs.Subscribe(convID, buf)
}

// ConversationRunning reports whether a turn is in flight.
func (m *Manager) ConversationRunning(convID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.convRuns[convID]
	return ok
}

// StartConversationTurn runs ONE conversation turn: journals the user row,
// claims the conversation's single in-flight slot with its cancel registered,
// and runs the agentcore session in a background goroutine. ErrConvBusy when
// a turn is already in flight (HTTP 409), ErrUnknownConversation when the
// conversation is gone, ErrNoConvStore when the store was never attached.
func (m *Manager) StartConversationTurn(convID int64, text string) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("manager: empty conversation message")
	}
	d, err := m.conversationStore()
	if err != nil {
		return err
	}
	c, err := d.GetConversation(convID)
	if err != nil {
		return err
	}
	if c == nil {
		return fmt.Errorf("%w: %d", ErrUnknownConversation, convID)
	}
	if _, err := m.Provider(); err != nil {
		return fmt.Errorf("manager: building LLM provider: %w", err)
	}

	// Claim the single in-flight slot FIRST (a refused send must not leave a
	// user row behind), registering the cancel under the same lock so a
	// concurrent stop can always find it.
	ctx, cancel := context.WithCancelCause(context.Background())
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		cancel(errors.New("manager shut down"))
		return ErrClosed
	}
	if _, busy := m.convRuns[convID]; busy {
		m.mu.Unlock()
		cancel(errors.New("another turn won the slot"))
		return ErrConvBusy
	}
	run := &convRun{cancel: cancel, done: make(chan struct{})}
	m.convRuns[convID] = run
	m.mu.Unlock()

	// Human turn first: persisted + emitted, so the stream shows the question
	// while the assistant is still thinking (Summary is the list payload;
	// Detail carries the untruncated text).
	if _, err := m.JournalConvActivity(convID, db.ConvActivity{
		Worker: "user", Kind: "user",
		Summary: textutil.TruncRunes(text, convSummaryRunes),
		Detail:  textutil.TruncRunes(text, maxConvActivityDetail),
	}); err != nil {
		m.mu.Lock()
		delete(m.convRuns, convID)
		m.mu.Unlock()
		cancel(errors.New("failed to start"))
		close(run.done)
		return fmt.Errorf("manager: journalling conversation turn: %w", err)
	}
	// Float the thread to the top of the list (ARTEX parity; best-effort).
	_ = d.TouchConversation(convID)

	go func() {
		defer func() {
			cancel(context.Canceled)
			m.mu.Lock()
			delete(m.convRuns, convID)
			m.mu.Unlock()
			close(run.done)
		}()
		m.runConvTurn(ctx, convID, c.AgentKey, text)
	}()
	m.logf("conversation %d: turn started (agent %s)", convID, c.AgentKey)
	return nil
}

// StopConversationTurn cancels the in-flight turn of one conversation.
// Reports whether a run was found (false = idle).
func (m *Manager) StopConversationTurn(convID int64) bool {
	m.mu.Lock()
	run, ok := m.convRuns[convID]
	m.mu.Unlock()
	if !ok {
		return false
	}
	run.cancel(errors.New("canceled by user"))
	return true
}

// shutdownConversations cancels every in-flight conversation turn (named
// cause) and waits, bounded by ctx, for them to settle. Called from Shutdown
// alongside the task-run drain.
func (m *Manager) shutdownConversations(ctx context.Context) error {
	m.mu.Lock()
	runs := make([]*convRun, 0, len(m.convRuns))
	for _, r := range m.convRuns {
		runs = append(runs, r)
	}
	m.mu.Unlock()
	for _, r := range runs {
		r.cancel(errors.New("server shutting down"))
	}
	for _, r := range runs {
		select {
		case <-r.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// runConvTurn executes one conversation turn session. Runs in its own
// goroutine; every failure is journalled, never surfaced to the HTTP caller.
func (m *Manager) runConvTurn(ctx context.Context, convID int64, agentKey, text string) {
	workDir := filepath.Join(m.opts.DataDir, "conversations-work", fmt.Sprintf("conv-%d", convID))
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		m.journalConvError(convID, agentKey, fmt.Errorf("creating working dir: %w", err))
		return
	}
	prov, err := m.Provider()
	if err != nil {
		m.journalConvError(convID, agentKey, fmt.Errorf("building LLM provider: %w", err))
		return
	}
	// Usage attribution tag: every model call this turn makes is tagged
	// "conv:<agentKey>" (provider-side; no usage LEDGER is written — see the
	// package comment deviation).
	cctx := loop.WithRole(ctx, "conv:"+agentKey)

	// Guard policy over the configured conversation rules (the chat.go
	// mechanics; zero spec = allow-all). AskDeny: there is no approval ledger
	// for a standalone conversation, so an ask rule would be a silent deny —
	// with the default empty spec there are none.
	eval, err := guard.New(m.opts.ConversationGuardSpec)
	if err != nil {
		m.journalConvError(convID, agentKey, fmt.Errorf("compiling guard: %w", err))
		return
	}
	policy := loop.NewGuardPolicy(eval, loop.AskDeny, nil, 0, m.logf)

	sessionID := fmt.Sprintf("conv-%d", convID)
	opts := agentcore.Options{
		Provider:               prov,
		SystemPrompt:           []string{convSystemPrompt(agentKey)},
		Tools:                  policy.WrapDefaults(tool.DefaultTools()),
		PermissionMode:         permission.ModeDefault,
		MaxTurns:               convMaxTurns,
		WorkingDir:             workDir,
		DisableBackgroundTasks: true,
		OnWarn:                 func(msg string) { m.logf("conversation %d: %s", convID, msg) },
		Transcript:             m.conversationTranscripts(),
		SessionID:              sessionID,
	}
	sess := agentcore.NewSession(opts)
	defer sess.Close()
	// Multi-turn persistence: resume the prior conversation (fresh session
	// when no transcript exists yet — Resume errors and we start clean, the
	// engine worker's pattern).
	if err := sess.Resume(sessionID); err != nil {
		m.logf("conversation %d: no prior transcript (fresh session): %v", convID, err)
	}

	// Tool traffic lands on the ledger (kind tool_use/tool_result), the same
	// transcript parity the task chat keeps.
	tracer := &convTracer{m: m, convID: convID, agentKey: agentKey, names: map[string]string{}}

	var reply strings.Builder
	term := false
	for ev, err := range sess.Prompt(cctx, text) {
		if err != nil {
			if ctx.Err() != nil {
				// Stopped by the user/shutdown: a clean closure row, not an
				// error row (the ARTEX manual-stop parity).
				m.journalConvStopped(convID, agentKey)
				return
			}
			m.journalConvError(convID, agentKey, fmt.Errorf("session: %w", err))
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
					if ctx.Err() != nil {
						m.journalConvStopped(convID, agentKey)
						return
					}
					m.journalConvError(convID, agentKey, fmt.Errorf("session failed: %v", ev.Terminal.Err))
					return
				}
				if strings.TrimSpace(reply.String()) == "" {
					reply.WriteString(ev.Terminal.Text)
				}
			}
		}
	}
	if ctx.Err() != nil {
		m.journalConvStopped(convID, agentKey)
		return
	}
	if !term && strings.TrimSpace(reply.String()) == "" {
		m.journalConvError(convID, agentKey, errors.New("session ended without a reply"))
		return
	}
	out := textutil.TruncRunes(reply.String(), maxConvReplyRunes)
	if _, err := m.JournalConvActivity(convID, db.ConvActivity{
		Worker: agentKey, Kind: "result",
		Summary: textutil.TruncRunes(out, convSummaryRunes),
		Detail:  out,
	}); err != nil {
		m.logf("conversation %d: journalling reply: %v", convID, err)
	}
	_ = m.touchConversation(convID)
}

// touchConversation floats the thread (best-effort).
func (m *Manager) touchConversation(convID int64) error {
	d, err := m.conversationStore()
	if err != nil {
		return err
	}
	return d.TouchConversation(convID)
}

// journalConvError lands a turn failure on the ledger as an error row.
func (m *Manager) journalConvError(convID int64, agentKey string, err error) {
	m.logf("conversation %d: %v", convID, err)
	if _, jerr := m.JournalConvActivity(convID, db.ConvActivity{
		Worker: agentKey, Kind: "error", IsError: true,
		Summary: textutil.TruncRunes(err.Error(), 500),
	}); jerr != nil {
		m.logf("conversation %d: journalling error row: %v", convID, jerr)
	}
}

// journalConvStopped lands the clean closure row of a user-stopped turn.
func (m *Manager) journalConvStopped(convID int64, agentKey string) {
	if _, err := m.JournalConvActivity(convID, db.ConvActivity{
		Worker: agentKey, Kind: "result",
		Summary: "turn stopped",
	}); err != nil {
		m.logf("conversation %d: journalling stopped row: %v", convID, err)
	}
}

// convTracer journals one conversation session's harness tool_use /
// tool_result events onto the conversation ledger (worker=<agentKey>).
type convTracer struct {
	m        *Manager
	convID   int64
	agentKey string

	mu    sync.Mutex
	names map[string]string // tool_use id → tool name (to name results)
}

func (t *convTracer) event(ev harness.Event) {
	switch ev.Kind {
	case harness.KindToolUse:
		t.toolUse(ev.ToolUse)
	case harness.KindToolResult:
		t.toolResult(ev.ToolResult)
	}
}

func (t *convTracer) toolUse(tu *llm.ContentBlock) {
	if tu == nil {
		return
	}
	t.mu.Lock()
	t.names[tu.ID] = tu.Name
	t.mu.Unlock()
	detail := textutil.TruncRunes(string(tu.Input), maxConvActivityDetail)
	summary := textutil.TruncRunes(tu.Name+"("+guard.SerializeInput(tu.Input)+")", maxConvReplyRunes)
	if _, err := t.m.JournalConvActivity(t.convID, db.ConvActivity{
		Worker: t.agentKey, Kind: loop.EventToolUse, Tool: tu.Name,
		Summary: summary, Detail: detail,
	}); err != nil {
		t.m.logf("conversation %d: journalling tool_use row: %v", t.convID, err)
	}
}

func (t *convTracer) toolResult(tr *llm.ContentBlock) {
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
	if _, err := t.m.JournalConvActivity(t.convID, db.ConvActivity{
		Worker: t.agentKey, Kind: loop.EventToolResult, Tool: name,
		Summary: textutil.TruncRunes(text, maxConvReplyRunes),
		Detail:  textutil.TruncRunes(text, maxConvActivityDetail),
	}); err != nil {
		t.m.logf("conversation %d: journalling tool_result row: %v", t.convID, err)
	}
}

// convSystemPrompt is the standalone-conversation system prompt. There is no
// pack here (conversations are pack-independent by design), so this is a
// built-in prompt, not a pack template.
func convSystemPrompt(agentKey string) string {
	return `You are the ` + agentKey + ` assistant in a free-standing chat conversation,
independent of any task run. 当前时间：` + time.Now().Format("2006-01-02 15:04:05") + `

Working rules:
- Answer the human directly and concisely.
- You have the built-in tools (file, shell) scoped to this conversation's
  working directory; use them when the human asks for something concrete.
- Be honest about what you did and what you found; never invent results.`
}

// JournalSideAnswer records a finished side-question answer on a task's
// ledger (kind "side", worker "sideq") and emits it on the task fan-out —
// the S5b completion hook for intent/task-chat parents. nodeID is the intent
// id for intent parents, 0 for task-chat.
func (m *Manager) JournalSideAnswer(taskID, nodeID int64, summary, detail string) (int64, error) {
	return m.journalRow(taskID, nodeID, "sideq", "side", "", summary, detail)
}

// PackOfTask resolves the owning pack's canonical name of a task (the
// side-question snapshot dispatcher needs task → pack → transcript dir).
func (m *Manager) PackOfTask(taskID int64) (string, error) {
	return m.packOf(taskID)
}
