package manager

import (
	"context"
	"iter"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine/loop"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
)

// usageWrap injects token counts into the scripted turns' stream events so
// the chat path's usage ledger has something to journal (zero-usage calls
// are deliberately not journalled).
type usageWrap struct {
	inner *scriptProvider
}

func (u usageWrap) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		for ev, err := range u.inner.Stream(ctx, req) {
			switch ev.Type {
			case llm.SEMessageStart:
				ev.Usage.InputTokens = 42
			case llm.SEMessageDelta:
				ev.Usage.OutputTokens = 7
			}
			if !yield(ev, err) {
				return
			}
		}
	}
}

func (u usageWrap) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return u.inner.Complete(ctx, req)
}

// Chat parity (bugs 2+7): a chat turn journals its tool traffic, routes tool
// calls through the pack's guard rules (a deny rule on Bash replies with the
// rule's reason), and writes usage rows into the same ledger engine runs
// use, attributed to the main role.
func TestChatGuardDenyAndUsageLedger(t *testing.T) {
	ctx := context.Background()
	packsDir := t.TempDir()
	// A guard rule the chat session must honor: Bash is denied, with reason.
	writePackFixture(t, packsDir, "chatpack", `guard:
  rules:
    - action: deny
      match:
        tool: Bash
      reason: no shell in chat
`)

	st := storetest.New()
	task, err := st.CreateTask(ctx, "chatpack", "chat about the graph", "")
	if err != nil {
		t.Fatal(err)
	}

	m, done := newTestManager(t, Options{
		PacksDir: packsDir,
		Model:    "test-model",
		NewProvider: func() (llm.Provider, error) {
			return usageWrap{inner: &scriptProvider{turns: []scriptTurn{
				{tool: "Bash", input: `{"command":"echo hi"}`},
				{text: "Shell is denied; here is the answer directly."},
			}}}, nil
		},
	}, map[string]store.GraphStore{"chatpack": st})
	defer done()

	if err := m.Chat(task.ID, "run a shell command?"); err != nil {
		t.Fatalf("Chat: %v", err)
	}

	waitFor(t, 20*time.Second, func() bool {
		rows, err := st.TailActivity(ctx, task.ID, 0, 0)
		if err != nil {
			return false
		}
		var toolUse, denied, reply, usage bool
		for _, r := range rows {
			switch {
			case r.Worker == "main" && r.Kind == loop.EventToolUse && r.Tool == "Bash":
				toolUse = true
			case r.Worker == "main" && r.Kind == loop.EventToolResult && strings.Contains(r.Summary, "denied by guard: no shell in chat"):
				denied = true
			case r.Worker == "main" && r.Kind == "result" && strings.Contains(r.Summary, "here is the answer directly"):
				reply = true
			case r.Worker == "main" && r.Kind == loop.EventUsage && strings.Contains(r.Detail, `"model":"test-model"`) && strings.Contains(r.Detail, `"output_tokens":7`):
				usage = true
			}
		}
		return toolUse && denied && reply && usage
	})
}
