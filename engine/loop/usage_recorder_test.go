package loop

import (
	"context"
	"iter"
	"strings"
	"testing"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine/store/storetest"
)

// usageFake is a minimal provider that always reports non-zero usage (the
// all-zero usage some fakes emit is deliberately not journalled).
type usageFake struct{}

func (usageFake) Complete(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{Role: llm.RoleAssistant,
			Content: []llm.ContentBlock{llm.TextBlock("ok")}}, "end_turn",
		llm.Usage{InputTokens: 10, OutputTokens: 5}, nil
}

func (usageFake) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		yield(llm.StreamEvent{}, context.Canceled)
	}
}

// TestUsageRecorderStandalone is the bug 2 helper regression: the loop's
// usage journaling core is reusable OUTSIDE the loop — exactly what the
// chat/manager parity path (CP3-C) needs. A bare UsageRecorder + a provider
// wrapped with WithUsageTracking must produce the same usage rows (+ events)
// the engine loop produces, without constructing a loop state.
func TestUsageRecorderStandalone(t *testing.T) {
	ctx := context.Background()
	st := storetest.New()
	task, err := st.CreateTask(ctx, "chat-test", "answer", "")
	if err != nil {
		t.Fatal(err)
	}

	var events []Event
	rec := NewUsageRecorder(st, task.ID, func(ev Event) { events = append(events, ev) }, nil)
	prov := WithUsageTracking(usageFake{}, "chat-model", rec.Record)
	// A chat-side call tagged with a session role (WithRole), like the loop's
	// sessions tag theirs.
	if _, _, _, err := prov.Complete(WithRole(ctx, "main"), llm.CompletionRequest{MaxTokens: 16}); err != nil {
		t.Fatal(err)
	}

	rows := 0
	for _, r := range st.Activity() {
		if r.Kind == EventUsage && r.Worker == "main" && strings.Contains(r.Summary, "chat-model") {
			rows++
		}
	}
	if rows != 1 {
		t.Fatalf("usage rows = %d, want 1 (worker=main, model=chat-model)", rows)
	}
	if len(events) != 1 || events[0].Kind != EventUsage || events[0].Usage == nil {
		t.Fatalf("usage events = %+v, want exactly one usage Event carrying the detail", events)
	}
	if events[0].Worker != "main" || events[0].Tool != "chat-model" {
		t.Errorf("event attribution = (%s, %s), want (main, chat-model)", events[0].Worker, events[0].Tool)
	}

	// Untagged contexts attribute under the defensive default, matching the
	// loop's behavior.
	if _, _, _, err := prov.Complete(ctx, llm.CompletionRequest{MaxTokens: 16}); err != nil {
		t.Fatal(err)
	}
	defaultRow := false
	for _, r := range st.Activity() {
		if r.Kind == EventUsage && r.Worker == defaultUsageRole {
			defaultRow = true
		}
	}
	if !defaultRow {
		t.Error("untagged call was not journalled under the default role")
	}
}
