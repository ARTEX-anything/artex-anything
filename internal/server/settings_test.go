package server

import (
	"net/http"
	"testing"
	"time"

	"github.com/artex-anything/artex-anything/engine/loop"
	"github.com/artex-anything/artex-anything/internal/db"
)

// Settings round-trip: the default is DefaultWorkers (a fresh app.db has no
// row), PUT persists, 0 is accepted and stored as the follow-pack sentinel,
// negatives (and a missing field) are rejected, and the route is behind the
// same JWT gate as its neighbors.
func TestSettingsRoundTrip(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})

	res := f.do("GET", "/api/settings", "")
	if res.Code != http.StatusOK {
		t.Fatalf("GET settings: %d %s", res.Code, res.Body.String())
	}
	var out struct {
		Workers int `json:"workers"`
	}
	decodeInto(t, res, &out)
	if out.Workers != db.DefaultWorkers {
		t.Errorf("default workers = %d, want %d (fresh app.db)", out.Workers, db.DefaultWorkers)
	}

	// Override.
	res = f.do("PUT", "/api/settings", `{"workers":5}`)
	if res.Code != http.StatusOK {
		t.Fatalf("PUT workers=5: %d %s", res.Code, res.Body.String())
	}
	decodeInto(t, res, &out)
	if out.Workers != 5 {
		t.Errorf("PUT response workers = %d, want 5", out.Workers)
	}
	res = f.do("GET", "/api/settings", "")
	decodeInto(t, res, &out)
	if out.Workers != 5 {
		t.Errorf("workers after PUT = %d, want 5", out.Workers)
	}

	// Follow-pack sentinel: accepted and stored verbatim.
	res = f.do("PUT", "/api/settings", `{"workers":0}`)
	if res.Code != http.StatusOK {
		t.Fatalf("PUT workers=0: %d %s", res.Code, res.Body.String())
	}
	res = f.do("GET", "/api/settings", "")
	decodeInto(t, res, &out)
	if out.Workers != 0 {
		t.Errorf("workers after PUT 0 = %d, want 0 (follow-pack sentinel)", out.Workers)
	}

	// Negative → 400; missing field → 400; garbage body → 400.
	for _, body := range []string{`{"workers":-1}`, `{}`, `not json`} {
		res = f.do("PUT", "/api/settings", body)
		if res.Code != http.StatusBadRequest {
			t.Errorf("PUT %s: %d %s, want 400", body, res.Code, res.Body.String())
		}
	}
	// The rejected writes left the stored value untouched.
	res = f.do("GET", "/api/settings", "")
	decodeInto(t, res, &out)
	if out.Workers != 0 {
		t.Errorf("workers after rejected PUTs = %d, want 0", out.Workers)
	}

	// Auth gate: no token → 401, same as every other /api route.
	if res := f.doRaw("GET", "/api/settings", "", nil); res.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated GET settings: %d, want 401", res.Code)
	}
	if res := f.doRaw("PUT", "/api/settings", `{"workers":9}`, nil); res.Code != http.StatusUnauthorized {
		t.Errorf("unauthenticated PUT settings: %d, want 401", res.Code)
	}
}

// The stored workers setting is read PER task start (override beats the
// pack's tuning; the stored 0 follow-pack sentinel falls back to it), so a
// change applies to tasks started afterwards.
func TestWorkersSettingAppliesPerTaskStart(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})

	if res := f.do("PUT", "/api/settings", `{"workers":1}`); res.Code != http.StatusOK {
		t.Fatalf("PUT workers=1: %d %s", res.Code, res.Body.String())
	}
	id := f.startTask("override goal")
	waitFor(t, 10*time.Second, func() bool { return f.srv.mgr.RunOf(id) != nil })
	if got := f.srv.mgr.RunOf(id).Workers(); got != 1 {
		t.Errorf("run workers = %d, want 1 (runtime override beats pack tuning)", got)
	}
	f.settleTask(id)

	// Stored 0 = follow the pack's tuning: the fixture pack declares none,
	// so the engine default applies.
	if res := f.do("PUT", "/api/settings", `{"workers":0}`); res.Code != http.StatusOK {
		t.Fatalf("PUT workers=0: %d %s", res.Code, res.Body.String())
	}
	id2 := f.startTask("follow-pack goal")
	waitFor(t, 10*time.Second, func() bool { return f.srv.mgr.RunOf(id2) != nil })
	if got := f.srv.mgr.RunOf(id2).Workers(); got != loop.DefaultWorkers {
		t.Errorf("run workers = %d, want %d (pack fallback)", got, loop.DefaultWorkers)
	}
	f.settleTask(id2)
}
