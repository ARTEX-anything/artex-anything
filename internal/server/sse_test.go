package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// frameRecorder wraps a ResponseWriter for direct SSE handler invocation in
// tests: frames are captured under a mutex (httptest.ResponseRecorder's
// bytes.Buffer is not concurrency-safe against a concurrent reader) and
// flushes are counted.
type frameRecorder struct {
	http.ResponseWriter
	mu      sync.Mutex
	blocks  []string
	flushes int
}

func (f *frameRecorder) Write(b []byte) (int, error) {
	f.mu.Lock()
	f.blocks = append(f.blocks, string(b))
	f.mu.Unlock()
	return f.ResponseWriter.Write(b)
}

func (f *frameRecorder) Flush() {
	f.flushes++
	if fl, ok := f.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (f *frameRecorder) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.blocks))
	copy(out, f.blocks)
	return out
}

// frameIDs extracts the SSE ids from captured blocks.
func frameIDs(blocks []string) []int64 {
	re := regexp.MustCompile(`(?m)^id: (\d+)$`)
	var out []int64
	for _, b := range blocks {
		for _, m := range re.FindAllStringSubmatch(b, -1) {
			n, _ := strconv.ParseInt(m[1], 10, 64)
			out = append(out, n)
		}
	}
	return out
}

// settleTask cancels a live run (the seeded origin goal keeps runs on the
// heartbeat; natural settle would wait for the round budget) and waits for
// the goroutine to land.
func (f *serverFixture) settleTask(taskID int64) {
	f.t.Helper()
	_, _ = f.srv.mgr.CancelTask(taskID)
	waitFor(f.t, 15*time.Second, func() bool { return f.srv.mgr.RunOf(taskID) == nil })
}

// startStream invokes the SSE handler on a goroutine with a cancellable
// request and returns the recorder plus a stop function.
func (f *serverFixture) startStream(path string, headers map[string]string) (*frameRecorder, context.CancelFunc, *sync.WaitGroup) {
	req := httptest.NewRequest("GET", path, nil)
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+f.token)
	req.Header.Set("Cookie", cookieName+"="+f.token)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := &frameRecorder{ResponseWriter: httptest.NewRecorder()}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		f.handler.ServeHTTP(rec, req)
	}()
	return rec, cancel, &wg
}

// waitFrames polls the recorder until at least n id-frames arrived.
func waitFrames(t *testing.T, rec *frameRecorder, n int, d time.Duration) []string {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if len(frameIDs(rec.snapshot())) >= n {
			return rec.snapshot()
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("only %d frames within %s (blocks: %q)", len(frameIDs(rec.snapshot())), d, rec.snapshot())
	return nil
}

// Full SSE contract: frames carry id == persisted activity ids, the
// Last-Event-ID header resumes exactly after it, and chat rows stream live.
func TestSSEReplayResumeAndLive(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	taskID := f.startTask("sse goal")

	// A settled run has rows to replay.
	f.settleTask(taskID)

	// Full backlog: after=0.
	rec, stop, wg := f.startStream(fmt.Sprintf("/api/tasks/%d/activity/stream?after=0", taskID), nil)
	blocks := waitFrames(t, rec, 2, 10*time.Second)
	all := frameIDs(blocks)
	if len(all) < 2 {
		t.Fatalf("expected >= 2 replayed frames, got %v", all)
	}
	// IDs are strictly increasing and match the ledger.
	for i := 1; i < len(all); i++ {
		if all[i] <= all[i-1] {
			t.Errorf("frame ids not ascending: %v", all)
		}
	}
	rows, err := f.stores["dev"].TailActivity(context.Background(), taskID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	persisted := map[int64]bool{}
	for _, r := range rows {
		persisted[r.ID] = true
	}
	for _, id := range all {
		if !persisted[id] {
			t.Errorf("frame id %d not in the ledger", id)
		}
	}

	// Resume after the first frame: Last-Event-ID beats ?after=.
	last := all[0]
	rec2, stop2, wg2 := f.startStream(
		fmt.Sprintf("/api/tasks/%d/activity/stream?after=0", taskID),
		map[string]string{"Last-Event-ID": strconv.FormatInt(last, 10)})
	blocks2 := waitFrames(t, rec2, 1, 10*time.Second)
	for _, id := range frameIDs(blocks2) {
		if id <= last {
			t.Errorf("resume replayed id %d <= Last-Event-ID %d", id, last)
		}
	}
	stop2()
	wg2.Wait()

	// Live: a chat turn lands on the open stream. Frame accounting is
	// ID-SET based, not count based: the stream first replays the pre-POST
	// main backlog (which includes the task-goal seed row), and a count
	// snapshot taken before the replay settles would misattribute replayed
	// frames to the chat turn. Pre-POST ids bound the replay; anything
	// outside the set after the POST must be the chat turn's own rows.
	rec3, stop3, wg3 := f.startStream(
		fmt.Sprintf("/api/tasks/%d/chat/stream", taskID), nil)
	rows2, err := f.stores["dev"].TailActivity(context.Background(), taskID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	preIDs := map[int64]bool{}
	preMain := map[int64]bool{}
	for _, r := range rows2 {
		preIDs[r.ID] = true
		if r.Worker == "main" {
			preMain[r.ID] = true
		}
	}
	deadline := time.Now().Add(15 * time.Second)
	replaySettled := func() bool {
		ids := frameIDs(rec3.snapshot())
		for id := range preMain {
			found := false
			for _, fid := range ids {
				if fid == id {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	}
	for time.Now().Before(deadline) && !replaySettled() {
		time.Sleep(20 * time.Millisecond)
	}
	if !replaySettled() {
		t.Fatalf("chat stream replay never delivered the pre-POST main rows")
	}
	res := f.do("POST", "/api/chat", fmt.Sprintf(`{"taskID":%d,"text":"hello main"}`, taskID))
	if res.Code != http.StatusAccepted {
		t.Fatalf("chat: %d %s", res.Code, res.Body.String())
	}
	var newIDs []int64
	for time.Now().Before(deadline) {
		newIDs = nil
		for _, id := range frameIDs(rec3.snapshot()) {
			if !preIDs[id] {
				newIDs = append(newIDs, id)
			}
		}
		if len(newIDs) >= 2 { // user row + assistant row
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Assert the streamed rows are the main-transcript rows (user + result).
	if len(newIDs) < 2 {
		t.Fatalf("chat stream carried %d post-POST frames, want >= 2", len(newIDs))
	}
	rows2, err = f.stores["dev"].TailActivity(context.Background(), taskID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	main := map[int64]string{}
	for _, r := range rows2 {
		if r.Worker == "main" {
			main[r.ID] = r.Kind
		}
	}
	var kinds []string
	for _, id := range newIDs {
		kinds = append(kinds, main[id])
	}
	if len(kinds) != 2 || kinds[0] != "user" || (kinds[1] != "result" && kinds[1] != "error") {
		t.Errorf("chat stream kinds = %v, want user,result", kinds)
	}
	stop()
	wg.Wait()
	stop3()
	wg3.Wait()
}

// SSE headers and the 20s ping frame.
func TestSSEHeadersAndPing(t *testing.T) {
	old := pingInterval
	pingInterval = 30 * time.Millisecond
	defer func() { pingInterval = old }()

	f := newTestServer(t, fixtureOpts{})
	taskID := f.startTask("ping goal")
	f.settleTask(taskID)

	rec, stop, wg := f.startStream(fmt.Sprintf("/api/tasks/%d/activity/stream", taskID), nil)
	defer func() { stop(); wg.Wait() }()

	waitFrames(t, rec, 1, 10*time.Second)
	waitForNoFail(2*time.Second, func() bool { return rec.flushes > 0 })
	if !waitForNoFail(3*time.Second, func() bool {
		return strings.Contains(strings.Join(rec.snapshot(), ""), ": ping")
	}) {
		t.Errorf("no ping comment frame within 3s")
	}
	// Headers were set before the first write.
	rr := rec.ResponseWriter.(*httptest.ResponseRecorder)
	if ct := rr.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("content-type = %q", ct)
	}
	if rr.Header().Get("X-Accel-Buffering") != "no" {
		t.Errorf("X-Accel-Buffering missing")
	}
}

// The ?token= query authorizes an SSE connect (EventSource fallback).
func TestSSEQueryToken(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	taskID := f.startTask("query-token goal")
	f.settleTask(taskID)

	req := httptest.NewRequest("GET", fmt.Sprintf("/api/tasks/%d/activity/stream?after=0&token=%s", taskID, f.token), nil)
	rec := &frameRecorder{ResponseWriter: httptest.NewRecorder()}
	ctx, cancel := context.WithCancel(req.Context())
	req = req.WithContext(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.handler.ServeHTTP(rec, req)
	}()
	waitFrames(t, rec, 1, 10*time.Second)
	cancel()
	<-done
}

// Activity REST endpoint: filters and detail inclusion.
func TestActivityEndpoint(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	taskID := f.startTask("activity goal")
	f.settleTask(taskID)

	res := f.do("GET", fmt.Sprintf("/api/tasks/%d/activity?after=0", taskID), "")
	var out struct {
		Activity []activityDTO `json:"activity"`
	}
	decodeInto(t, res, &out)
	if len(out.Activity) == 0 {
		t.Fatal("no activity rows")
	}
	for _, a := range out.Activity {
		if a.Detail != "" {
			t.Errorf("detail leaked without ?detail=1 (row %d)", a.ID)
		}
	}

	res = f.do("GET", fmt.Sprintf("/api/tasks/%d/activity?after=0&kind=round", taskID), "")
	decodeInto(t, res, &out)
	for _, a := range out.Activity {
		if a.Kind != "round" {
			t.Errorf("kind filter leaked: %q", a.Kind)
		}
	}

	res = f.do("GET", fmt.Sprintf("/api/tasks/%d/activity?after=0&detail=1", taskID), "")
	decodeInto(t, res, &out)
	var withDetail bool
	for _, a := range out.Activity {
		if a.Detail != "" {
			withDetail = true
		}
	}
	if !withDetail {
		t.Log("note: no rows carried detail in this fixture run (text-only turns)")
	}
}
