// chat.go: the HITL main role. One chat turn per POST /api/chat: a fresh
// agentcore session over the pack's main-role tools (graphtools MainTools),
// with conversation continuity carried by a per-task message history built
// from the persisted main transcript (activity rows worker="main", kinds
// user|result — the same rows the SSE chat stream renders). Fresh session
// per turn, last MaxChatHistoryTurns turns of context; durable context lives
// in the reasoning graph, which the main tools read.
//
// Both the human turn and the assistant reply are journalled as activity
// rows and emitted through the manager fan-out, so the chat stream (and the
// task transcript) shows the conversation with the same ids the ledger has.
package manager

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/template"
	"time"

	"github.com/Autumn-27/norma/agentcore"
	"github.com/Autumn-27/norma/harness"
	"github.com/Autumn-27/norma/permission"

	"github.com/artex-anything/artex-anything/engine/graphtools"
	"github.com/artex-anything/artex-anything/engine/loop"
	"github.com/artex-anything/artex-anything/engine/store"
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

当前时间：{{.Now}}

Working rules:
- Answer the human's question directly and concisely.
- Use the graph tools to record durable facts the run should know, to add goals
  or intents when the human steers the work, and to read the current state.
- Be honest about what the graph actually contains; never invent findings.`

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

// roleForKind finds a pack role by engine kind, then key (mirror of the
// loop's roleFor; unexported there).
func roleForKind(p *pack.Pack, kind string) pack.RoleSpec {
	for _, r := range p.Roles {
		if r.Kind == kind {
			return r
		}
	}
	for _, r := range p.Roles {
		if r.Key == kind {
			return r
		}
	}
	return pack.RoleSpec{Key: kind, Kind: kind}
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
	// question while the assistant is still thinking.
	if _, err := m.journalRow(taskID, 0, "main", "user", "", text, ""); err != nil {
		return fmt.Errorf("manager: journalling chat turn: %w", err)
	}

	go m.runChatTurn(taskID, text)
	return nil
}

// runChatTurn executes one fresh main session over the transcript history.
// Runs in its own goroutine; every failure is journalled, never surfaced to
// the HTTP caller.
func (m *Manager) runChatTurn(taskID int64, text string) {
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
	ctx := context.Background()

	// Read-only-ish toolset: the main role's graph tools. Build seeds the
	// origin fact when absent (idempotent, and the same write the engine
	// run performs), so chat before a run still has graph context.
	gt, err := graphtools.Build(p, st, taskID, graphtools.Deps{
		NotifyFinding: func(intentID int64, summary string) {},
	})
	if err != nil {
		m.journalError(taskID, fmt.Errorf("building graph tools: %w", err))
		return
	}

	role := roleForKind(p, "main")
	system, err := renderChatPrompt(role, dir, p, taskID, st)
	if err != nil {
		m.journalError(taskID, err)
		return
	}

	maxTurns := role.MaxTurns
	if maxTurns <= 0 {
		maxTurns = chatMaxTurns
	}
	sess := agentcore.NewSession(agentcore.Options{
		Provider:               prov,
		SystemPrompt:           []string{system},
		Tools:                  gt.MainTools(),
		PermissionMode:         permission.ModeDefault,
		MaxTurns:               maxTurns,
		DisableBackgroundTasks: true,
		OnWarn:                 func(msg string) { m.logf("chat task %d: %s", taskID, msg) },
	})
	defer sess.Close()

	input := chatInput(st, taskID, text)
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
	out := truncRunes(reply.String(), maxChatReplyRunes)
	if _, err := m.journalRow(taskID, 0, "main", "result", "", out, ""); err != nil {
		m.logf("chat task %d: journalling reply: %v", taskID, err)
	}
}

// maxChatReplyRunes bounds one journalled assistant reply.
const maxChatReplyRunes = 8000

// truncRunes truncates s to at most n runes with an ellipsis marker.
func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + " …(truncated)"
}

// journalError lands a chat-side failure on the main transcript as an error
// row (the stream renders it; the HTTP caller is long gone).
func (m *Manager) journalError(taskID int64, err error) {
	m.logf("chat task %d: %v", taskID, err)
	if _, jerr := m.journalRow(taskID, 0, "main", "error", "", truncRunes(err.Error(), 500), ""); jerr != nil {
		m.logf("chat task %d: journalling error row: %v", taskID, err)
	}
}

// chatInput builds the session input: the prior main transcript (last
// MaxChatHistoryTurns turns, oldest first) followed by the new human turn.
func chatInput(st store.GraphStore, taskID int64, text string) string {
	var b strings.Builder
	rows, err := st.TailActivity(context.Background(), taskID, 0, 0)
	if err == nil {
		var turns []store.ActivityRow
		for _, r := range rows {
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
	}
	b.WriteString(text)
	return b.String()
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

	body := defaultMainPrompt
	if role.Prompt != "" {
		raw, err := os.ReadFile(filepath.Join(packDir, filepath.FromSlash(role.Prompt)))
		if err == nil {
			body = string(raw)
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("manager: reading main prompt for pack %s: %w", p.Name, err)
			// missing file → built-in default (pack validation catches it)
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
