package sideq

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// blockingAnswer returns an Answer func that blocks until release is closed
// (or the ctx dies) and then returns "ok".
func blockingAnswer(release chan struct{}) func(context.Context, Snapshot, string) (string, error) {
	return func(ctx context.Context, snap Snapshot, question string) (string, error) {
		select {
		case <-release:
			return "ok", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// instantAnswer returns immediately.
func instantAnswer(text string) func(context.Context, Snapshot, string) (string, error) {
	return func(ctx context.Context, snap Snapshot, question string) (string, error) {
		return text, nil
	}
}

func nilSnapshot(ctx context.Context, p Parent) (Snapshot, error) { return Snapshot{}, nil }

// waitEvent consumes one event from ch, failing the test on stall.
func waitEvent(t *testing.T, ch <-chan Event) Event {
	t.Helper()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for event")
		return Event{}
	}
}

func newSvc(t *testing.T, opts ServiceOpts) *Service {
	t.Helper()
	if opts.Snapshot == nil {
		opts.Snapshot = nilSnapshot
	}
	svc, err := NewService(opts)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	return svc
}

func TestNewServiceRequiresInjections(t *testing.T) {
	_, err := NewService(ServiceOpts{})
	if err == nil || !strings.Contains(err.Error(), "Answer is required") {
		t.Fatalf("missing Answer: got %v", err)
	}
	_, err = NewService(ServiceOpts{Answer: instantAnswer("x")})
	if err == nil || !strings.Contains(err.Error(), "Snapshot is required") {
		t.Fatalf("missing Snapshot: got %v", err)
	}
}

func TestDefaults(t *testing.T) {
	svc := newSvc(t, ServiceOpts{Answer: instantAnswer("x")})
	if svc.timeout != DefaultTimeout {
		t.Fatalf("timeout default: got %v", svc.timeout)
	}
	if svc.maxConc != DefaultMaxConcurrent {
		t.Fatalf("maxConc default: got %d", svc.maxConc)
	}
}

func TestAskValidation(t *testing.T) {
	svc := newSvc(t, ServiceOpts{Answer: instantAnswer("x")})
	p := Parent{Type: ParentConversation, ID: 7}

	if _, err := svc.Ask(context.Background(), p, "   ", ""); !errors.Is(err, ErrBadQuestion) {
		t.Fatalf("empty question: got %v", err)
	}
	long := strings.Repeat("ら", 4001)
	if _, err := svc.Ask(context.Background(), p, long, ""); !errors.Is(err, ErrBadQuestion) {
		t.Fatalf("4001 runes: got %v", err)
	}
	// Boundary: exactly 4000 runes is admitted.
	req, err := svc.Ask(context.Background(), p, strings.Repeat("a", 4000), "r1")
	if err != nil {
		t.Fatalf("4000 runes: %v", err)
	}
	if len([]rune(req.Question)) != 4000 {
		t.Fatalf("question not kept verbatim: %d runes", len([]rune(req.Question)))
	}
	if err := svc.Cancel(req.ID); err != nil {
		t.Fatalf("cleanup cancel: %v", err)
	}
	// Bad parents.
	if _, err := svc.Ask(context.Background(), Parent{}, "q", ""); !errors.Is(err, ErrBadParent) {
		t.Fatalf("empty parent: got %v", err)
	}
	if _, err := svc.Ask(context.Background(), Parent{Type: ParentIntent, ID: 1}, "q", ""); !errors.Is(err, ErrBadParent) {
		t.Fatalf("intent without TaskID: got %v", err)
	}
	if _, err := svc.Ask(context.Background(), Parent{Type: ParentConversation}, "q", ""); !errors.Is(err, ErrBadParent) {
		t.Fatalf("conversation without ID: got %v", err)
	}
	// Cancelled caller ctx surfaces as-is.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := svc.Ask(ctx, p, "q", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled ctx: got %v", err)
	}
}

func TestParentBusy(t *testing.T) {
	release := make(chan struct{})
	svc := newSvc(t, ServiceOpts{Answer: blockingAnswer(release)})
	p := Parent{Type: ParentTaskChat, ID: 1}

	first, err := svc.Ask(context.Background(), p, "q1", "")
	if err != nil {
		t.Fatalf("first ask: %v", err)
	}
	if _, err := svc.Ask(context.Background(), p, "q2", ""); !errors.Is(err, ErrParentBusy) {
		t.Fatalf("same parent: got %v", err)
	}
	// A different parent is fine while the first runs.
	second, err := svc.Ask(context.Background(), Parent{Type: ParentTaskChat, ID: 2}, "q1", "")
	if err != nil {
		t.Fatalf("other parent: %v", err)
	}
	if second.ID == first.ID {
		t.Fatal("requests must get distinct ids")
	}
	ch1 := mustCh(t, svc, first.ID)
	ch2 := mustCh(t, svc, second.ID)
	close(release)
	if ev := waitEvent(t, ch1); ev.Kind != EventAnswerDone {
		t.Fatalf("first: got %q", ev.Kind)
	}
	if ev := waitEvent(t, ch2); ev.Kind != EventAnswerDone {
		t.Fatalf("second: got %q", ev.Kind)
	}
}

func mustCh(t *testing.T, svc *Service, id string) <-chan Event {
	t.Helper()
	_, ch, ok := svc.Subscribe(id)
	if !ok {
		t.Fatalf("subscribe %s failed", id)
	}
	return ch
}

func TestConcurrencyLimit(t *testing.T) {
	release := make(chan struct{})
	svc := newSvc(t, ServiceOpts{Answer: blockingAnswer(release), MaxConcurrent: 4})

	ids := make([]string, 0, 4)
	for i := 1; i <= 4; i++ {
		req, err := svc.Ask(context.Background(), Parent{Type: ParentConversation, ID: int64(i)}, "q", "")
		if err != nil {
			t.Fatalf("ask %d: %v", i, err)
		}
		ids = append(ids, req.ID)
	}
	if _, err := svc.Ask(context.Background(), Parent{Type: ParentConversation, ID: 5}, "q", ""); !errors.Is(err, ErrConcurrencyLimit) {
		t.Fatalf("5th concurrent: got %v", err)
	}
	// Cancelling one frees a slot.
	ch0 := mustCh(t, svc, ids[0])
	if err := svc.Cancel(ids[0]); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	if ev := waitEvent(t, ch0); ev.Kind != EventCancelled {
		t.Fatalf("cancelled: got %q", ev.Kind)
	}
	fifth, err := svc.Ask(context.Background(), Parent{Type: ParentConversation, ID: 5}, "q", "")
	if err != nil {
		t.Fatalf("after slot freed: %v", err)
	}
	// But a 6th is rejected again while 4 still run.
	if _, err := svc.Ask(context.Background(), Parent{Type: ParentConversation, ID: 6}, "q", ""); !errors.Is(err, ErrConcurrencyLimit) {
		t.Fatalf("6th concurrent: got %v", err)
	}
	ch5 := mustCh(t, svc, fifth.ID)
	close(release)
	if ev := waitEvent(t, ch5); ev.Kind != EventAnswerDone {
		t.Fatalf("fifth: got %q", ev.Kind)
	}
}

func TestTimeout(t *testing.T) {
	svc := newSvc(t, ServiceOpts{
		Answer:  blockingAnswer(make(chan struct{})), // never released
		Timeout: 50 * time.Millisecond,               // injectable short timeout
	})
	req, err := svc.Ask(context.Background(), Parent{Type: ParentConversation, ID: 9}, "q", "")
	if err != nil {
		t.Fatalf("ask: %v", err)
	}
	past, ch, ok := svc.Subscribe(req.ID)
	if !ok {
		t.Fatal("subscribe failed")
	}
	if len(past) != 2 || past[0].Kind != EventStarted || past[1].Kind != EventSnapshotTaken {
		t.Fatalf("replay: %+v", past)
	}
	ev := waitEvent(t, ch)
	if ev.Kind != EventTimedOut {
		t.Fatalf("terminal event: got %q", ev.Kind)
	}
	got, _ := svc.Get(req.ID)
	if got.State != StateTimedOut || got.Answer != "" || got.Error == "" {
		t.Fatalf("timed-out request: %+v", got)
	}
	// The running slot must be released.
	req2, err := svc.Ask(context.Background(), req.Parent, "q2", "")
	if err != nil {
		t.Fatalf("re-ask after timeout: %v", err)
	}
	if err := svc.Cancel(req2.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
}

func TestCancel(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	svc := newSvc(t, ServiceOpts{Answer: blockingAnswer(release)})
	req, err := svc.Ask(context.Background(), Parent{Type: ParentConversation, ID: 3}, "q", "")
	if err != nil {
		t.Fatalf("ask: %v", err)
	}
	_, ch, ok := svc.Subscribe(req.ID)
	if !ok {
		t.Fatal("subscribe failed")
	}
	if err := svc.Cancel(req.ID); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	ev := waitEvent(t, ch)
	if ev.Kind != EventCancelled {
		t.Fatalf("terminal event: got %q", ev.Kind)
	}
	got, _ := svc.Get(req.ID)
	if got.State != StateCancelled {
		t.Fatalf("state: got %q", got.State)
	}
	if err := svc.Cancel(req.ID); !errors.Is(err, ErrAlreadyDone) {
		t.Fatalf("second cancel: got %v", err)
	}
	if err := svc.Cancel("does-not-exist"); !errors.Is(err, ErrUnknownRequest) {
		t.Fatalf("unknown cancel: got %v", err)
	}
}

// TestSnapshotFreezeBeforeReturn proves the snapshot is frozen synchronously:
// the Answer func blocks until the test has mutated the builder's source
// slice, and still sees the frozen copy.
func TestSnapshotFreezeBeforeReturn(t *testing.T) {
	source := []SnapshotMessage{{Role: "user", Text: "before"}}
	mutated := make(chan struct{})
	svc, err := NewService(ServiceOpts{
		// The builder returns a snapshot whose Messages slice ALIASES the
		// test's source slice — exactly what a lazy builder may do.
		Snapshot: func(ctx context.Context, p Parent) (Snapshot, error) {
			return Snapshot{Messages: source}, nil
		},
		Answer: func(ctx context.Context, snap Snapshot, question string) (string, error) {
			// Unblocks only after the test mutated the source, so a leaked
			// alias would read "after".
			<-mutated
			return "seen:" + snap.Messages[0].Text, nil
		},
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	req, err := svc.Ask(context.Background(), Parent{Type: ParentConversation, ID: 4}, "q", "")
	if err != nil {
		t.Fatalf("ask: %v", err)
	}
	// Ask has returned → the snapshot must already be frozen.
	source[0] = SnapshotMessage{Role: "user", Text: "after"}
	ch := mustCh(t, svc, req.ID)
	close(mutated)
	ev := waitEvent(t, ch)
	if ev.Kind != EventAnswerDone || ev.Answer != "seen:before" {
		t.Fatalf("answer saw mutated source: %+v", ev)
	}
}

func TestSnapshotFailure(t *testing.T) {
	boom := errors.New("boom")
	svc := newSvc(t, ServiceOpts{
		Snapshot: func(ctx context.Context, p Parent) (Snapshot, error) { return Snapshot{}, boom },
		Answer:   instantAnswer("x"),
	})
	req, err := svc.Ask(context.Background(), Parent{Type: ParentConversation, ID: 5}, "q", "")
	if !errors.Is(err, boom) {
		t.Fatalf("ask error: got %v", err)
	}
	if req.State != StateFailed || !strings.Contains(req.Error, "boom") {
		t.Fatalf("failed request: %+v", req)
	}
	// The slot was released (this ask reaches the snapshot too, and fails).
	if _, err := svc.Ask(context.Background(), Parent{Type: ParentConversation, ID: 6}, "q", ""); err == nil {
		t.Fatalf("second ask should also fail at snapshot, got nil")
	}
}

func TestDedup(t *testing.T) {
	release := make(chan struct{})
	svc := newSvc(t, ServiceOpts{Answer: blockingAnswer(release)})
	p := Parent{Type: ParentTaskChat, ID: 8}

	first, err := svc.Ask(context.Background(), p, "question", "client-1")
	if err != nil {
		t.Fatalf("ask: %v", err)
	}
	// Same (parent, requestID) while running → busy.
	if _, err := svc.Ask(context.Background(), p, "question", "client-1"); !errors.Is(err, ErrParentBusy) {
		t.Fatalf("dup while running: got %v", err)
	}
	// Same requestID, different question → conflict (even while running).
	if _, err := svc.Ask(context.Background(), p, "different", "client-1"); !errors.Is(err, ErrIDConflict) {
		t.Fatalf("id conflict: got %v", err)
	}
	// The requestID is scoped to the parent: another parent reuses it.
	other, err := svc.Ask(context.Background(), Parent{Type: ParentTaskChat, ID: 9}, "question", "client-1")
	if err != nil {
		t.Fatalf("same requestID on other parent: %v", err)
	}
	ch1 := mustCh(t, svc, first.ID)
	ch2 := mustCh(t, svc, other.ID)
	close(release)
	if ev := waitEvent(t, ch1); ev.Kind != EventAnswerDone {
		t.Fatalf("first: got %q", ev.Kind)
	}
	if ev := waitEvent(t, ch2); ev.Kind != EventAnswerDone {
		t.Fatalf("other: got %q", ev.Kind)
	}
	replay, err := svc.Ask(context.Background(), p, "question", "client-1")
	if err != nil {
		t.Fatalf("replay ask: %v", err)
	}
	if replay.ID != first.ID || replay.State != StateDone || replay.Answer != "ok" {
		t.Fatalf("idempotent replay: %+v vs %+v", replay, first)
	}
}

func TestSubscribeReplayAfterDone(t *testing.T) {
	svc := newSvc(t, ServiceOpts{Answer: instantAnswer("answer text")})
	req, err := svc.Ask(context.Background(), Parent{Type: ParentConversation, ID: 1}, "q", "")
	if err != nil {
		t.Fatalf("ask: %v", err)
	}
	// Poll briefly for the terminal state (the goroutine is async).
	deadline := time.Now().Add(2 * time.Second)
	for {
		got, _ := svc.Get(req.ID)
		if got.State.Terminal() {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("request never finished")
		}
		time.Sleep(2 * time.Millisecond)
	}
	past, ch, ok := svc.Subscribe(req.ID)
	if !ok {
		t.Fatal("subscribe failed")
	}
	want := []EventKind{EventStarted, EventSnapshotTaken, EventAnswerDone}
	if len(past) != len(want) {
		t.Fatalf("replay: %+v", past)
	}
	for i, ev := range past {
		if ev.Kind != want[i] || ev.Seq != int64(i+1) {
			t.Fatalf("replay[%d]: %+v", i, ev)
		}
	}
	if ev, open := <-ch; open {
		t.Fatalf("channel should be closed for terminal request, got %+v", ev)
	}
}

func TestGetReturnsCopy(t *testing.T) {
	svc := newSvc(t, ServiceOpts{Answer: instantAnswer("x")})
	req, err := svc.Ask(context.Background(), Parent{Type: ParentConversation, ID: 2}, "q", "")
	if err != nil {
		t.Fatalf("ask: %v", err)
	}
	req.Question = "tampered"
	got, _ := svc.Get(req.ID)
	if got.Question != "q" {
		t.Fatalf("Get returned live state: %+v", got)
	}
}
