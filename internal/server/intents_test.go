package server

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine/store/storetest"
)

// intents_test.go: the per-intent supervision API (pause / resume / messages
// / intents list), driven over HTTP against a scripted engine run. The role
// routing keys off the engine's default prompts: the worker prompt embeds
// "role key worker" (engine/loop planner.go defaultWorkerPrompt), which is what
// the engine's own loop tests route on.

// supervisionPackYAML declares roles WITHOUT prompt files, so the engine
// falls back to its default prompts (the routing anchor above lives there).
const supervisionPackYAML = `apiVersion: artex-anything.dev/v1alpha1
name: dev
version: 0.0.1
description: supervision test pack
domain:
  entities:
    - name: item
      label: Item
      description: one item
      dedupKey: [name]
roles:
  - key: planner
    kind: planner
    maxTurns: 6
  - key: worker
    kind: worker
    maxTurns: 6
  - key: main
    kind: main
`

// roleGatedProvider routes worker-role model calls to a scripted worker and
// parks EVERY worker call on gate (context-cancel-aware, so a pause/shutdown
// aborts promptly); planner calls pass through. After the gate opens the
// worker script runs to completion — including the detached chat-message run
// (which is a worker-role call too).
type roleGatedProvider struct {
	planner *scriptProvider
	worker  *scriptProvider
	gate    chan struct{}
	parked  chan struct{}
	parkAll sync.Once
}

func (p *roleGatedProvider) isWorker(req llm.CompletionRequest) bool {
	return strings.Contains(strings.Join(req.System, "\n"), "role key worker")
}

func (p *roleGatedProvider) park(ctx context.Context) error {
	p.parkAll.Do(func() { close(p.parked) })
	select {
	case <-p.gate:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *roleGatedProvider) Stream(ctx context.Context, req llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	if !p.isWorker(req) {
		return p.planner.Stream(ctx, req)
	}
	return func(yield func(llm.StreamEvent, error) bool) {
		if err := p.park(ctx); err != nil {
			yield(llm.StreamEvent{}, err)
			return
		}
		for ev, err := range p.worker.Stream(ctx, req) {
			if !yield(ev, err) {
				return
			}
		}
	}
}

func (p *roleGatedProvider) Complete(ctx context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	if p.isWorker(req) {
		if err := p.park(ctx); err != nil {
			return llm.Message{}, "", llm.Usage{}, err
		}
		return p.worker.Complete(ctx, req)
	}
	return p.planner.Complete(ctx, req)
}

// seedIntent inserts one open intent node so a worker claims it without
// waiting on a scripted planner round.
func (f *serverFixture) seedIntent(taskID int64, summary string) int64 {
	f.t.Helper()
	id, err := f.fixtureStore().AddNode(context.Background(), taskID, "intent",
		map[string]any{"summary": summary}, 0, "open", "planner")
	if err != nil {
		f.t.Fatal(err)
	}
	return id
}

// fixtureStore is the fixture pack's concrete storetest store (the helper
// methods like Node live on the concrete type).
func (f *serverFixture) fixtureStore() *storetest.Store {
	f.t.Helper()
	st, ok := f.stores["dev"].(*storetest.Store)
	if !ok {
		f.t.Fatalf("fixture store for pack dev is %T, not a storetest.Store", f.stores["dev"])
	}
	return st
}

// intentStateOf reads an intent node's persisted state.
func (f *serverFixture) intentStateOf(intentID int64) string {
	f.t.Helper()
	n, ok := f.fixtureStore().Node(intentID)
	if !ok {
		return ""
	}
	return n.State
}

// framePayloads extracts the SSE data JSON payloads from captured blocks.
func framePayloads(t *testing.T, blocks []string) []map[string]any {
	t.Helper()
	re := regexp.MustCompile(`(?m)^data: (.*)$`)
	var out []map[string]any
	for _, b := range blocks {
		for _, m := range re.FindAllStringSubmatch(b, -1) {
			var v map[string]any
			if err := json.Unmarshal([]byte(m[1]), &v); err != nil {
				t.Fatalf("decoding frame %q: %v", m[1], err)
			}
			out = append(out, v)
		}
	}
	return out
}

// The full supervision flow over HTTP: list (live flag) → pause → message
// (202, engine journals the user row, detached run re-claims) → duplicate
// request_id → not-paused refusal → resume refusal → terminal validations.
func TestIntentSupervisionFlowOverHTTP(t *testing.T) {
	ctx := context.Background()
	gate := make(chan struct{})
	prov := &roleGatedProvider{
		planner: &scriptProvider{turns: []scriptTurn{{text: "NOOP"}}},
		worker:  &scriptProvider{turns: []scriptTurn{{text: "first attempt"}}},
		gate:    gate,
		parked:  make(chan struct{}),
	}
	f := newTestServer(t, fixtureOpts{provider: prov, packYAML: supervisionPackYAML})
	taskID := f.startTask("supervised goal")
	intentID := f.seedIntent(taskID, "pausable intent")

	<-prov.parked // the worker claimed the intent and is mid-intent
	waitFor(t, 15*time.Second, func() bool {
		return f.intentStateOf(intentID) == "running"
	})

	// List: the intent shows up with live=true.
	res := f.do("GET", fmt.Sprintf("/api/tasks/%d/intents", taskID), "")
	if res.Code != http.StatusOK {
		t.Fatalf("intents list: %d %s", res.Code, res.Body.String())
	}
	var list struct {
		Intents []intentDTO `json:"intents"`
	}
	decodeInto(t, res, &list)
	if len(list.Intents) != 1 {
		t.Fatalf("intents = %d, want 1", len(list.Intents))
	}
	if list.Intents[0].ID != intentID || !list.Intents[0].Live ||
		list.Intents[0].State != "running" || list.Intents[0].Summary != "pausable intent" {
		t.Errorf("intent entry = %+v", list.Intents[0])
	}

	// Pause → durable paused state, live flag drops.
	res = f.do("POST", fmt.Sprintf("/api/tasks/%d/intents/%d/pause", taskID, intentID), "")
	if res.Code != http.StatusOK {
		t.Fatalf("pause: %d %s", res.Code, res.Body.String())
	}
	waitFor(t, 10*time.Second, func() bool { return f.intentStateOf(intentID) == "paused" })

	// Message the paused intent → 202; the engine journals the user row
	// (worker="user") BEFORE the detached run and CASes paused→running.
	msgPath := fmt.Sprintf("/api/tasks/%d/intents/%d/messages", taskID, intentID)
	res = f.do("POST", msgPath, `{"message":"pivot to the config files","request_id":"req-1"}`)
	if res.Code != http.StatusAccepted {
		t.Fatalf("message: %d %s", res.Code, res.Body.String())
	}
	waitFor(t, 15*time.Second, func() bool { return f.intentStateOf(intentID) == "running" })
	rows, err := f.fixtureStore().TailActivity(ctx, taskID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var userRow bool
	for _, r := range rows {
		if r.Worker == "user" && r.Kind == "user" && strings.Contains(r.Summary, "pivot to the config files") {
			userRow = true
		}
	}
	if !userRow {
		t.Error("no user activity row journalled ahead of the detached run")
	}

	// Duplicate request_id → conflict, deterministically (dedup precedes the
	// paused check).
	res = f.do("POST", msgPath, `{"message":"again","request_id":"req-1"}`)
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "duplicate request_id") {
		t.Errorf("duplicate request_id: %d %s, want 409 duplicate", res.Code, res.Body.String())
	}

	// A fresh id on a now-running intent → 409 not paused; resume likewise.
	res = f.do("POST", msgPath, `{"message":"another","request_id":"req-2"}`)
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "paused") {
		t.Errorf("message on running intent: %d %s, want 409 paused", res.Code, res.Body.String())
	}
	res = f.do("POST", fmt.Sprintf("/api/tasks/%d/intents/%d/resume", taskID, intentID), "")
	if res.Code != http.StatusConflict {
		t.Errorf("resume on running intent: %d %s, want 409", res.Code, res.Body.String())
	}

	// Let the detached run finish; the intent settles done.
	close(gate)
	waitFor(t, 20*time.Second, func() bool { return f.intentStateOf(intentID) == "done" })

	// Unknown intent → 404; non-intent node → 409.
	res = f.do("POST", fmt.Sprintf("/api/tasks/%d/intents/999999/pause", taskID), "")
	if res.Code != http.StatusNotFound {
		t.Errorf("pause unknown intent: %d %s, want 404", res.Code, res.Body.String())
	}
	goalID, err := f.fixtureStore().AddNode(ctx, taskID, "goal", map[string]any{"criteria": "x"}, 0, "open", "origin")
	if err != nil {
		t.Fatal(err)
	}
	res = f.do("POST", fmt.Sprintf("/api/tasks/%d/intents/%d/pause", taskID, goalID), "")
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "not an intent") {
		t.Errorf("pause a goal node: %d %s, want 409 not-an-intent", res.Code, res.Body.String())
	}

	// Request-shape validations (400/413) — checked before any lifecycle.
	for _, tc := range []struct {
		body string
		want int
		see  string
	}{
		{`{"message":"","request_id":"r"}`, http.StatusBadRequest, "message"},
		{fmt.Sprintf(`{"message":%q,"request_id":"r"}`, strings.Repeat("x", 4001)), http.StatusBadRequest, "4000"},
		{`{"message":"hi","request_id":"bad id!"}`, http.StatusBadRequest, "request_id"},
		{`{"message":"hi","request_id":""}`, http.StatusBadRequest, "request_id"},
		{`{"message":"hi","request_id":"` + strings.Repeat("a", 129) + `"}`, http.StatusBadRequest, "request_id"},
		{`{"message":"hi","pad":"` + strings.Repeat("p", 70*1024) + `"}`, http.StatusRequestEntityTooLarge, "large"},
	} {
		res := f.do("POST", msgPath, tc.body)
		if res.Code != tc.want || !strings.Contains(res.Body.String(), tc.see) {
			t.Errorf("body %q: %d %s, want %d containing %q", tc.body[:40], res.Code, res.Body.String(), tc.want, tc.see)
		}
	}

	// Settled task: no live run → supervision refused with 409.
	f.settleTask(taskID)
	res = f.do("POST", msgPath, `{"message":"late","request_id":"req-9"}`)
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "no live run") {
		t.Errorf("message on settled task: %d %s, want 409 no-live-run", res.Code, res.Body.String())
	}
	res = f.do("POST", fmt.Sprintf("/api/tasks/%d/intents/%d/pause", taskID, intentID), "")
	if res.Code != http.StatusConflict {
		t.Errorf("pause on settled task: %d %s, want 409", res.Code, res.Body.String())
	}
}

// The chat channels: planner-channel chat journals the planner user row and
// delivers the hint; the chat stream filters by ?channel=; the activity
// stream filters by ?node_id=.
func TestChatChannelsAndStreamFilters(t *testing.T) {
	ctx := context.Background()
	f := newTestServer(t, fixtureOpts{})
	taskID := f.startTask("channel goal")

	// planner channel → 202, worker="planner" user row, live run required.
	res := f.do("POST", "/api/chat", fmt.Sprintf(`{"taskID":%d,"text":"focus on the docs folder","channel":"planner"}`, taskID))
	if res.Code != http.StatusAccepted {
		t.Fatalf("planner chat: %d %s", res.Code, res.Body.String())
	}
	waitFor(t, 10*time.Second, func() bool {
		rows, err := f.fixtureStore().TailActivity(ctx, taskID, 0, 0)
		if err != nil {
			return false
		}
		for _, r := range rows {
			if r.Worker == "planner" && r.Kind == "user" && strings.Contains(r.Summary, "focus on the docs folder") {
				return true
			}
		}
		return false
	})

	// Unknown channel → 400.
	res = f.do("POST", "/api/chat", fmt.Sprintf(`{"taskID":%d,"text":"x","channel":"side"}`, taskID))
	if res.Code != http.StatusBadRequest {
		t.Errorf("bad channel: %d %s, want 400", res.Code, res.Body.String())
	}

	// A main turn too, so both channels have ledger rows.
	res = f.do("POST", "/api/chat", fmt.Sprintf(`{"taskID":%d,"text":"hello main"}`, taskID))
	if res.Code != http.StatusAccepted {
		t.Fatalf("main chat: %d %s", res.Code, res.Body.String())
	}
	f.settleTask(taskID) // replay source

	// chat/stream?channel=planner carries planner rows only.
	rec, stop, wg := f.startStream(fmt.Sprintf("/api/tasks/%d/chat/stream?channel=planner&after=0", taskID), nil)
	frames := waitFrames(t, rec, 1, 10*time.Second)
	for _, p := range framePayloads(t, frames) {
		if w, _ := p["worker"].(string); w != "planner" {
			t.Errorf("planner stream carried worker=%v", p["worker"])
		}
	}
	stop()
	wg.Wait()

	// chat/stream?channel=main carries main rows only.
	rec2, stop2, wg2 := f.startStream(fmt.Sprintf("/api/tasks/%d/chat/stream?channel=main&after=0", taskID), nil)
	frames2 := waitFrames(t, rec2, 1, 10*time.Second)
	for _, p := range framePayloads(t, frames2) {
		if w, _ := p["worker"].(string); w != "main" {
			t.Errorf("main stream carried worker=%v", p["worker"])
		}
	}
	stop2()
	wg2.Wait()

	// chat/stream with a bogus channel → 400.
	if res := f.do("GET", fmt.Sprintf("/api/tasks/%d/chat/stream?channel=nope", taskID), ""); res.Code != http.StatusBadRequest {
		t.Errorf("bogus chat channel: %d, want 400", res.Code)
	}

	// activity/stream?node_id= — exact node match on replay rows.
	if _, err := f.fixtureStore().AppendActivity(ctx, taskID, 42, "engine", "hint", "", "node 42 row", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := f.fixtureStore().AppendActivity(ctx, taskID, 7, "engine", "hint", "", "node 7 row", ""); err != nil {
		t.Fatal(err)
	}
	rec3, stop3, wg3 := f.startStream(fmt.Sprintf("/api/tasks/%d/activity/stream?after=0&node_id=42", taskID), nil)
	blocks := waitFrames(t, rec3, 1, 10*time.Second)
	ids := frameIDs(blocks)
	rows, err := f.fixtureStore().TailActivity(ctx, taskID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var wantID int64
	for _, r := range rows {
		if r.NodeID == 42 {
			wantID = r.ID
		}
	}
	for _, id := range ids {
		if id != wantID {
			t.Errorf("node_id=42 stream carried row %d, want only %d", id, wantID)
		}
	}
	stop3()
	wg3.Wait()

	// Bad node_id → 400.
	res = f.do("GET", fmt.Sprintf("/api/tasks/%d/activity/stream?node_id=abc", taskID), "")
	if res.Code != http.StatusBadRequest {
		t.Errorf("bad node_id: %d, want 400", res.Code)
	}
}
