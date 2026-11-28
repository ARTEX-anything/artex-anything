package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/loop"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/engine/store/storetest"
)

// --- fixtures -----------------------------------------------------------------

// writePackFixture creates a minimal pack bundle under packsDir/name.
func writePackFixture(t *testing.T, packsDir, name string, extra string) {
	t.Helper()
	dir := filepath.Join(packsDir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `apiVersion: artex-anything.dev/v1alpha1
name: ` + name + `
version: 0.0.1
description: test pack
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
` + extra
	if err := os.WriteFile(filepath.Join(dir, "pack.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
}

// scriptProvider is a scripted fake provider (engine/loop test pattern):
// canned turns in order, then repeats the last.
type scriptProvider struct {
	mu    sync.Mutex
	turns []scriptTurn
	i     int
	calls int
}

type scriptTurn struct {
	text  string
	tool  string
	input string
}

func (p *scriptProvider) next() scriptTurn {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if len(p.turns) == 0 {
		return scriptTurn{text: "NOOP"}
	}
	if p.i >= len(p.turns) {
		return p.turns[len(p.turns)-1]
	}
	t := p.turns[p.i]
	p.i++
	return t
}

func (p *scriptProvider) Stream(_ context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		t := p.next()
		if t.tool != "" {
			id := fmt.Sprintf("toolu_%d", time.Now().UnixNano())
			if !yield(llm.StreamEvent{Type: llm.SEToolUseStart, ToolID: id, ToolName: t.tool}, nil) {
				return
			}
			if !yield(llm.StreamEvent{Type: llm.SEToolInputJSON, Text: t.input}, nil) {
				return
			}
		}
		if t.text != "" {
			if !yield(llm.StreamEvent{Type: llm.SETextDelta, Text: t.text}, nil) {
				return
			}
		}
		stop := "end_turn"
		if t.tool != "" {
			stop = "tool_use"
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, StopReason: stop}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (p *scriptProvider) Complete(_ context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	t := p.next()
	var blocks []llm.ContentBlock
	if t.tool != "" {
		blocks = append(blocks, llm.ContentBlock{
			Type: llm.BlockToolUse, ID: fmt.Sprintf("toolu_%d", time.Now().UnixNano()),
			Name: t.tool, Input: json.RawMessage(t.input),
		})
	}
	if t.text != "" {
		blocks = append(blocks, llm.TextBlock(t.text))
	}
	stop := "end_turn"
	if t.tool != "" {
		stop = "tool_use"
	}
	return llm.Message{Role: llm.RoleAssistant, Content: blocks}, stop, llm.Usage{}, nil
}

// blockingProvider blocks until released (concurrency-cap and cancel tests).
type blockingProvider struct {
	release chan struct{}
	once    sync.Once
}

func (p *blockingProvider) Stream(ctx context.Context, _ llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		p.wait(ctx)
		yield(llm.StreamEvent{Type: llm.SETextDelta, Text: "released"}, nil)
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func (p *blockingProvider) Complete(ctx context.Context, _ llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	p.wait(ctx)
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("released")}}, "end_turn", llm.Usage{}, nil
}

func (p *blockingProvider) wait(ctx context.Context) {
	select {
	case <-p.release:
	case <-ctx.Done():
	}
}

func (p *blockingProvider) Release() { p.once.Do(func() { close(p.release) }) }

// newTestManager builds a manager over a temp packs dir with the given
// injected stores (pack name → store), returning it and the store map.
// opts.PacksDir, when pre-set, wins (tests writing custom bundle layouts).
func newTestManager(t *testing.T, opts Options, stores map[string]store.GraphStore) (*Manager, func()) {
	t.Helper()
	if opts.PacksDir == "" {
		dir := t.TempDir()
		for name := range stores {
			writePackFixture(t, dir, name, "")
		}
		opts.PacksDir = dir
	}
	opts.DataDir = t.TempDir() // tests may pre-set DataDir (shared transcript store across a simulated restart)
	opts.Logf = func(f string, a ...any) { t.Logf("[mgr] "+f, a...) }
	if opts.OpenStore == nil {
		opts.OpenStore = func(name string) (store.GraphStore, error) {
			st, ok := stores[name]
			if !ok {
				return nil, errors.New("no fixture store for pack " + name)
			}
			return st, nil
		}
	}
	if opts.NewProvider == nil {
		opts.NewProvider = func() (llm.Provider, error) { return &scriptProvider{}, nil }
	}
	m, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return m, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = m.Shutdown(ctx)
	}
}

// --- tests ----------------------------------------------------------------------

// Boot reconciliation (inspect-first mode): with ResumeOnBoot opted out, a
// task persisted `running` with no live goroutine is swept to `stopped` with
// a journalled sweep row. (The default — resume ON — is covered by
// TestBootRecoversInterruptedCampaign and TestRestartMidCampaign.)
func TestBootReconciliation(t *testing.T) {
	ctx := context.Background()
	st := storetest.New()
	task, err := st.CreateTask(ctx, "p", "survived a crash", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetTaskStatus(ctx, task.ID, "running"); err != nil {
		t.Fatal(err)
	}

	m, done := newTestManager(t, Options{ResumeOnBoot: boolPtr(false)}, map[string]store.GraphStore{"p": st})
	defer done()

	got, live, err := m.TaskStatus(task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if live {
		t.Errorf("task %d reports a live run at boot", task.ID)
	}
	if got.Status != "stopped" {
		t.Errorf("status = %q, want stopped (orphan swept)", got.Status)
	}
	rows, err := st.TailActivity(ctx, task.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var swept bool
	for _, r := range rows {
		if r.Kind == "sweep" && strings.Contains(r.Summary, "boot") {
			swept = true
		}
	}
	if !swept {
		t.Errorf("no boot sweep activity row; rows: %+v", rows)
	}
}

// Concurrency cap: StartTask refuses (ErrAtCapacity) while the cap is busy.
func TestConcurrencyCap(t *testing.T) {
	st := storetest.New()
	prov := &blockingProvider{release: make(chan struct{})}
	m, done := newTestManager(t, Options{
		Concurrency: 1,
		NewProvider: func() (llm.Provider, error) { return prov, nil },
	}, map[string]store.GraphStore{"p": st})
	defer done()

	id1, err := m.StartTask("p", "goal one", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, func() bool { return m.RunOf(id1) != nil })
	if _, err := m.StartTask("p", "goal two", "", "", 0); !errors.Is(err, ErrAtCapacity) {
		t.Errorf("second StartTask err = %v, want ErrAtCapacity", err)
	}
	// The seeded origin goal keeps a run alive on the heartbeat, so exit the
	// blocked run through the cancel path (which is itself under test
	// elsewhere) and assert the corrected terminal status.
	prov.Release()
	if _, err := m.CancelTask(id1); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id1) == nil })
	if got, live, _ := m.TaskStatus(id1); live || got.Status == "running" {
		t.Errorf("task live=%t status=%q after cancel", live, got.Status)
	}
}

// Cancel: a named cancel cause stops the run and corrects the persisted
// status to `stopped` (never `done`).
func TestCancelTask(t *testing.T) {
	st := storetest.New()
	prov := &blockingProvider{release: make(chan struct{})}
	m, done := newTestManager(t, Options{
		NewProvider: func() (llm.Provider, error) { return prov, nil },
	}, map[string]store.GraphStore{"p": st})
	defer done()

	id, err := m.StartTask("p", "cancel me", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Running()) != 1 {
		t.Errorf("Running() = %v, want 1 live run", m.Running())
	}
	found, err := m.CancelTask(id)
	if err != nil || !found {
		t.Fatalf("CancelTask: %v %v", found, err)
	}
	prov.Release()
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id) == nil })
	got, live, err := m.TaskStatus(id)
	if err != nil {
		t.Fatal(err)
	}
	if live {
		t.Errorf("task still live after cancel")
	}
	if got.Status != "stopped" {
		t.Errorf("status = %q, want stopped after user cancel", got.Status)
	}
}

// Task delete refused while running, allowed after settle.
func TestDeleteTaskRefusesWhileRunning(t *testing.T) {
	st := storetest.New()
	prov := &blockingProvider{release: make(chan struct{})}
	m, done := newTestManager(t, Options{
		NewProvider: func() (llm.Provider, error) { return prov, nil },
	}, map[string]store.GraphStore{"p": st})
	defer done()

	id, err := m.StartTask("p", "delete me", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.DeleteTask(id); !errors.Is(err, ErrTaskRunning) {
		t.Errorf("DeleteTask while running err = %v, want ErrTaskRunning", err)
	}
	prov.Release()
	_, _ = m.CancelTask(id)
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id) == nil })
	if err := m.DeleteTask(id); err != nil {
		t.Errorf("DeleteTask after settle: %v", err)
	}
	if _, _, err := m.TaskStatus(id); !errors.Is(err, ErrUnknownTask) {
		t.Errorf("TaskStatus after delete err = %v, want ErrUnknownTask", err)
	}
}

// Events fan-out: events carry the persisted activity ids, and a slow
// subscriber is dropped with the overflow sentinel.
func TestEventFanout(t *testing.T) {
	ctx := context.Background()
	st := storetest.New()
	turns := []scriptTurn{{text: "NOOP"}}
	prov := &scriptProvider{turns: turns}
	m, done := newTestManager(t, Options{
		NewProvider: func() (llm.Provider, error) { return prov, nil },
	}, map[string]store.GraphStore{"p": st})
	defer done()

	id, err := m.StartTask("p", "emit events", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}

	// Subscribe BEFORE events flow (subscribe-then-replay is the SSE
	// handler's job; here the subscription exists from the start).
	sub := m.Subscribe(id, 64)
	defer sub.Close()

	// Live events arrive with ids that exist in the persisted ledger
	// (Event.ID == activity row id). The seeded origin goal keeps the run on
	// the heartbeat, so collect events while it runs and then cancel.
	deadline := time.Now().Add(15 * time.Second)
	var delivered []loop.Event
	for time.Now().Before(deadline) && len(delivered) < 2 {
		select {
		case ev := <-sub.C:
			if ev.Kind == EventOverflow {
				t.Fatalf("unexpected overflow with a 64-slot buffer")
			}
			if ev.TaskID != id {
				t.Errorf("event routed to task %d, want %d", ev.TaskID, id)
			}
			delivered = append(delivered, ev)
		default:
			time.Sleep(20 * time.Millisecond)
		}
	}
	_, _ = m.CancelTask(id)
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id) == nil })

	if len(delivered) < 1 {
		t.Fatalf("no events delivered live")
	}
	// Every delivered event id must exist in the persisted ledger: SSE ids
	// never diverge from activity ids.
	rows, err := st.TailActivity(ctx, id, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	persisted := map[int64]bool{}
	for _, r := range rows {
		persisted[r.ID] = true
	}
	for _, ev := range delivered {
		if !persisted[ev.ID] {
			t.Errorf("event id %d (kind %s) has no persisted activity row", ev.ID, ev.Kind)
		}
	}
}

// Slow subscriber: overflowing the buffer drops the subscriber with the
// sentinel event and a closed channel — never a blocked engine.
func TestEventFanoutOverflow(t *testing.T) {
	m, done := newTestManager(t, Options{}, map[string]store.GraphStore{"p": storetest.New()})
	defer done()

	sub := m.Subscribe(99, 1)
	for i := 0; i < 10; i++ {
		m.emit(eventFor(99))
	}
	// Drop is signaled by the overflow sentinel OR the channel close (when
	// even the sentinel slot is full): either way the consumer reconnects.
	for ev := range sub.C {
		if ev.Kind == EventOverflow {
			t.Logf("drop signaled by the overflow sentinel")
		}
	}
}

func eventFor(taskID int64) loop.Event { return loop.Event{TaskID: taskID, Kind: loop.EventRound} }

// Shutdown: cancels live runs and closes the stores (bounded wait).
func TestShutdownCancelsRuns(t *testing.T) {
	st := storetest.New()
	prov := &blockingProvider{release: make(chan struct{})}
	m, done := newTestManager(t, Options{
		NewProvider: func() (llm.Provider, error) { return prov, nil },
	}, map[string]store.GraphStore{"p": st})
	defer done()

	if _, err := m.StartTask("p", "shutdown me", "", "", 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.TaskStatus(1); err != nil {
		t.Fatalf("TaskStatus before shutdown: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := m.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if len(m.Running()) != 0 {
		t.Errorf("Running() = %v after shutdown, want empty", m.Running())
	}
	if _, err := m.Store("p"); !errors.Is(err, ErrClosed) {
		t.Errorf("Store after shutdown err = %v, want ErrClosed", err)
	}
}

// waitFor polls cond until it holds or the timeout expires.
func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", d)
}

// writeNamedPackFixture writes a bundle under packsDir/dirName whose
// manifest declares `name: yamlName` — the seeded-layout shape (dir "dev",
// name "software-dev") that makes identity ≠ storage location.
func writeNamedPackFixture(t *testing.T, packsDir, dirName, yamlName string) {
	t.Helper()
	dir := filepath.Join(packsDir, dirName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	yaml := `apiVersion: artex-anything.dev/v1alpha1
name: ` + yamlName + `
version: 0.0.1
description: identity test pack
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
	if err := os.WriteFile(filepath.Join(dir, "pack.yaml"), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Regression (the reported UI bug "unknown pack: software-dev"): the UI
// sends the pack.yaml `name`, the seeded bundle directory is "dev". Both
// references must start a task recorded under the canonical manifest name;
// an unknown ref errors listing the available packs by name and dir.
func TestPackIdentityResolution(t *testing.T) {
	packsDir := t.TempDir()
	writeNamedPackFixture(t, packsDir, "dev", "software-dev")
	st := storetest.New()
	m, done := newTestManager(t, Options{
		PacksDir: packsDir,
		OpenStore: func(name string) (store.GraphStore, error) {
			if name != "software-dev" {
				return nil, errors.New("no fixture store for pack " + name)
			}
			return st, nil
		},
	}, nil)
	defer done()

	// Canonical: the manifest name (what the UI sends).
	id, err := m.StartTask("software-dev", "goal by name", "", "", 0)
	if err != nil {
		t.Fatalf("StartTask by yaml name: %v", err)
	}
	if got, _, err := m.TaskStatus(id); err != nil || got.Pack != "software-dev" {
		t.Errorf("task pack = %q (err %v), want software-dev", got.Pack, err)
	}

	// Back-compat: the bundle directory name (`artex run -pack dev`).
	id2, err := m.StartTask("dev", "goal by dir", "", "", 0)
	if err != nil {
		t.Fatalf("StartTask by dir name: %v", err)
	}
	if got, _, err := m.TaskStatus(id2); err != nil || got.Pack != "software-dev" {
		t.Errorf("task pack = %q (err %v), want canonical software-dev", got.Pack, err)
	}

	// Unknown ref: ErrUnknownPack whose message lists name AND dir.
	_, err = m.StartTask("nope", "goal", "", "", 0)
	if !errors.Is(err, ErrUnknownPack) {
		t.Fatalf("unknown ref err = %v, want ErrUnknownPack", err)
	}
	for _, want := range []string{"nope", "software-dev", "dev"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err.Error(), want)
		}
	}
}

// Regression: GET /api/tasks/:id used to read the result off the live run
// entry, which the manager forgets on settle — every settled task read back
// result:null. The settled result is retained per task until deletion.
func TestSettledResultRetainedAfterRunForgotten(t *testing.T) {
	st := storetest.New()
	m, done := newTestManager(t, Options{}, map[string]store.GraphStore{"p": st})
	defer done()

	id, err := m.StartTask("p", "settle and remember", "", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	// The seeded origin goal keeps an uncancelled run on the heartbeat
	// indefinitely, so settle through the cancel path (a named cancel maps
	// to reason=stopped, exactly like a goalless stop). The run entry is
	// then forgotten from the live table — the original bug's trigger.
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id) != nil })
	if _, err := m.CancelTask(id); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 10*time.Second, func() bool { return m.RunOf(id) == nil })

	res, rerr, ok := m.SettledResult(id)
	if !ok {
		t.Fatalf("no retained result after settle (task read would return result:null)")
	}
	if rerr != nil {
		t.Errorf("retained result err = %v, want nil", rerr)
	}
	if res.Reason != engine.TerminalStopped {
		t.Errorf("retained reason = %q, want %q", res.Reason, engine.TerminalStopped)
	}

	// Retention ends with the task.
	if err := m.DeleteTask(id); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := m.SettledResult(id); ok {
		t.Errorf("result retained after task delete")
	}
}

// Regression: the cross-pack task merge sorted by ID alone, but IDs restart
// at 1 per pack and pack iteration comes from a Go map (randomized per
// call) — the merged list reshuffled on every refresh. The comparator must
// be total: created_at desc, pack asc, id desc. With identical created_at
// timestamps and colliding ids, the order must still be deterministic.
func TestTasksMergeDeterministicAcrossPacks(t *testing.T) {
	packsDir := t.TempDir()
	writeResumePackFixture(t, packsDir, "alpha")
	writeResumePackFixture(t, packsDir, "beta")
	// Each pack gets its own store with a task id 1 (ids collide by design).
	stAlpha := storetest.New()
	stBeta := storetest.New()
	if _, err := stAlpha.CreateTask(context.Background(), "alpha", "goal a", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := stBeta.CreateTask(context.Background(), "beta", "goal b", ""); err != nil {
		t.Fatal(err)
	}
	m, done := newTestManager(t, Options{
		PacksDir: packsDir,
		NewProvider: func() (llm.Provider, error) {
			return &scriptProvider{}, nil
		},
	}, map[string]store.GraphStore{"alpha": stAlpha, "beta": stBeta})
	defer done()

	// Twenty refreshes: identical colliding rows must produce a byte-stable
	// merged order every time.
	var first string
	for i := 0; i < 20; i++ {
		tasks, err := m.Tasks("", 0)
		if err != nil {
			t.Fatal(err)
		}
		sig := ""
		for _, tk := range tasks {
			sig += tk.Pack + ":" + fmt.Sprint(tk.ID) + ","
		}
		if i == 0 {
			first = sig
			if !strings.Contains(sig, "alpha:1") || !strings.Contains(sig, "beta:1") {
				t.Fatalf("both packs should be present: %s", sig)
			}
			continue
		}
		if sig != first {
			t.Fatalf("task order changed between refreshes: first=%s now=%s", first, sig)
		}
		time.Sleep(2 * time.Millisecond)
	}
}
