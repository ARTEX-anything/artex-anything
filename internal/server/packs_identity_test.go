package server

// packs_identity_test.go: the pack-identity regressions at the HTTP layer —
// the UI sends the pack.yaml `name` (canonical identity), the seeded bundle
// directory differs, and both references must work end to end.

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Regression (the reported UI bug "unknown pack: software-dev"): POST
// /api/tasks with the pack.yaml `name` must start a task even when the
// bundle directory differs; the directory name keeps working (back-compat);
// unknown refs 404 with an instructive listing; the packs list carries both
// fields.
func TestTaskCreateAcceptsYamlNameAndDir(t *testing.T) {
	f := newTestServer(t, fixtureOpts{packDirName: "dev", packName: "software-dev"})

	// Canonical reference (what the UI sends from the packs list).
	res := f.do("POST", "/api/tasks", `{"pack":"software-dev","goal":"by yaml name"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("create by yaml name: %d %s", res.Code, res.Body.String())
	}
	var task struct {
		ID   int64  `json:"id"`
		Pack string `json:"pack"`
	}
	decodeInto(t, res, &task)
	if task.Pack != "software-dev" {
		t.Errorf("task pack = %q, want canonical software-dev", task.Pack)
	}
	f.do("POST", fmt.Sprintf("/api/tasks/%d/cancel", task.ID), "")

	// Back-compat: the bundle directory name.
	res = f.do("POST", "/api/tasks", `{"pack":"dev","goal":"by dir name"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("create by dir name: %d %s", res.Code, res.Body.String())
	}
	var task2 struct {
		ID   int64  `json:"id"`
		Pack string `json:"pack"`
	}
	decodeInto(t, res, &task2)
	if task2.Pack != "software-dev" {
		t.Errorf("task pack = %q, want canonical software-dev", task2.Pack)
	}
	f.do("POST", fmt.Sprintf("/api/tasks/%d/cancel", task2.ID), "")

	// Unknown ref: 404 listing the available pack by BOTH name and dir.
	res = f.do("POST", "/api/tasks", `{"pack":"nope","goal":"x"}`)
	if res.Code != http.StatusNotFound {
		t.Fatalf("unknown pack: %d %s, want 404", res.Code, res.Body.String())
	}
	for _, want := range []string{"nope", "software-dev", "dev"} {
		if !strings.Contains(res.Body.String(), want) {
			t.Errorf("404 body %q does not mention %q", res.Body.String(), want)
		}
	}

	// The packs list carries name (canonical) and dir (storage).
	res = f.do("GET", "/api/packs", "")
	if res.Code != http.StatusOK {
		t.Fatalf("packs list: %d %s", res.Code, res.Body.String())
	}
	var packs struct {
		Packs []packDTO `json:"packs"`
	}
	decodeInto(t, res, &packs)
	if len(packs.Packs) != 1 {
		t.Fatalf("packs = %+v, want one", packs.Packs)
	}
	if packs.Packs[0].Dir != "dev" || packs.Packs[0].Name != "software-dev" {
		t.Errorf("pack entry = %+v, want dir dev / name software-dev", packs.Packs[0])
	}
}

// Regression: a settled task read used to return result:null — the manager
// forgot the run entry on settle and the handler read the result off it.
// The settled result must survive the run's lifetime.
func TestTaskGetReturnsResultAfterSettle(t *testing.T) {
	f := newTestServer(t, fixtureOpts{})
	id := f.startTask("settle me")

	// The seeded origin goal keeps an uncancelled run on the heartbeat, so
	// settle through the cancel path (reason=stopped, like a goalless stop).
	if res := f.do("POST", fmt.Sprintf("/api/tasks/%d/cancel", id), ""); res.Code != http.StatusAccepted {
		t.Fatalf("cancel: %d %s", res.Code, res.Body.String())
	}

	var body struct {
		Running bool `json:"running"`
		Result  *struct {
			Reason string `json:"reason"`
		} `json:"result"`
	}
	waitFor(t, 15*time.Second, func() bool {
		res := f.do("GET", fmt.Sprintf("/api/tasks/%d", id), "")
		if res.Code != http.StatusOK {
			t.Fatalf("task get: %d %s", res.Code, res.Body.String())
		}
		decodeInto(t, res, &body)
		return !body.Running
	})
	if body.Result == nil {
		t.Fatalf("settled task returned result:null (the reported bug)")
	}
	if body.Result.Reason != "stopped" {
		t.Errorf("result reason = %q, want stopped", body.Result.Reason)
	}
}
