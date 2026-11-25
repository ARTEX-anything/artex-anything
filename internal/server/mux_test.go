package server

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

// The mux-order contract (the plan's #1 web-UI risk): the SPA fallback must
// NEVER swallow /api or SSE, _next/ assets resolve, unknown non-API routes
// fall back to the SPA. These tests run against the fake SPA UI before any
// real pages exist.
func TestMuxOrder(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})

	t.Run("api catch-all is a JSON 404, never the SPA", func(t *testing.T) {
		res := f.doRaw("GET", "/api/nonexistent", "", nil)
		if res.Code != http.StatusNotFound {
			t.Fatalf("/api/nonexistent: %d, want 404", res.Code)
		}
		if !strings.Contains(res.Body.String(), `"error"`) {
			t.Errorf("body = %q, want the JSON error shape", res.Body.String())
		}
		if strings.Contains(res.Body.String(), "spa-root") {
			t.Errorf("SPA fallback swallowed /api/nonexistent: %q", res.Body.String())
		}
	})

	t.Run("SSE route is auth-gated, not swallowed", func(t *testing.T) {
		res := f.doRaw("GET", "/api/tasks/1/activity/stream", "", nil)
		if res.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated stream: %d, want 401", res.Code)
		}
	})

	t.Run("unknown non-API route falls back to the SPA index", func(t *testing.T) {
		res := f.doRaw("GET", "/some/client-side/route", "", nil)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "spa-root") {
			t.Errorf("fallback: %d %q", res.Code, res.Body.String())
		}
	})

	t.Run("exact file wins", func(t *testing.T) {
		res := f.doRaw("GET", "/_next/static/chunk.js", "", nil)
		if res.Code != http.StatusOK || res.Body.String() != "js" {
			t.Errorf("_next asset: %d %q", res.Code, res.Body.String())
		}
		res = f.doRaw("GET", "/favicon.ico", "", nil)
		if res.Code != http.StatusOK || res.Body.String() != "icon" {
			t.Errorf("favicon: %d %q", res.Code, res.Body.String())
		}
	})

	t.Run("route dir resolves to its index.html", func(t *testing.T) {
		res := f.doRaw("GET", "/chat", "", nil)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "spa-chat-route") {
			t.Errorf("route dir: %d %q", res.Code, res.Body.String())
		}
	})

	t.Run(".html candidate resolves", func(t *testing.T) {
		res := f.doRaw("GET", "/about", "", nil)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "about") {
			t.Errorf(".html: %d %q", res.Code, res.Body.String())
		}
	})

	t.Run("static UI is read-only", func(t *testing.T) {
		res := f.doRaw("POST", "/whatever", "", nil)
		if res.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST static: %d, want 405", res.Code)
		}
	})

	t.Run("root serves the SPA index", func(t *testing.T) {
		res := f.doRaw("GET", "/", "", nil)
		if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "spa-root") {
			t.Errorf("root: %d %q", res.Code, res.Body.String())
		}
	})
}

// health and version are public (no token).
func TestHealthAndVersion(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	res := f.doRaw("GET", "/api/health", "", nil)
	if res.Code != http.StatusOK {
		t.Fatalf("health: %d", res.Code)
	}
	res = f.doRaw("GET", "/api/version", "", nil)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "test-model") {
		t.Errorf("version: %d %q", res.Code, res.Body.String())
	}
}

// Task lifecycle through the API: create → list → get → delete (refused
// while running, allowed after cancel).
func TestTaskLifecycle(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	id := f.startTask("lifecycle goal")

	res := f.do("GET", "/api/tasks?limit=10", "")
	var list struct {
		Tasks []struct {
			ID      int64 `json:"id"`
			Running bool  `json:"running"`
		} `json:"tasks"`
	}
	decodeInto(t, res, &list)
	if len(list.Tasks) != 1 || list.Tasks[0].ID != id {
		t.Fatalf("list: %+v", list.Tasks)
	}

	res = f.do("DELETE", "/api/tasks/"+formatID(id), "")
	if res.Code != http.StatusConflict {
		t.Errorf("delete while running: %d, want 409", res.Code)
	}

	res = f.do("POST", "/api/tasks/"+formatID(id)+"/cancel", "")
	if res.Code != http.StatusAccepted {
		t.Errorf("cancel: %d %s", res.Code, res.Body.String())
	}
	waitFor(t, 10*time.Second, func() bool { return f.srv.mgr.RunOf(id) == nil })

	res = f.do("DELETE", "/api/tasks/"+formatID(id), "")
	if res.Code != http.StatusOK {
		t.Errorf("delete after cancel: %d %s", res.Code, res.Body.String())
	}
	res = f.do("GET", "/api/tasks/"+formatID(id), "")
	if res.Code != http.StatusNotFound {
		t.Errorf("get after delete: %d, want 404", res.Code)
	}
}

// Concurrency cap surfaces as 409 on POST /api/tasks.
func TestTaskCreateAtCapacity(t *testing.T) {
	prov := &blockingProvider{release: make(chan struct{})}
	f := newTestServer(t, fixtureOpts{provider: prov, concurrency: 1})
	id := f.startTask("cap goal")
	waitFor(t, 5*time.Second, func() bool { return f.srv.mgr.RunOf(id) != nil })

	res := f.do("POST", "/api/tasks", `{"pack":"dev","goal":"second"}`)
	if res.Code != http.StatusConflict {
		t.Errorf("create at cap: %d %s, want 409", res.Code, res.Body.String())
	}

	prov.Release()
	f.do("POST", "/api/tasks/"+formatID(id)+"/cancel", "")
	waitFor(t, 10*time.Second, func() bool { return f.srv.mgr.RunOf(id) == nil })
}
