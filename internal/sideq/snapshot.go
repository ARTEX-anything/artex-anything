// snapshot.go: the frozen parent context a side question is answered from,
// plus the snapshot builders this package ships.
//
// ARTEX freezes the parent as a replayable completion request captured from
// the provider stream; that capture is not portable to our norma SDK, so our
// Snapshot is an immutable rendered view: flat role/text messages (last
// MaxSnapshotMessages, each capped at MaxMessageRunes) plus an optional
// compact graph-overview JSON string. The Service defensively re-copies the
// snapshot at admission, so a builder may return a value whose Messages slice
// aliases live state — the answer sees the frozen copy.
package sideq

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
)

// SnapshotMessage is one rendered turn of the frozen parent context. Role is
// "user", "assistant" or "tool" ("tool" is a condensed tool result; norma
// transcripts carry those as tool_result blocks inside user turns).
type SnapshotMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

// Snapshot is the frozen parent context for one side question. It is treated
// as immutable after admission; Messages must not be mutated or aliased into
// live state (Service enforces the cap and the copy defensively).
type Snapshot struct {
	Parent   Parent            `json:"parent"`
	TakenAt  time.Time         `json:"taken_at"`
	Messages []SnapshotMessage `json:"messages"`
	// Overview is a compact graph-overview JSON string for intent/task
	// parents; "" for conversations and any builder without graph access.
	Overview string `json:"overview,omitempty"`
}

// ActivityRow is the tiny local shape the server stage maps its activity
// store rows into for SnapshotFromRows (worker / kind / summary / detail /
// timestamp — the same fields the SSE activity feed carries).
type ActivityRow struct {
	Worker    string
	Kind      string
	Summary   string
	Detail    string
	CreatedAt time.Time
}

// SnapshotFunc freezes a parent's context at admission time. Implementations
// must respect ctx and return promptly; the Service calls it synchronously
// inside Ask, so it bounds admission latency.
type SnapshotFunc func(ctx context.Context, p Parent) (Snapshot, error)

// TranscriptSnapshot returns a SnapshotFunc for ParentIntent parents backed by
// the worker's norma transcript JSONL at
// <transcriptsDir>/<pack>/<WorkerSessionID>.jsonl, where WorkerSessionID is
// engine/loop.WorkerSessionID's "exp<taskID>-worker-i<intentID>" (same format
// string — engine/loop is deliberately not imported to keep this package
// dependency-light; if that id format ever changes, change it in both
// places). A missing file yields an empty snapshot, not an error (fresh
// session). The Overview field is left empty — the server stage wraps this
// builder and fills it from the graph store if it wants one.
func TranscriptSnapshot(transcriptsDir, pack string) SnapshotFunc {
	return func(ctx context.Context, p Parent) (Snapshot, error) {
		if err := ctx.Err(); err != nil {
			return Snapshot{}, err
		}
		if p.Type != ParentIntent {
			return Snapshot{}, fmt.Errorf("sideq: transcript snapshot only supports %s parents, got %q", ParentIntent, p.Type)
		}
		name := fmt.Sprintf("exp%d-worker-i%d.jsonl", p.TaskID, p.ID)
		path := filepath.Join(transcriptsDir, pack, name)
		recs, err := loadTranscriptJSONL(path)
		if err != nil {
			return Snapshot{}, fmt.Errorf("sideq: transcript %s: %w", name, err)
		}
		return SnapshotFromRecords(recs), nil
	}
}

// SnapshotFromRecords renders norma transcript records into a capped,
// rune-truncated Snapshot for parent p. Boundary records and messages without
// content are skipped; thinking blocks never surface.
func SnapshotFromRecords(recs []transcript.Record) Snapshot {
	var msgs []SnapshotMessage
	toolNames := map[string]string{} // tool_use id → name, for naming results
	for _, rec := range recs {
		if rec.Type != "message" || rec.Message == nil {
			continue
		}
		m := *rec.Message
		switch m.Role {
		case llm.RoleAssistant:
			for _, b := range m.Content {
				if b.Type == llm.BlockToolUse {
					toolNames[b.ID] = b.Name
				}
			}
			if text := m.Text(); text != "" {
				msgs = append(msgs, SnapshotMessage{Role: "assistant", Text: truncateRunes(text, MaxMessageRunes)})
			} else if names := toolUseNames(m); names != "" {
				// A bare tool-use turn still says something useful about
				// what the parent was doing.
				msgs = append(msgs, SnapshotMessage{Role: "assistant", Text: "tool calls: " + names})
			}
		case llm.RoleUser:
			var userText string
			for _, b := range m.Content {
				switch b.Type {
				case llm.BlockText:
					userText += b.Text
				case llm.BlockToolResult:
					if userText != "" {
						msgs = append(msgs, SnapshotMessage{Role: "user", Text: truncateRunes(userText, MaxMessageRunes)})
						userText = ""
					}
					name := toolNames[b.ToolUseID]
					if name == "" {
						name = "unknown"
					}
					msgs = append(msgs, SnapshotMessage{
						Role: "tool",
						Text: truncateRunes(fmt.Sprintf("tool %s: %s", name, blockText(b)), MaxMessageRunes),
					})
				}
			}
			if userText != "" {
				msgs = append(msgs, SnapshotMessage{Role: "user", Text: truncateRunes(userText, MaxMessageRunes)})
			}
		}
	}
	if len(msgs) > MaxSnapshotMessages {
		msgs = msgs[len(msgs)-MaxSnapshotMessages:]
	}
	return Snapshot{Messages: msgs}
}

// SnapshotFromRows renders activity rows (already filtered/mapped by the
// server stage from its own store) into a Snapshot with the given graph
// overview. Each row becomes one message: the worker is the role, and the
// text is the summary with the (capped) detail appended when present.
func SnapshotFromRows(rows []ActivityRow, overview string) Snapshot {
	var msgs []SnapshotMessage
	for _, r := range rows {
		text := r.Summary
		if r.Detail != "" {
			if text != "" {
				text += "\n"
			}
			text += truncateRunes(r.Detail, MaxMessageRunes)
		}
		msgs = append(msgs, SnapshotMessage{Role: r.Worker, Text: text})
	}
	if len(msgs) > MaxSnapshotMessages {
		msgs = msgs[len(msgs)-MaxSnapshotMessages:]
	}
	return Snapshot{Messages: msgs, Overview: overview}
}

// toolUseNames lists an assistant message's tool_use names, comma-separated.
func toolUseNames(m llm.Message) string {
	var names string
	for _, b := range m.Content {
		if b.Type != llm.BlockToolUse {
			continue
		}
		if names != "" {
			names += ", "
		}
		names += b.Name
	}
	return names
}

// blockText flattens a content block to plain text (recursing into tool
// results' nested blocks).
func blockText(b llm.ContentBlock) string {
	switch b.Type {
	case llm.BlockText:
		return b.Text
	case llm.BlockToolResult:
		var s string
		for _, c := range b.Content {
			if s != "" {
				s += "\n"
			}
			s += blockText(c)
		}
		return s
	}
	return ""
}

// truncateRunes cuts s to max runes, appending truncSuffix when cut. Always
// rune-boundary safe.
func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	n := 0
	for i := range s {
		if n == max {
			return s[:i] + truncSuffix
		}
		n++
	}
	return s
}

// loadTranscriptJSONL reads a norma transcript JSONL file into records. A
// missing file yields no records and no error (fresh session). A concurrent
// append can leave a partial trailing line (norma's Store.Load errors on any
// corrupt line): try a normal load, retry once, then re-read skipping a
// corrupt FINAL line only — corruption any earlier is a real error.
func loadTranscriptJSONL(path string) ([]transcript.Record, error) {
	recs, err := scanTranscript(path, false)
	if err == nil {
		return recs, nil
	}
	// The append may have completed between the open and the read; one
	// retry, then tolerate the tail.
	if recs, retryErr := scanTranscript(path, true); retryErr == nil {
		return recs, nil
	}
	return nil, err
}

// scanTranscript reads the file; when skipTail is set, an unparsable final
// non-empty line is dropped instead of failing. Missing file → nil, nil.
func scanTranscript(path string, skipTail bool) ([]transcript.Record, error) {
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var (
		recs       []transcript.Record
		badErr     error
		linesAfter int // non-empty lines parsed after the bad one
	)
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 64*1024*1024) // match norma: tolerate large tool results
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var r transcript.Record
		if jerr := json.Unmarshal(line, &r); jerr != nil {
			if badErr == nil {
				badErr = jerr
			}
			linesAfter = 0
			continue
		}
		linesAfter++
		recs = append(recs, r)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if badErr != nil && !(skipTail && linesAfter == 0) {
		return nil, fmt.Errorf("corrupt line: %w", badErr)
	}
	return recs, nil
}
