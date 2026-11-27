package manager

// Regression test: StartTask seeds the task goal as the user's opening
// message on the main chat channel (worker "main", kind "user"), so the
// channel never renders empty before the user's first real chat.

import (
	"context"
	"testing"
	"time"

	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
)

func TestStartTaskSeedsMainChannelWithGoal(t *testing.T) {
	ctx := context.Background()
	st := storetest.New()
	m, done := newTestManager(t, Options{}, map[string]store.GraphStore{"p": st})
	defer done()

	id, err := m.StartTask("p", "the opening goal", "and its description", "", 0)
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	defer func() {
		_, _ = m.CancelTask(id)
		ctx2, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = m.Shutdown(ctx2)
	}()

	rows, err := st.TailActivity(ctx, id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	seeded := false
	for _, r := range rows {
		if r.Kind == "user" && r.Worker == "main" && r.NodeID == 0 {
			seeded = true
			if r.Summary != "the opening goal" {
				t.Errorf("seed summary = %q, want the task goal", r.Summary)
			}
			if r.Detail != "and its description" {
				t.Errorf("seed detail = %q, want the task description", r.Detail)
			}
		}
	}
	if !seeded {
		t.Errorf("no main-channel seed row; rows:\n%+v", rows)
	}
}
