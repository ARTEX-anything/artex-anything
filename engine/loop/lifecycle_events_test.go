package loop

// Regression tests for the spawn/claim journal events (item 8): the Run
// start journals "worker pool started: N workers" (kind result, worker
// engine) and claimAndRun journals a kind=claim row per successful claim —
// each with Event.ID == the persisted activity row id.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/artex-anything/artex-anything/engine/store/storetest"
	"github.com/artex-anything/artex-anything/pack"
)

// rowByID reports whether an activity row with that exact id and kind exists
// in the ledger (the Event.ID == row id invariant).
func rowByID(st *storetest.Store, id int64, kind string) bool {
	for _, a := range st.Activity() {
		if a.ID == id && a.Kind == kind {
			return true
		}
	}
	return false
}

// Run start journals the pool spawn as a result row attributed to the engine.
func TestRunJournalsWorkerPoolSpawn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "spawn visibly", "")
	if err != nil {
		t.Fatal(err)
	}
	evs := &eventCollector{}
	cfg := runConfig(st, &scriptedProvider{turns: []scriptTurn{{text: "NOOP"}}}, task.ID, 3600)
	cfg.Tuning = pack.TuningSpec{Workers: 3, HeartbeatSeconds: 3600}
	cfg.Events = evs.add

	if _, err := Run(ctx, cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}

	found := false
	for _, ev := range evs.snapshot() {
		if ev.Kind == EventResult && ev.Worker == "engine" && strings.Contains(ev.Summary, "worker pool started: 3 workers") {
			found = true
			if ev.ID == 0 {
				t.Fatal("spawn Event has ID 0 — the id==row-id invariant is broken")
			}
			if !rowByID(st, ev.ID, "result") {
				t.Errorf("spawn Event id %d has no matching activity row", ev.ID)
			}
		}
	}
	if !found {
		t.Errorf("no worker-pool-spawn event; events:\n%+v", evs.snapshot())
	}
}

// claimAndRun journals a claim row per successful claim, attributed to the
// claiming worker and anchored to the intent node.
func TestClaimJournalsActivityAndEvent(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	st := storetest.New()
	task, err := st.CreateTask(ctx, "loop-test", "claim visibly", "")
	if err != nil {
		t.Fatal(err)
	}
	intentID := seedIntent(t, ctx, st, task.ID, "get claimed and journaled")
	evs := &eventCollector{}
	cfg := runConfig(st, &roleScriptedProvider{
		planner: &scriptedProvider{turns: []scriptTurn{
			{text: "NOOP"}, // planner rounds
		}},
		worker: &scriptedProvider{turns: []scriptTurn{
			{tools: []fakeToolUse{{
				name:  "record_fact",
				input: fmt.Sprintf(`{"summary":"worked once","evidence":"e","confidence":"observed","intent_id":%d}`, intentID),
			}}},
			{text: "done."},
		}},
	}, task.ID, 3600)
	cfg.Events = evs.add

	if _, err := Run(ctx, cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}

	found := false
	for _, ev := range evs.snapshot() {
		if ev.Kind == EventClaim && ev.Worker == "worker-0" && ev.NodeID == intentID {
			found = true
			if !strings.HasPrefix(ev.Summary, fmt.Sprintf("claimed intent #%d:", intentID)) ||
				!strings.Contains(ev.Summary, "get claimed and journaled") {
				t.Errorf("claim summary = %q, want %q prefix with the intent summary", ev.Summary, "claimed intent #N:")
			}
			if ev.ID == 0 || !rowByID(st, ev.ID, EventClaim) {
				t.Errorf("claim Event id %d has no matching activity row", ev.ID)
			}
		}
	}
	if !found {
		t.Errorf("no claim event for intent #%d; events:\n%+v", intentID, evs.snapshot())
	}
}
