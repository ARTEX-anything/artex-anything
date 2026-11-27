// Package sideq implements side-question admission for a parent that keeps
// running while a human asks a one-shot question about it: the question is
// answered by a single no-tools LLM call over a FROZEN snapshot of the
// parent's context, taken synchronously at admission time so mutating the
// parent afterwards cannot change the answer.
//
// Ported from ARTEX server/side_questions.go + sidequestion (AGPL-3.0):
// admission/limits semantics only (question 1-4000 runes, one running request
// per parent, 4 concurrent process-wide, 120s timeout, per-request event log
// for SSE replay, cancel). Documented deviations:
//
//   - ARTEX captures raw provider streams into a replayable completion
//     request; that capture is not portable to our norma SDK, so the snapshot
//     here is a frozen transcript of the parent channel instead.
//   - ARTEX persists side-question checkpoints and history in Postgres; all
//     sideq state is in-memory (a restart drops the request log).
//
// The LLM call (ServiceOpts.Answer), the snapshot sources for activity-row
// parents, and the HTTP surface live in the server stage (S5b); this package
// provides the admission service plus the concrete transcript-JSONL snapshot
// builder.
package sideq

import (
	"errors"
	"fmt"
	"time"
)

// ParentType discriminates which parent channel a side question is about.
type ParentType string

const (
	// ParentIntent is a worker intent: ID is the intent id, TaskID the
	// owning task id.
	ParentIntent ParentType = "intent"
	// ParentTaskChat is a task's main chat: ID is the task id.
	ParentTaskChat ParentType = "task-chat"
	// ParentConversation is a free-standing conversation: ID is the
	// conversation id.
	ParentConversation ParentType = "conversation"
)

// Parent identifies the channel a side question is asked about.
type Parent struct {
	Type   ParentType
	ID     int64
	TaskID int64
}

// Key is the per-parent admission key (one running side question per key).
func (p Parent) Key() string {
	switch p.Type {
	case ParentIntent:
		return fmt.Sprintf("intent:task%d:%d", p.TaskID, p.ID)
	case ParentTaskChat:
		return fmt.Sprintf("task-chat:%d", p.ID)
	case ParentConversation:
		return fmt.Sprintf("conversation:%d", p.ID)
	}
	return fmt.Sprintf("invalid:%s:%d:%d", p.Type, p.TaskID, p.ID)
}

// Validate reports whether the parent is well-formed for admission.
func (p Parent) Validate() error {
	switch p.Type {
	case ParentIntent:
		if p.ID <= 0 || p.TaskID <= 0 {
			return fmt.Errorf("%w: intent parent needs positive ID and TaskID", ErrBadParent)
		}
	case ParentTaskChat, ParentConversation:
		if p.ID <= 0 {
			return fmt.Errorf("%w: %s parent needs a positive ID", ErrBadParent, p.Type)
		}
	default:
		return fmt.Errorf("%w: unknown parent type %q", ErrBadParent, p.Type)
	}
	return nil
}

// Limits and caps (ARTEX parity unless noted).
const (
	// MaxQuestionRunes bounds the question the same way ARTEX does.
	MaxQuestionRunes = 4000
	// MaxSnapshotMessages caps the frozen snapshot at the last 40 messages
	// (our cap; ARTEX compaction plays this role on its raw capture).
	MaxSnapshotMessages = 40
	// MaxMessageRunes caps each mapped snapshot message (~2000 runes; long
	// tool outputs are truncated).
	MaxMessageRunes = 2000
	// DefaultMaxConcurrent is the process-wide running-request cap
	// (429-equivalent above it).
	DefaultMaxConcurrent = 4
	// DefaultTimeout bounds one side question end to end, snapshot through
	// answer (ARTEX: 120s).
	DefaultTimeout = 120 * time.Second
)

// Sentinel errors (errors.Is-able); the HTTP stage maps them to status codes
// (ErrParentBusy → 409, ErrConcurrencyLimit → 429, ErrBad* → 400).
var (
	// ErrBadQuestion — the question is empty or over MaxQuestionRunes.
	ErrBadQuestion = errors.New("sideq: question must be 1-4000 runes")
	// ErrBadParent — the parent is malformed (bad type or non-positive ids).
	ErrBadParent = errors.New("sideq: invalid parent")
	// ErrParentBusy — this parent already has a running side question
	// (409-equivalent; also returned for a duplicate request ID on a busy
	// parent, in-memory only).
	ErrParentBusy = errors.New("sideq: parent already has a running side question")
	// ErrConcurrencyLimit — DefaultMaxConcurrent (or the configured cap)
	// running requests process-wide (429-equivalent).
	ErrConcurrencyLimit = errors.New("sideq: concurrent side-question limit reached")
	// ErrIDConflict — the request ID was already used on this parent for a
	// different question.
	ErrIDConflict = errors.New("sideq: request ID already used for a different question")
	// ErrUnknownRequest — no request with this ID (404-equivalent).
	ErrUnknownRequest = errors.New("sideq: unknown request")
	// ErrAlreadyDone — the request already reached a terminal state, so
	// there is nothing to cancel.
	ErrAlreadyDone = errors.New("sideq: request already finished")
)

// truncSuffix is appended to snapshot texts cut at MaxMessageRunes.
const truncSuffix = " …[truncated]"
