package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/artex-anything/artex-anything/internal/sideq"
)

// side_questions_test.go: the side-question API (S5b) over HTTP — admission
// (202 + typed-error matrix), the per-request SSE stream, cancel, and the
// answer journalled onto the parent channel (conversation and task-chat).

// gatedAnswer is the injectable fake Answer: captures the snapshot/question,
// parks on a gate (ctx-aware) so tests can hold a request running, and
// returns a fixed answer on release.
type gatedAnswer struct {
	gate   chan struct{}
	parked chan struct{}
	once   sync.Once

	mu       sync.Mutex
	snap     sideq.Snapshot
	question string
	calls    int
}

func newGatedAnswer() *gatedAnswer {
	return &gatedAnswer{gate: make(chan struct{}), parked: make(chan struct{})}
}

func (a *gatedAnswer) answer(ctx context.Context, snap sideq.Snapshot, question string) (string, error) {
	a.mu.Lock()
	a.snap, a.question = snap, question
	a.calls++
	a.mu.Unlock()
	a.once.Do(func() { close(a.parked) })
	select {
	case <-a.gate:
		return "released side answer", nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (a *gatedAnswer) release() { close(a.gate) }

func (a *gatedAnswer) captured() (sideq.Snapshot, string, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.snap, a.question, a.calls
}

// ask posts one side-question admission.
func ask(t *testing.T, f *serverFixture, body string) (sideq.Request, *httptest.ResponseRecorder) {
	t.Helper()
	res := f.do("POST", "/api/side-questions", body)
	var out struct {
		Request sideq.Request `json:"request"`
	}
	if res.Code == http.StatusAccepted {
		decodeInto(t, res, &out)
	}
	return out.Request, res
}

// waitForState polls the service until the request reaches a terminal state.
func waitForState(t *testing.T, f *serverFixture, id string) sideq.Request {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		req, ok := f.srv.sideq.Get(id)
		if ok && req.State.Terminal() {
			return req
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("side question %s never reached a terminal state", id)
	return sideq.Request{}
}

// Full happy path over a conversation parent: 202, snapshot frozen from the
// ledger, SSE terminal event with the answer, answer journalled on the
// conversation, request_id idempotent replay + conflict.
func TestSideQuestionConversationFlow(t *testing.T) {
	fake := newGatedAnswer()
	f := newTestServer(t, fixtureOpts{sideAnswer: fake.answer})
	conv := createConversation(t, f, "mainagent", "sideqable")

	// Give the ledger a turn so the snapshot is non-empty.
	res := f.do("POST", fmt.Sprintf("/api/conversations/%d/messages", conv.ID), `{"text":"parent question"}`)
	if res.Code != http.StatusAccepted {
		t.Fatalf("send: %d %s", res.Code, res.Body.String())
	}
	waitForConvRow(t, f, conv.ID, func(r convActivityDTO) bool {
		return r.Kind == "result" && r.Worker == "mainagent"
	}, "turn result")

	// Admit (parked while running).
	req, res2 := ask(t, f, fmt.Sprintf(
		`{"parent":{"type":"conversation","id":%d},"question":"what did I ask?","request_id":"rq-1"}`, conv.ID))
	if res2.Code != http.StatusAccepted || req.ID == "" || req.State != sideq.StateRunning {
		t.Fatalf("ask: %d %s %+v", res2.Code, res2.Body.String(), req)
	}
	<-fake.parked // answer running

	// The snapshot froze the conversation ledger: the user row is in it.
	snap, q, calls := fake.captured()
	if q != "what did I ask?" || calls != 1 || snap.Parent.ID != conv.ID {
		t.Errorf("captured question=%q calls=%d parent=%+v", q, calls, snap.Parent)
	}
	found := false
	for _, m := range snap.Messages {
		if strings.Contains(m.Text, "parent question") {
			found = true
		}
	}
	if !found {
		t.Errorf("snapshot missed the user row: %+v", snap.Messages)
	}

	// SSE stream: started + snapshot_taken while the answer is parked; the
	// terminal event arrives once the gate releases.
	rec, stop, wg := f.startStream("/api/side-questions/"+req.ID+"/stream", nil)
	waitFrames(t, rec, 2, 10*time.Second)
	fake.release()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		blocks := rec.snapshot()
		payloads := framePayloads(t, blocks)
		if len(payloads) >= 3 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	blocks := rec.snapshot()
	stop()
	wg.Wait()
	payloads := framePayloads(t, blocks)
	last := payloads[len(payloads)-1]
	if last["kind"] != string(sideq.EventAnswerDone) || last["answer"] != "released side answer" {
		t.Errorf("terminal event = %+v", last)
	}
	// Seqs are 1-based and ordered.
	for i, p := range payloads {
		if s, _ := p["seq"].(float64); int(s) != i+1 {
			t.Errorf("event seq = %v at position %d", p["seq"], i)
		}
	}

	// The answer is journalled on the conversation (worker sideq, kind result).
	waitForConvRow(t, f, conv.ID, func(r convActivityDTO) bool {
		return r.Worker == "sideq" && r.Kind == "result" && strings.Contains(r.Summary, "released side answer")
	}, "sideq journal row")

	// Terminal state + idempotent replay of the same request_id.
	done := waitForState(t, f, req.ID)
	if done.State != sideq.StateDone || done.Answer != "released side answer" {
		t.Errorf("final request = %+v", done)
	}
	req2, res3 := ask(t, f, fmt.Sprintf(
		`{"parent":{"type":"conversation","id":%d},"question":"what did I ask?","request_id":"rq-1"}`, conv.ID))
	if res3.Code != http.StatusAccepted || req2.ID != req.ID || req2.State != sideq.StateDone {
		t.Errorf("idempotent replay: %d id=%s state=%s", res3.Code, req2.ID, req2.State)
	}
	// Same request_id, different question → 409 conflict.
	if _, res4 := ask(t, f, fmt.Sprintf(
		`{"parent":{"type":"conversation","id":%d},"question":"different","request_id":"rq-1"}`, conv.ID)); res4.Code != http.StatusConflict {
		t.Errorf("request_id conflict: %d %s, want 409", res4.Code, res4.Body.String())
	}
}

// Typed-error matrix and lifecycle conflicts: bad question/parent (400),
// unknown parents (404), non-intent node (409), parent busy (409),
// concurrency cap (429), cancel semantics, unknown ids.
func TestSideQuestionTypedErrors(t *testing.T) {
	fake := newGatedAnswer()
	f := newTestServer(t, fixtureOpts{sideAnswer: fake.answer, sideCap: 1})
	conv := createConversation(t, f, "mainagent", "errors")
	taskID := f.startTask("sideq errors goal")

	cases := []struct {
		name string
		body string
		want int
		see  string
	}{
		{"empty question", `{"parent":{"type":"conversation","id":` + fmt.Sprint(conv.ID) + `},"question":"  "}`, 400, "question"},
		{"long question", fmt.Sprintf(`{"parent":{"type":"conversation","id":%d},"question":%q}`, conv.ID, strings.Repeat("x", 4001)), 400, "question"},
		{"bad parent type", `{"parent":{"type":"nope","id":1},"question":"q"}`, 400, "parent.type"},
		{"missing parent id", `{"parent":{"type":"conversation"},"question":"q"}`, 400, "parent"},
		{"unknown conversation", `{"parent":{"type":"conversation","id":999999},"question":"q"}`, 404, "conversation not found"},
		{"unknown task-chat", `{"parent":{"type":"task-chat","id":999999},"question":"q"}`, 404, "unknown task"},
		{"unknown intent task", `{"parent":{"type":"intent","id":1,"task_id":999999},"question":"q"}`, 404, "unknown task"},
		{"unknown intent", fmt.Sprintf(`{"parent":{"type":"intent","id":999999,"task_id":%d},"question":"q"}`, taskID), 404, "not found"},
	}
	for _, tc := range cases {
		_, res := ask(t, f, tc.body)
		if res.Code != tc.want || !strings.Contains(res.Body.String(), tc.see) {
			t.Errorf("%s: %d %s, want %d containing %q", tc.name, res.Code, res.Body.String(), tc.want, tc.see)
		}
	}

	// A goal node under the intent parent → 409 not-an-intent.
	goalID, err := f.fixtureStore().AddNode(context.Background(), taskID, "goal",
		map[string]any{"criteria": "x"}, 0, "open", "origin")
	if err != nil {
		t.Fatal(err)
	}
	_, res := ask(t, f, fmt.Sprintf(
		`{"parent":{"type":"intent","id":%d,"task_id":%d},"question":"q"}`, goalID, taskID))
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "not an intent") {
		t.Errorf("goal node intent parent: %d %s, want 409", res.Code, res.Body.String())
	}

	// Parent busy: one running admission parks; a second on the same parent → 409.
	req, res2 := ask(t, f, fmt.Sprintf(`{"parent":{"type":"conversation","id":%d},"question":"first"}`, conv.ID))
	if res2.Code != http.StatusAccepted {
		t.Fatalf("first ask: %d %s", res2.Code, res2.Body.String())
	}
	<-fake.parked
	_, res3 := ask(t, f, fmt.Sprintf(`{"parent":{"type":"conversation","id":%d},"question":"second"}`, conv.ID))
	if res3.Code != http.StatusConflict || !strings.Contains(res3.Body.String(), "running") {
		t.Errorf("busy parent: %d %s, want 409", res3.Code, res3.Body.String())
	}

	// Process-wide cap (fixture cap 1): a DIFFERENT parent → 429.
	conv2 := createConversation(t, f, "worker", "cap")
	if _, res4 := ask(t, f, fmt.Sprintf(`{"parent":{"type":"conversation","id":%d},"question":"third"}`, conv2.ID)); res4.Code != http.StatusTooManyRequests {
		t.Errorf("cap: %d %s, want 429", res4.Code, res4.Body.String())
	}

	// Cancel the running request: 200, the answer observes the ctx cancel and
	// the request settles cancelled (no journal row — a failed answer must not
	// read as a result).
	if res := f.do("POST", "/api/side-questions/"+req.ID+"/cancel", ""); res.Code != http.StatusOK {
		t.Errorf("cancel: %d %s", res.Code, res.Body.String())
	}
	done := waitForState(t, f, req.ID)
	if done.State != sideq.StateCancelled {
		t.Errorf("cancelled state = %s", done.State)
	}
	if rows := convRows(t, f, conv.ID); len(rows) != 0 {
		t.Errorf("cancelled answer journalled %d rows, want 0", len(rows))
	}
	// Cancel again → 409 already done; cancel unknown → 404.
	if res := f.do("POST", "/api/side-questions/"+req.ID+"/cancel", ""); res.Code != http.StatusConflict {
		t.Errorf("double cancel: %d, want 409", res.Code)
	}
	if res := f.do("POST", "/api/side-questions/nope/cancel", ""); res.Code != http.StatusNotFound {
		t.Errorf("cancel unknown: %d, want 404", res.Code)
	}
	// Stream of an unknown request → 404.
	if res := f.do("GET", "/api/side-questions/nope/stream", ""); res.Code != http.StatusNotFound {
		t.Errorf("stream unknown: %d, want 404", res.Code)
	}

	// Release the gate; a fresh admission on the freed parent completes.
	fake.release()
	res5 := f.do("POST", "/api/side-questions",
		fmt.Sprintf(`{"parent":{"type":"conversation","id":%d},"question":"after"}`, conv.ID))
	if res5.Code != http.StatusAccepted {
		t.Fatalf("post-release ask: %d %s", res5.Code, res5.Body.String())
	}
	done2 := waitForState(t, f, req2ID(res5))
	if done2.State != sideq.StateDone {
		t.Errorf("post-release state = %s", done2.State)
	}
}

// req2ID digs the request id out of a 202 admission body.
func req2ID(res *httptest.ResponseRecorder) string {
	var out struct {
		Request sideq.Request `json:"request"`
	}
	_ = json.Unmarshal(res.Body.Bytes(), &out)
	return out.Request.ID
}

// Task-chat parent: the snapshot comes from the task ledger's main channel
// and the answer is journalled onto the task ledger (worker sideq, kind
// side, node 0). Intent parents additionally freeze the graph overview.
func TestSideQuestionTaskChatAndIntentParents(t *testing.T) {
	fake := newGatedAnswer()
	f := newTestServer(t, fixtureOpts{sideAnswer: fake.answer})
	taskID := f.startTask("sideq parents goal")

	// A main-channel row to freeze.
	res := f.do("POST", "/api/chat", fmt.Sprintf(`{"taskID":%d,"text":"chat about the docs"}`, taskID))
	if res.Code != http.StatusAccepted {
		t.Fatalf("chat: %d %s", res.Code, res.Body.String())
	}
	waitFor(t, 15*time.Second, func() bool {
		rows, err := f.fixtureStore().TailActivity(context.Background(), taskID, 0, 0)
		if err != nil {
			return false
		}
		for _, r := range rows {
			if r.Worker == "main" && r.Kind == "result" {
				return true
			}
		}
		return false
	})

	// Task-chat parent: parked admission, snapshot asserted, then release.
	req, res2 := ask(t, f, fmt.Sprintf(`{"parent":{"type":"task-chat","id":%d},"question":"status?"}`, taskID))
	if res2.Code != http.StatusAccepted {
		t.Fatalf("task-chat ask: %d %s", res2.Code, res2.Body.String())
	}
	<-fake.parked
	snap, _, _ := fake.captured()
	found := false
	for _, m := range snap.Messages {
		if strings.Contains(m.Text, "chat about the docs") {
			found = true
		}
	}
	if !found {
		t.Errorf("task-chat snapshot missed the main row: %+v", snap.Messages)
	}
	fake.release()
	done := waitForState(t, f, req.ID)
	if done.State != sideq.StateDone {
		t.Fatalf("task-chat answer state = %s (%s)", done.State, done.Error)
	}
	// Journalled on the task ledger: worker sideq, kind side, node 0.
	rows, err := f.fixtureStore().TailActivity(context.Background(), taskID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	journalled := false
	for _, r := range rows {
		if r.Worker == "sideq" && r.Kind == "side" && strings.Contains(r.Summary, "released side answer") {
			journalled = true
		}
	}
	if !journalled {
		t.Error("task-chat answer not journalled on the task ledger")
	}

	// Intent parent: the snapshot freezes the worker transcript (empty here —
	// no transcript file) plus the pack's graph overview.
	fake2 := newGatedAnswer()
	f2 := newTestServer(t, fixtureOpts{sideAnswer: fake2.answer})
	task2 := f2.startTask("sideq intent goal")
	intent2 := f2.seedIntent(task2, "intent for sideq")
	reqI, resI := ask(t, f2, fmt.Sprintf(
		`{"parent":{"type":"intent","id":%d,"task_id":%d},"question":"what is the worker doing?"}`, intent2, task2))
	if resI.Code != http.StatusAccepted {
		t.Fatalf("intent ask: %d %s", resI.Code, resI.Body.String())
	}
	<-fake2.parked
	snapI, _, _ := fake2.captured()
	if snapI.Parent.Type != sideq.ParentIntent || snapI.Parent.ID != intent2 || snapI.Parent.TaskID != task2 {
		t.Errorf("intent parent = %+v", snapI.Parent)
	}
	if snapI.Overview == "" {
		t.Error("intent snapshot carries no graph overview")
	}
	fake2.release()
	doneI := waitForState(t, f2, reqI.ID)
	if doneI.State != sideq.StateDone {
		t.Errorf("intent answer state = %s (%s)", doneI.State, doneI.Error)
	}
}
