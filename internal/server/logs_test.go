package server

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// --- ring unit behavior ----------------------------------------------------------

func TestLogRingCapacityAndSeq(t *testing.T) {
	r := newLogRing()
	for i := 0; i < logRingCapacity+50; i++ {
		r.append("line")
	}
	entries := r.since(0)
	if len(entries) != logRingCapacity {
		t.Fatalf("ring holds %d entries, want %d", len(entries), logRingCapacity)
	}
	// Monotonic seq, oldest evicted: the first surviving entry is #51.
	if entries[0].Seq != 51 || entries[len(entries)-1].Seq != logRingCapacity+50 {
		t.Errorf("seq range = %d..%d, want 51..%d", entries[0].Seq, entries[len(entries)-1].Seq, logRingCapacity+50)
	}
	for i := 1; i < len(entries); i++ {
		if entries[i].Seq != entries[i-1].Seq+1 {
			t.Fatalf("seq gap at %d: %d after %d", i, entries[i].Seq, entries[i-1].Seq)
		}
	}
	// since() filters strictly.
	if got := r.since(logRingCapacity + 40); len(got) != 10 {
		t.Errorf("since(%d) returned %d entries, want 10", logRingCapacity+40, len(got))
	}
}

func TestLogRingSubscribe(t *testing.T) {
	r := newLogRing()
	ch, unsub := r.subscribe()
	r.append("one")
	if got := <-ch; got.Seq != 1 || got.Line != "one" {
		t.Fatalf("sub received %+v", got)
	}
	unsub()
	r.append("two")
	// After unsubscribing the channel stays empty (select-default drop path).
	select {
	case e := <-ch:
		t.Fatalf("received after unsub: %+v", e)
	default:
	}
}

// --- SSE stream -------------------------------------------------------------------

func logFrameSeqs(blocks []string) []int64 {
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

// Full contract: replay from since, Last-Event-ID precedence, and live tail
// fed from the server's own Logf path (the deprecated ?token= route logs).
func TestLogsStreamReplayResumeAndLive(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})

	// Seed the ring through the wired s.logf (the same call path handlers
	// use). Boot already logged ("setup password initialized"), so the first
	// seeded seq is whatever the ring holds now + 1.
	boot := len(f.srv.ring.since(0))
	for i := 1; i <= 5; i++ {
		f.srv.logf("seeded line %d", i)
	}

	// Full backlog (since=0) replays everything, boot line included.
	rec, stop, wg := f.startStream("/api/logs/stream?since=0", nil)
	blocks := waitFrames(t, rec, boot+5, 10*time.Second)
	seqs := logFrameSeqs(blocks)
	if len(seqs) != boot+5 || seqs[0] != 1 {
		t.Fatalf("replay seqs = %v, want 1..%d", seqs, boot+5)
	}
	for i := 1; i < len(seqs); i++ {
		if seqs[i] != seqs[i-1]+1 {
			t.Fatalf("replay seq gap: %v", seqs)
		}
	}
	if !strings.Contains(strings.Join(blocks, ""), "seeded line 5") {
		t.Fatalf("replay missing seeded lines: %q", blocks)
	}
	stop()
	wg.Wait()

	// since = last seeded seq skips everything up to it.
	lastSeeded := boot + 5
	rec2, stop2, wg2 := f.startStream(fmt.Sprintf("/api/logs/stream?since=%d", lastSeeded-2), nil)
	blocks2 := waitFrames(t, rec2, 2, 10*time.Second)
	for _, seq := range logFrameSeqs(blocks2) {
		if seq <= int64(lastSeeded-2) {
			t.Errorf("since=%d replayed seq %d", lastSeeded-2, seq)
		}
	}
	stop2()
	wg2.Wait()

	// Last-Event-ID beats ?since=: resuming two lines back replays exactly
	// the tail, even though ?since=0 asked for the full backlog.
	rec3, stop3, wg3 := f.startStream("/api/logs/stream?since=0",
		map[string]string{"Last-Event-ID": strconv.FormatInt(int64(lastSeeded-2), 10)})
	blocks3 := waitFrames(t, rec3, 2, 10*time.Second)
	seqs3 := logFrameSeqs(blocks3)
	if len(seqs3) != 2 || seqs3[0] != int64(lastSeeded-1) || seqs3[1] != int64(lastSeeded) {
		t.Fatalf("Last-Event-ID replay seqs = %v, want [%d %d]", seqs3, lastSeeded-1, lastSeeded)
	}
	stop3()
	wg3.Wait()

	// Live: a request that goes through a logging code path lands on the
	// open stream. (?token= query auth logs its deprecation warning — the
	// cookie/header resolvers log nothing, so this request carries none.)
	rec4, stop4, wg4 := f.startStream(fmt.Sprintf("/api/logs/stream?since=%d", lastSeeded), nil)
	waitFrames(t, rec4, 0, 100*time.Millisecond) // no replay expected
	res := f.doRaw("GET", "/api/tasks?token="+f.token, "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("query-token request: %d %s", res.Code, res.Body.String())
	}
	deadline := 10 * time.Second
	waitForNoFail(deadline, func() bool {
		return len(logFrameSeqs(rec4.snapshot())) >= 1 &&
			strings.Contains(strings.Join(rec4.snapshot(), ""), "deprecated ?token=")
	})
	if !strings.Contains(strings.Join(rec4.snapshot(), ""), "deprecated ?token=") {
		t.Fatalf("live log line never arrived; stream = %q", rec4.snapshot())
	}
	stop4()
	wg4.Wait()
}
