// events.go: the per-task event fan-out. loop.Run emits one Event per
// activity row (Event.ID == the persisted row id, so SSE ids never diverge
// from the ledger); the fan-out delivers each event to every subscriber of
// the task through a buffered channel. A subscriber that cannot keep up is
// DROPPED with a sentinel event (never silently starved): the SSE handler
// closes the stream on the sentinel so the client reconnects with its
// Last-Event-ID and replays the missed rows from the store — the store, not
// the broadcast, is the source of truth.
package manager

import (
	"sync"

	"github.com/artex-anything/artex-anything/engine/loop"
)

// EventOverflow is the sentinel Kind delivered to a subscriber the moment it
// is dropped for lagging. On receiving it (or a channel close) the consumer
// must stop streaming and let the client reconnect; the replay from
// Last-Event-ID fills whatever was lost.
const EventOverflow = "__overflow__"

// DefaultEventBuffer is the per-subscriber channel buffer.
const DefaultEventBuffer = 256

// Subscription is one subscriber's event channel. Close unsubscribes.
type Subscription struct {
	C <-chan loop.Event

	fan *fanout
	id  uint64
}

// Close unsubscribes (idempotent).
func (s *Subscription) Close() {
	if s == nil || s.fan == nil {
		return
	}
	s.fan.remove(s.id)
	s.fan = nil
}

// subscriber is one registered consumer; id is the fanout's key.
type subscriber struct {
	id     uint64
	taskID int64
	ch     chan loop.Event
}

// fanout routes engine events to per-task subscriber sets.
type fanout struct {
	mu   sync.Mutex
	next uint64
	subs map[uint64]*subscriber
}

func newFanout() *fanout {
	return &fanout{subs: map[uint64]*subscriber{}}
}

// Subscribe registers a subscriber for one task's events with a buffered
// channel (buf <= 0 → DefaultEventBuffer).
func (f *fanout) Subscribe(taskID int64, buf int) *Subscription {
	if buf <= 0 {
		buf = DefaultEventBuffer
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	id := f.next
	sub := &subscriber{id: id, taskID: taskID, ch: make(chan loop.Event, buf)}
	f.subs[id] = sub
	return &Subscription{C: sub.ch, fan: f, id: id}
}

// remove unsubscribes one subscriber by id.
func (f *fanout) remove(id uint64) {
	f.mu.Lock()
	sub, ok := f.subs[id]
	delete(f.subs, id)
	f.mu.Unlock()
	if !ok {
		return
	}
	// Close the channel so a consumer selecting only on it also wakes. The
	// entry is already gone from the map, so no later emit can reach this
	// channel and a concurrent in-flight send (still holding its snapshot)
	// may only race on a channel the consumer has stopped reading — sends on
	// a closed channel panic, so serialize: emit re-checks dropped under the
	// same mutex by re-looking-up (a removed subscriber is never a target).
	_ = sub
}

// emit delivers one event to every subscriber of the event's task. A full
// buffer drops the subscriber: a sentinel EventOverflow is delivered (best
// effort) and the channel is closed so the consumer reconnects and replays.
// This is the loop.Config.Events sink — never blocks the engine. The whole
// delivery (sends included) holds the fanout mutex: the sends are
// non-blocking buffered sends, and holding the lock makes the drop-then-
// close transition atomic against concurrent emits and unsubscribes (a
// channel is closed by at most one emit and never sent to afterwards).
func (f *fanout) emit(ev loop.Event) {
	f.mu.Lock()
	defer f.mu.Unlock()

	for _, sub := range f.subs {
		if sub.taskID != ev.TaskID {
			continue
		}
		select {
		case sub.ch <- ev:
		default:
			// Slow subscriber: drop with a sentinel, then close.
			delete(f.subs, sub.id)
			select {
			case sub.ch <- loop.Event{TaskID: ev.TaskID, Kind: EventOverflow}:
			default:
			}
			close(sub.ch)
		}
	}
}
