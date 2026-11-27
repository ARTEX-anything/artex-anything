// service.go: the admission service. One running side question per parent
// key, DefaultMaxConcurrent running process-wide, one Answer per request
// bounded by the timeout, and a per-request event log that replays for SSE
// subscribers. Ported from ARTEX server/side_questions.go + sidequestion
// (AGPL-3.0): admission/limits semantics and the pending/latest/seen SSE
// replay idea, simplified to a per-request event log (ARTEX persists
// checkpoints in Postgres; ours is in-memory only).
package sideq

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// State is a request's lifecycle state.
type State string

const (
	StateRunning   State = "running"
	StateDone      State = "done"
	StateFailed    State = "failed"
	StateTimedOut  State = "timed_out"
	StateCancelled State = "cancelled"
)

// Terminal reports whether the state ends the request (no more events).
func (s State) Terminal() bool { return s != StateRunning && s != "" }

// EventKind enumerates the per-request event log (ARTEX's SSE exchange
// snapshot, simplified to lifecycle events).
type EventKind string

const (
	EventStarted       EventKind = "started"
	EventSnapshotTaken EventKind = "snapshot_taken"
	EventAnswerDone    EventKind = "answer_done"
	EventFailed        EventKind = "failed"
	EventTimedOut      EventKind = "timed_out"
	EventCancelled     EventKind = "cancelled"
)

// Event is one entry of a request's event log. Seq is 1-based per request.
// The terminal event carries the answer text (or the error detail in Err).
type Event struct {
	Seq    int64     `json:"seq"`
	Kind   EventKind `json:"kind"`
	Answer string    `json:"answer,omitempty"`
	Err    string    `json:"error,omitempty"`
	At     time.Time `json:"at"`
}

// Request is a side-question handle and its outcome. ID is the service-
// generated canonical handle (SSE/cancel paths); RequestID is the caller's
// client dedup key (ARTEX's client_request_id).
type Request struct {
	ID         string    `json:"id"`
	RequestID  string    `json:"client_request_id,omitempty"`
	Parent     Parent    `json:"parent"`
	Question   string    `json:"question"`
	State      State     `json:"state"`
	Answer     string    `json:"answer,omitempty"`
	Error      string    `json:"error,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	FinishedAt time.Time `json:"finished_at,omitempty"`
}

// subBuffer bounds each subscriber channel. A request emits at most 3 events
// (started, snapshot_taken, one terminal), and subscribers receive only the
// events after their registration, so non-blocking sends never drop.
const subBuffer = 16

// ServiceOpts wires the outside world into the Service. Answer and Snapshot
// are required; limits default to ARTEX parity.
type ServiceOpts struct {
	// Answer is the one-shot no-tools LLM call (the server stage wires an
	// agentcore session here). It should respect ctx; a call that ignores
	// cancellation still gets classified from the service's timer.
	Answer func(ctx context.Context, snap Snapshot, question string) (string, error)
	// Snapshot freezes the parent context synchronously inside Ask.
	Snapshot SnapshotFunc
	// Timeout bounds one request end to end (snapshot through answer).
	// <= 0 → DefaultTimeout (120s); tests use a short value.
	Timeout time.Duration
	// MaxConcurrent caps running requests process-wide. <= 0 →
	// DefaultMaxConcurrent (4).
	MaxConcurrent int
	// NewID and Now are injectable for tests; nil → random-hex ids and
	// time.Now.
	NewID func() string
	Now   func() time.Time
}

// Service admits side questions and runs their answers in the background.
type Service struct {
	answer   func(ctx context.Context, snap Snapshot, question string) (string, error)
	snapshot SnapshotFunc
	timeout  time.Duration
	maxConc  int
	newID    func() string
	now      func() time.Time

	mu       sync.Mutex
	requests map[string]*reqState // by Request.ID
}

type reqState struct {
	req    Request
	events []Event
	subs   map[chan Event]struct{}
	cancel context.CancelFunc
}

// NewService returns a Service, or an error when a required injection is
// missing.
func NewService(opts ServiceOpts) (*Service, error) {
	if opts.Answer == nil {
		return nil, fmt.Errorf("sideq: ServiceOpts.Answer is required")
	}
	if opts.Snapshot == nil {
		return nil, fmt.Errorf("sideq: ServiceOpts.Snapshot is required")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	maxConc := opts.MaxConcurrent
	if maxConc <= 0 {
		maxConc = DefaultMaxConcurrent
	}
	newID := opts.NewID
	if newID == nil {
		newID = randomID
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Service{
		answer:   opts.Answer,
		snapshot: opts.Snapshot,
		timeout:  timeout,
		maxConc:  maxConc,
		newID:    newID,
		now:      now,
		requests: map[string]*reqState{},
	}, nil
}

// Ask validates and admits a side question, freezes the parent snapshot
// synchronously, then runs the answer in a background goroutine under the
// timeout. It returns once the snapshot is frozen; the caller follows the
// outcome via Get/Subscribe. Errors are typed: ErrBadQuestion, ErrBadParent,
// ErrParentBusy (one per parent, or a duplicate RequestID on a busy parent),
// ErrConcurrencyLimit, ErrIDConflict. An identical (parent, RequestID) that
// already finished returns the existing request idempotently.
func (s *Service) Ask(ctx context.Context, p Parent, question, requestID string) (Request, error) {
	if err := ctx.Err(); err != nil {
		return Request{}, err
	}
	question = strings.TrimSpace(question)
	if n := utf8.RuneCountInString(question); n < 1 || n > MaxQuestionRunes {
		return Request{}, fmt.Errorf("%w (got %d runes)", ErrBadQuestion, n)
	}
	if err := p.Validate(); err != nil {
		return Request{}, err
	}

	// Admission: reserve under the lock (parent busy, process-wide cap,
	// dedup), and bind the timeout context here so Cancel has no blind
	// window — the timer covers snapshot and answer alike.
	id := s.newID()
	s.mu.Lock()
	// Dedup first (ARTEX checks the existing request before admission):
	// same (parent, RequestID) running → busy; different question →
	// conflict; identical finished question → idempotent replay.
	key := p.Key()
	if requestID != "" {
		for _, st := range s.requests {
			if st.req.Parent.Key() != key || st.req.RequestID != requestID {
				continue
			}
			if st.req.Question != question {
				s.mu.Unlock()
				return Request{}, ErrIDConflict
			}
			if st.req.State != StateRunning {
				out := st.req
				s.mu.Unlock()
				return out, nil
			}
			s.mu.Unlock()
			return Request{}, ErrParentBusy
		}
	}
	busy, total := 0, 0
	for _, st := range s.requests {
		if st.req.State != StateRunning {
			continue
		}
		total++
		if st.req.Parent.Key() == key {
			busy++
		}
	}
	if busy > 0 {
		s.mu.Unlock()
		return Request{}, ErrParentBusy
	}
	if total >= s.maxConc {
		s.mu.Unlock()
		return Request{}, ErrConcurrencyLimit
	}
	actx, cancel := context.WithTimeout(context.Background(), s.timeout)
	st := &reqState{
		req: Request{
			ID:        id,
			RequestID: requestID,
			Parent:    p,
			Question:  question,
			State:     StateRunning,
			CreatedAt: s.now(),
		},
		subs: map[chan Event]struct{}{},
	}
	st.cancel = cancel
	s.requests[id] = st
	s.emitLocked(st, Event{Kind: EventStarted, At: s.now()})
	s.mu.Unlock()

	// Freeze synchronously: after Ask returns, mutating the parent must not
	// change the answer. On failure the reserved slot is released and the
	// request lands as failed (still visible via Get for the event log).
	snap, err := s.snapshot(ctx, p)
	if err != nil {
		cancel()
		s.complete(id, StateFailed, "", fmt.Errorf("snapshot: %w", err))
		req, _ := s.Get(id)
		return req, fmt.Errorf("sideq: snapshot: %w", err)
	}
	snap = freezeSnapshot(snap, p, s.now())
	s.mu.Lock()
	s.emitLocked(st, Event{Kind: EventSnapshotTaken, At: s.now()})
	s.mu.Unlock()

	go func() {
		defer cancel()
		answer, answerErr := s.answer(actx, snap, question)
		var state State
		switch {
		case errors.Is(actx.Err(), context.DeadlineExceeded):
			state, answer = StateTimedOut, ""
		case actx.Err() != nil:
			state, answer = StateCancelled, ""
		case answerErr != nil:
			state, answer = StateFailed, ""
		default:
			state = StateDone
		}
		s.complete(id, state, answer, answerErr)
	}()
	s.mu.Lock()
	out := st.req
	s.mu.Unlock()
	return out, nil
}

// Get returns a copy of the request, if it exists.
func (s *Service) Get(id string) (Request, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.requests[id]
	if !ok {
		return Request{}, false
	}
	return st.req, true
}

// Cancel asks a running request to stop. Unknown id → ErrUnknownRequest;
// already-terminal request → ErrAlreadyDone.
func (s *Service) Cancel(id string) error {
	s.mu.Lock()
	st, ok := s.requests[id]
	if !ok {
		s.mu.Unlock()
		return ErrUnknownRequest
	}
	if st.req.State != StateRunning {
		s.mu.Unlock()
		return ErrAlreadyDone
	}
	cancel := st.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

// Subscribe returns the request's past events in order plus a channel that
// carries every subsequent event; the channel is closed after the terminal
// event has been sent (and immediately, for an already-terminal request).
// ok=false for an unknown request id.
func (s *Service) Subscribe(id string) ([]Event, <-chan Event, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.requests[id]
	if !ok {
		return nil, nil, false
	}
	past := make([]Event, len(st.events))
	copy(past, st.events)
	ch := make(chan Event, subBuffer)
	if st.req.State.Terminal() {
		// complete() already closed the subscribers registered at the time;
		// late subscribers get an immediately-closed channel instead.
		close(ch)
		return past, ch, true
	}
	st.subs[ch] = struct{}{}
	return past, ch, true
}

// complete settles a request: final state + answer under the lock, terminal
// event, subscriber channels closed, reserved running slot released.
func (s *Service) complete(id string, state State, answer string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.requests[id]
	if !ok || st.req.State != StateRunning {
		return
	}
	st.req.State = state
	st.req.Answer = answer
	st.req.FinishedAt = s.now()
	if err != nil {
		st.req.Error = err.Error()
	}
	ev := Event{Kind: terminalKind(state), Answer: answer, At: st.req.FinishedAt}
	if err != nil {
		ev.Err = err.Error()
	}
	s.emitLocked(st, ev)
	for ch := range st.subs {
		close(ch)
	}
	st.subs = map[chan Event]struct{}{}
}

// emitLocked appends the event and fans it out to subscribers (non-blocking;
// see subBuffer for why that never drops).
func (s *Service) emitLocked(st *reqState, ev Event) {
	ev.Seq = int64(len(st.events) + 1)
	st.events = append(st.events, ev)
	for ch := range st.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// terminalKind maps a terminal state to its event kind.
func terminalKind(state State) EventKind {
	switch state {
	case StateDone:
		return EventAnswerDone
	case StateFailed:
		return EventFailed
	case StateTimedOut:
		return EventTimedOut
	case StateCancelled:
		return EventCancelled
	}
	return EventFailed
}

// freezeSnapshot deep-copies the builder's snapshot under the caps, stamping
// parent and time. Strings are immutable and SnapshotMessage holds only
// strings, so a slice copy of struct values is a full freeze.
func freezeSnapshot(snap Snapshot, p Parent, now time.Time) Snapshot {
	msgs := snap.Messages
	if len(msgs) > MaxSnapshotMessages {
		msgs = msgs[len(msgs)-MaxSnapshotMessages:]
	}
	out := make([]SnapshotMessage, len(msgs))
	copy(out, msgs)
	return Snapshot{Parent: p, TakenAt: now, Messages: out, Overview: snap.Overview}
}

// randomID returns a 128-bit random hex identifier (norma's newID shape).
func randomID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("sideq: crypto/rand unavailable: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}
