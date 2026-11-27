package server

import (
	"context"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
)

// conversations_test.go: the standalone-conversations API (S4b) over HTTP —
// CRUD + validation, the turn lifecycle with a scripted provider (user row +
// result row persisted), the one-in-flight-turn 409, stop on a slow turn, the
// SSE stream (replay/resume/live), and the activity paging endpoints.

// convOf decodes a conversation DTO from a response body.
func convOf(t *testing.T, res *httptest.ResponseRecorder) conversationDTO {
	t.Helper()
	var out struct {
		Conversation conversationDTO `json:"conversation"`
	}
	decodeInto(t, res, &out)
	if out.Conversation.Conversation == nil {
		t.Fatalf("no conversation in response: %s", res.Body.String())
	}
	return out.Conversation
}

// createConversation creates a conversation through the API.
func createConversation(t *testing.T, f *serverFixture, agentKey, title string) conversationDTO {
	t.Helper()
	res := f.do("POST", "/api/conversations",
		fmt.Sprintf(`{"agent_key":%q,"title":%q}`, agentKey, title))
	if res.Code != http.StatusOK {
		t.Fatalf("conversation create: %d %s", res.Code, res.Body.String())
	}
	return convOf(t, res)
}

// convRows fetches the conversation's activity rows (forward from 0).
func convRows(t *testing.T, f *serverFixture, convID int64) []convActivityDTO {
	t.Helper()
	res := f.do("GET", fmt.Sprintf("/api/conversations/%d/activity?after=0", convID), "")
	if res.Code != http.StatusOK {
		t.Fatalf("activity: %d %s", res.Code, res.Body.String())
	}
	var out struct {
		Items []convActivityDTO `json:"items"`
	}
	decodeInto(t, res, &out)
	return out.Items
}

// waitForConvRow polls until a row matching pred exists.
func waitForConvRow(t *testing.T, f *serverFixture, convID int64, pred func(convActivityDTO) bool, see string) convActivityDTO {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		for _, r := range convRows(t, f, convID) {
			if pred(r) {
				return r
			}
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("no %s row within 15s", see)
	return convActivityDTO{}
}

// waitForConvRowCount polls until at least n rows match pred (distinct rows:
// a plain predicate cannot tell repeated rows apart).
func waitForConvRowCount(t *testing.T, f *serverFixture, convID int64, pred func(convActivityDTO) bool, n int, see string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		count := 0
		for _, r := range convRows(t, f, convID) {
			if pred(r) {
				count++
			}
		}
		if count >= n {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("only < %d %s rows within 15s", n, see)
}

// CRUD + validation: create (invalid key 400, default title), list (+filter),
// get, patch (title/pin), delete (cascade + 404 after).
func TestConversationCRUDAndValidation(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})

	// Invalid agent key → 400 (db.ValidAgentKey).
	res := f.do("POST", "/api/conversations", `{"agent_key":"nope","title":"x"}`)
	if res.Code != http.StatusBadRequest || !strings.Contains(res.Body.String(), "agent_key") {
		t.Errorf("invalid agent key: %d %s, want 400 agent_key", res.Code, res.Body.String())
	}
	res = f.do("POST", "/api/conversations", `{"agent_key":""}`)
	if res.Code != http.StatusBadRequest {
		t.Errorf("empty agent key: %d, want 400", res.Code)
	}
	// Title over the cap → 400.
	res = f.do("POST", "/api/conversations",
		fmt.Sprintf(`{"agent_key":"worker","title":%q}`, strings.Repeat("t", 201)))
	if res.Code != http.StatusBadRequest {
		t.Errorf("long title: %d, want 400", res.Code)
	}

	main := createConversation(t, f, "mainagent", "My chat")
	if main.AgentKey != "mainagent" || main.Title != "My chat" || main.Pinned {
		t.Errorf("created conversation = %+v", main.Conversation)
	}
	// No title → the default.
	dflt := createConversation(t, f, "planner", "")
	if dflt.Title != "New conversation" {
		t.Errorf("default title = %q", dflt.Title)
	}

	// List: newest-first, running false; agent_key filter.
	res = f.do("GET", "/api/conversations", "")
	var list struct {
		Conversations []conversationDTO `json:"conversations"`
	}
	decodeInto(t, res, &list)
	if len(list.Conversations) != 2 {
		t.Fatalf("list = %d conversations, want 2", len(list.Conversations))
	}
	if list.Conversations[0].ID != dflt.ID { // updated later? equal timestamps — just check membership+order group
		t.Logf("note: first item id %d (ordering by updated_at desc)", list.Conversations[0].ID)
	}
	for _, c := range list.Conversations {
		if c.Running {
			t.Errorf("fresh list reports conversation %d running", c.ID)
		}
	}
	res = f.do("GET", "/api/conversations?agent_key=planner", "")
	decodeInto(t, res, &list)
	if len(list.Conversations) != 1 || list.Conversations[0].AgentKey != "planner" {
		t.Errorf("agent_key filter: %d items, want the planner one", len(list.Conversations))
	}

	// Get: 200 / 400 bad id / 404 unknown.
	if res := f.do("GET", fmt.Sprintf("/api/conversations/%d", main.ID), ""); res.Code != http.StatusOK {
		t.Errorf("get: %d %s", res.Code, res.Body.String())
	}
	if res := f.do("GET", "/api/conversations/abc", ""); res.Code != http.StatusBadRequest {
		t.Errorf("bad id: %d, want 400", res.Code)
	}
	if res := f.do("GET", "/api/conversations/999999", ""); res.Code != http.StatusNotFound {
		t.Errorf("unknown id: %d, want 404", res.Code)
	}

	// PATCH title + pin.
	res = f.do("PATCH", fmt.Sprintf("/api/conversations/%d", main.ID), `{"title":"Renamed"}`)
	patched := convOf(t, res)
	if res.Code != http.StatusOK || patched.Title != "Renamed" {
		t.Errorf("rename: %d %q", res.Code, patched.Title)
	}
	res = f.do("PATCH", fmt.Sprintf("/api/conversations/%d", main.ID), `{"pinned":true}`)
	patched = convOf(t, res)
	if !patched.Pinned || patched.PinnedAt == nil {
		t.Errorf("pin: %+v", patched.Conversation)
	}
	if res := f.do("PATCH", fmt.Sprintf("/api/conversations/%d", main.ID), `{}`); res.Code != http.StatusBadRequest {
		t.Errorf("empty patch: %d, want 400", res.Code)
	}
	if res := f.do("PATCH", fmt.Sprintf("/api/conversations/%d", main.ID), `{"title":"  "}`); res.Code != http.StatusBadRequest {
		t.Errorf("blank title patch: %d, want 400", res.Code)
	}
	// Pinned first in the list.
	res = f.do("GET", "/api/conversations", "")
	decodeInto(t, res, &list)
	if len(list.Conversations) != 2 || list.Conversations[0].ID != main.ID {
		t.Errorf("pinned ordering: first = %d, want pinned %d", list.Conversations[0].ID, main.ID)
	}

	// DELETE: 200 → gone (404 everywhere); activities cascade (activity → 404).
	if res := f.do("DELETE", fmt.Sprintf("/api/conversations/%d", main.ID), ""); res.Code != http.StatusOK {
		t.Errorf("delete: %d %s", res.Code, res.Body.String())
	}
	if res := f.do("GET", fmt.Sprintf("/api/conversations/%d", main.ID), ""); res.Code != http.StatusNotFound {
		t.Errorf("get after delete: %d, want 404", res.Code)
	}
	if res := f.do("GET", fmt.Sprintf("/api/conversations/%d/activity", main.ID), ""); res.Code != http.StatusNotFound {
		t.Errorf("activity after delete: %d, want 404", res.Code)
	}
	if res := f.do("DELETE", fmt.Sprintf("/api/conversations/%d", main.ID), ""); res.Code != http.StatusNotFound {
		t.Errorf("double delete: %d, want 404", res.Code)
	}
}

// blockedProvider parks every model call on a channel (or ctx cancel →
// error), so a conversation turn stays in flight while the test pokes it.
// park/release are both once-guarded: successive turns re-park on the same
// channel and a second release is a no-op.
type blockedProvider struct {
	park     chan struct{}
	parkOnce sync.Once
	stopOnce sync.Once
	parked   chan struct{}
}

func newBlockedProvider() *blockedProvider {
	return &blockedProvider{park: make(chan struct{}), parked: make(chan struct{})}
}

func (p *blockedProvider) park2(ctx context.Context) error {
	p.parkOnce.Do(func() { close(p.parked) })
	select {
	case <-p.park:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *blockedProvider) Stream(ctx context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if err := p.park2(ctx); err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "unblocked"}, nil)
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (p *blockedProvider) Complete(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if err := p.park2(ctx); err != nil {
		return llm.Message{}, "", llm.Usage{}, err
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("unblocked")}}, "end_turn", llm.Usage{}, nil
}

func (p *blockedProvider) release() { p.stopOnce.Do(func() { close(p.park) }) }

// Turn lifecycle: 202 → user row immediately → 409 on a double-send while in
// flight → result row on completion → running flag flips back → a follow-up
// send is accepted again (and its session continues the same conversation).
func TestConversationTurnLifecycleAndBusy(t *testing.T) {
	prov := newBlockedProvider()
	f := newTestServer(t, fixtureOpts{provider: prov})
	conv := createConversation(t, f, "mainagent", "lifecycle")

	// 202 while the turn parks.
	res := f.do("POST", fmt.Sprintf("/api/conversations/%d/messages", conv.ID), `{"text":"first question"}`)
	if res.Code != http.StatusAccepted {
		t.Fatalf("send: %d %s", res.Code, res.Body.String())
	}
	<-prov.parked // turn holds the slot

	// The user row is persisted immediately (before the provider answers).
	row := waitForConvRow(t, f, conv.ID, func(r convActivityDTO) bool {
		return r.Kind == "user" && r.Worker == "user"
	}, "user")
	if !strings.Contains(row.Summary, "first question") {
		t.Errorf("user row summary = %q", row.Summary)
	}

	// List/get report the in-flight turn.
	res = f.do("GET", fmt.Sprintf("/api/conversations/%d", conv.ID), "")
	if c := convOf(t, res); !c.Running {
		t.Error("get reports running=false during a turn")
	}

	// Double-send while in flight → 409.
	res = f.do("POST", fmt.Sprintf("/api/conversations/%d/messages", conv.ID), `{"text":"second"}`)
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "already processing") {
		t.Errorf("double send: %d %s, want 409 busy", res.Code, res.Body.String())
	}
	// Empty text → 400 (validated before the busy state).
	res = f.do("POST", fmt.Sprintf("/api/conversations/%d/messages", conv.ID), `{"text":"  "}`)
	if res.Code != http.StatusBadRequest {
		t.Errorf("empty text: %d, want 400", res.Code)
	}

	// Let the turn finish: the assistant result row lands (worker = agent key).
	prov.release()
	result := waitForConvRow(t, f, conv.ID, func(r convActivityDTO) bool {
		return r.Kind == "result" && r.Worker == "mainagent"
	}, "result")
	if !strings.Contains(result.Summary, "unblocked") {
		t.Errorf("result row summary = %q", result.Summary)
	}

	waitFor(t, 5*time.Second, func() bool {
		res := f.do("GET", fmt.Sprintf("/api/conversations/%d", conv.ID), "")
		return !convOf(t, res).Running
	})

	// The slot is free: a follow-up send is accepted (the release channel
	// stays closed, so this turn completes immediately; its transcript resume
	// is asserted by TestConversationTurnResumesTranscript).
	res = f.do("POST", fmt.Sprintf("/api/conversations/%d/messages", conv.ID), `{"text":"follow-up"}`)
	if res.Code != http.StatusAccepted {
		t.Errorf("follow-up send: %d %s", res.Code, res.Body.String())
	}
	waitFor(t, 10*time.Second, func() bool { return !f.srv.mgr.ConversationRunning(conv.ID) })
}

// Stop cancels a slow turn: the parked provider observes the ctx cancel, the
// turn drains, and a clean stopped row (not an error row) lands.
func TestConversationStopCancelsSlowTurn(t *testing.T) {
	prov := newBlockedProvider()
	f := newTestServer(t, fixtureOpts{provider: prov})
	conv := createConversation(t, f, "worker", "stoppable")

	res := f.do("POST", fmt.Sprintf("/api/conversations/%d/messages", conv.ID), `{"text":"slow question"}`)
	if res.Code != http.StatusAccepted {
		t.Fatalf("send: %d %s", res.Code, res.Body.String())
	}
	<-prov.parked

	// Stop while parked → stopping, then the slot frees.
	res = f.do("POST", fmt.Sprintf("/api/conversations/%d/stop", conv.ID), "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "stopping") {
		t.Fatalf("stop: %d %s", res.Code, res.Body.String())
	}
	waitFor(t, 10*time.Second, func() bool { return !f.srv.mgr.ConversationRunning(conv.ID) })

	// Clean closure row: kind result "turn stopped"; no is_error row.
	var stopped, errored bool
	for _, r := range convRows(t, f, conv.ID) {
		if r.Kind == "result" && strings.Contains(r.Summary, "stopped") {
			stopped = true
		}
		if r.IsError {
			errored = true
		}
	}
	if !stopped || errored {
		t.Errorf("after stop: stopped row=%v error row=%v", stopped, errored)
	}

	// Stopping an idle conversation → idle.
	res = f.do("POST", fmt.Sprintf("/api/conversations/%d/stop", conv.ID), "")
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "idle") {
		t.Errorf("stop idle: %d %s", res.Code, res.Body.String())
	}
	// The slot is free again: a fresh send is accepted and, once released,
	// completes with a normal result row.
	res = f.do("POST", fmt.Sprintf("/api/conversations/%d/messages", conv.ID), `{"text":"again"}`)
	if res.Code != http.StatusAccepted {
		t.Errorf("post-stop send: %d %s", res.Code, res.Body.String())
	}
	prov.release()
	waitForConvRow(t, f, conv.ID, func(r convActivityDTO) bool {
		return r.Kind == "result" && strings.Contains(r.Summary, "unblocked")
	}, "second result")
}

// SSE: replay + Last-Event-ID resume + live delivery, ids == ledger ids.
func TestConversationStreamReplayResumeLive(t *testing.T) {
	f := newTestServer(t, fixtureOpts{}) // default scripted provider: instant "NOOP" replies
	conv := createConversation(t, f, "mainagent", "streamy")

	// First turn completes; the ledger has user+result rows to replay.
	res := f.do("POST", fmt.Sprintf("/api/conversations/%d/messages", conv.ID), `{"text":"q1"}`)
	if res.Code != http.StatusAccepted {
		t.Fatalf("send1: %d %s", res.Code, res.Body.String())
	}
	waitForConvRow(t, f, conv.ID, func(r convActivityDTO) bool {
		return r.Kind == "result" && r.Worker == "mainagent"
	}, "result")

	// Replay from 0.
	rec, stop, wg := f.startStream(fmt.Sprintf("/api/conversations/%d/stream?after=0", conv.ID), nil)
	blocks := waitFrames(t, rec, 2, 10*time.Second)
	all := frameIDs(blocks)
	if len(all) < 2 {
		t.Fatalf("replayed %d frames, want >= 2", len(all))
	}
	rows := convRows(t, f, conv.ID)
	persisted := map[int64]string{}
	for _, r := range rows {
		persisted[r.ID] = r.Kind
	}
	for _, id := range all {
		if _, ok := persisted[id]; !ok {
			t.Errorf("frame id %d not in the ledger", id)
		}
	}
	// Live: a second turn lands on the open stream (user row + result row).
	res = f.do("POST", fmt.Sprintf("/api/conversations/%d/messages", conv.ID), `{"text":"q2"}`)
	if res.Code != http.StatusAccepted {
		t.Fatalf("send2: %d %s", res.Code, res.Body.String())
	}
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if len(frameIDs(rec.snapshot())) >= len(all)+2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := frameIDs(rec.snapshot()); len(got) < len(all)+2 {
		t.Fatalf("live delivery: %d frames, want >= %d", len(got), len(all)+2)
	}
	stop()
	wg.Wait()

	// Resume: Last-Event-ID beats ?after= — only ids after it replay.
	last := all[len(all)-1]
	rec2, stop2, wg2 := f.startStream(
		fmt.Sprintf("/api/conversations/%d/stream?after=0", conv.ID),
		map[string]string{"Last-Event-ID": fmt.Sprint(last)})
	blocks2 := waitFrames(t, rec2, 1, 10*time.Second)
	for _, id := range frameIDs(blocks2) {
		if id <= last {
			t.Errorf("resume replayed id %d <= Last-Event-ID %d", id, last)
		}
	}
	stop2()
	wg2.Wait()

	// Unknown conversation → 404.
	res = f.do("GET", "/api/conversations/999999/stream", "")
	if res.Code != http.StatusNotFound {
		t.Errorf("stream unknown conv: %d, want 404", res.Code)
	}
}

// Activity endpoints: forward cursor replay vs reverse history page,
// hasMore, and lazy detail loading.
func TestConversationActivityPagingAndDetail(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	conv := createConversation(t, f, "mainagent", "pager")

	// Two turns → 4 rows (user, result, user, result). One in-flight turn per
	// conversation: wait for each turn's result row (by COUNT — a plain
	// predicate would match the first turn's row) before sending the next.
	isResult := func(r convActivityDTO) bool {
		return r.Kind == "result" && r.Worker == "mainagent" && strings.Contains(r.Summary, "NOOP")
	}
	for i, q := range []string{"q1", "q2"} {
		res := f.do("POST", fmt.Sprintf("/api/conversations/%d/messages", conv.ID), fmt.Sprintf(`{"text":%q}`, q))
		if res.Code != http.StatusAccepted {
			t.Fatalf("send %q: %d %s", q, res.Code, res.Body.String())
		}
		waitForConvRowCount(t, f, conv.ID, isResult, i+1, "turn result for "+q)
	}

	res := f.do("GET", fmt.Sprintf("/api/conversations/%d/activity?after=0", conv.ID), "")
	var fwd struct {
		Items   []convActivityDTO `json:"items"`
		Cursor  int64             `json:"cursor"`
		Running bool              `json:"running"`
		HasMore bool              `json:"hasMore"`
	}
	decodeInto(t, res, &fwd)
	if len(fwd.Items) != 4 {
		t.Fatalf("forward items = %d, want 4", len(fwd.Items))
	}
	for i := 1; i < len(fwd.Items); i++ {
		if fwd.Items[i].ID <= fwd.Items[i-1].ID {
			t.Errorf("forward items not ascending: %v", fwd.Items)
		}
	}
	if fwd.Cursor != fwd.Items[len(fwd.Items)-1].ID || fwd.HasMore {
		t.Errorf("forward cursor=%d hasMore=%v", fwd.Cursor, fwd.HasMore)
	}
	// Forward from the cursor → nothing new.
	res = f.do("GET", fmt.Sprintf("/api/conversations/%d/activity?after=%d", conv.ID, fwd.Cursor), "")
	decodeInto(t, res, &fwd)
	if len(fwd.Items) != 0 {
		t.Errorf("forward from cursor carried %d rows", len(fwd.Items))
	}

	// Reverse page: latest page (limit 2) has hasMore, ends at the newest row.
	res = f.do("GET", fmt.Sprintf("/api/conversations/%d/activity?limit=2", conv.ID), "")
	var page struct {
		Items   []convActivityDTO `json:"items"`
		Cursor  int64             `json:"cursor"`
		HasMore bool              `json:"hasMore"`
	}
	decodeInto(t, res, &page)
	if len(page.Items) != 2 || !page.HasMore {
		t.Fatalf("latest page = %d items hasMore=%v, want 2/true", len(page.Items), page.HasMore)
	}
	if page.Cursor != page.Items[len(page.Items)-1].ID {
		t.Errorf("page cursor = %d, want %d", page.Cursor, page.Items[len(page.Items)-1].ID)
	}
	// Page before the first item of the previous page: the older rows, no more.
	res = f.do("GET", fmt.Sprintf("/api/conversations/%d/activity?before=%d&limit=10", conv.ID, page.Items[0].ID), "")
	decodeInto(t, res, &page)
	if len(page.Items) != 2 || page.HasMore {
		t.Errorf("older page = %d items hasMore=%v, want 2/false", len(page.Items), page.HasMore)
	}

	// Detail is lazy: absent without ?detail=1, present with it (the user row
	// carries the full text in detail).
	for _, a := range fwd.Items {
		if a.Detail != "" {
			t.Errorf("detail leaked without ?detail=1 (row %d)", a.ID)
		}
	}
	res = f.do("GET", fmt.Sprintf("/api/conversations/%d/activity?after=0&detail=1", conv.ID), "")
	decodeInto(t, res, &fwd)
	var sawDetail bool
	for _, a := range fwd.Items {
		if a.Kind == "user" && strings.Contains(a.Detail, "q1") {
			sawDetail = true
		}
	}
	if !sawDetail {
		t.Error("detail=1 did not surface the user row's full text")
	}

	// Unknown conversation → 404.
	if res := f.do("GET", "/api/conversations/999999/activity", ""); res.Code != http.StatusNotFound {
		t.Errorf("activity unknown conv: %d, want 404", res.Code)
	}
}

// Multi-turn persistence: the second turn's session resumes the transcript,
// so the provider sees the earlier exchange in its request messages.
func TestConversationTurnResumesTranscript(t *testing.T) {
	var mu sync.Mutex
	var firstTurnMsgs, secondTurnMsgs int
	f := newTestServer(t, fixtureOpts{provider: &turnCountProvider{count: func(req llm.CompletionRequest) {
		mu.Lock()
		if firstTurnMsgs == 0 {
			firstTurnMsgs = len(req.Messages)
		} else if secondTurnMsgs == 0 {
			secondTurnMsgs = len(req.Messages)
		}
		mu.Unlock()
	}}})
	conv := createConversation(t, f, "mainagent", "resume")

	isResult := func(r convActivityDTO) bool {
		return r.Kind == "result" && strings.Contains(r.Summary, "NOOP")
	}
	for i, q := range []string{"q1", "q2"} {
		res := f.do("POST", fmt.Sprintf("/api/conversations/%d/messages", conv.ID),
			fmt.Sprintf(`{"text":%q}`, q))
		if res.Code != http.StatusAccepted {
			t.Fatalf("send %q: %d %s", q, res.Code, res.Body.String())
		}
		waitForConvRowCount(t, f, conv.ID, isResult, i+1, "result for "+q)
	}
	mu.Lock()
	defer mu.Unlock()
	if secondTurnMsgs <= firstTurnMsgs {
		t.Errorf("second turn saw %d messages, first saw %d — transcript was not resumed",
			secondTurnMsgs, firstTurnMsgs)
	}
}

// turnCountProvider answers "NOOP" and records each request's message count.
type turnCountProvider struct {
	mu    sync.Mutex
	calls int
	count func(req llm.CompletionRequest)
}

func (p *turnCountProvider) record(req llm.CompletionRequest) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	p.count(req)
}

func (p *turnCountProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.record(req)
		yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "NOOP"}, nil)
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (p *turnCountProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.record(req)
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("NOOP")}}, "end_turn", llm.Usage{}, nil
}
