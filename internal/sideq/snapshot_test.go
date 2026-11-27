package sideq

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
)

// writeTranscript writes a norma-format JSONL transcript for the intent
// (taskID, intentID) under <transcriptsDir>/<pack>/.
func writeTranscript(t *testing.T, transcriptsDir, pack string, taskID, intentID int64, recs []transcript.Record) string {
	t.Helper()
	dir := filepath.Join(transcriptsDir, pack)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	path := filepath.Join(dir, "exp"+itoa(taskID)+"-worker-i"+itoa(intentID)+".jsonl")
	for _, rec := range recs {
		rec.SessionID = "s"
		b, err := json.Marshal(rec)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		if _, err := f.Write(append(b, '\n')); err != nil {
			t.Fatalf("write: %v", err)
		}
		f.Close()
	}
	return path
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func userRec(text string) transcript.Record {
	return transcript.Record{Type: "message", Message: &llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.TextBlock(text)}}}
}

func assistantRec(text string, toolUses ...llm.ContentBlock) transcript.Record {
	content := []llm.ContentBlock{}
	if text != "" {
		content = append(content, llm.TextBlock(text))
	}
	content = append(content, toolUses...)
	return transcript.Record{Type: "message", Message: &llm.Message{Role: llm.RoleAssistant, Content: content}}
}

func toolResultRec(toolUseID, text string) transcript.Record {
	return transcript.Record{Type: "message", Message: &llm.Message{Role: llm.RoleUser, Content: []llm.ContentBlock{llm.ToolResultText(toolUseID, text, false)}}}
}

func toolUse(id, name string) llm.ContentBlock {
	return llm.ContentBlock{Type: llm.BlockToolUse, ID: id, Name: name}
}

func intentParent(taskID, intentID int64) Parent {
	return Parent{Type: ParentIntent, ID: intentID, TaskID: taskID}
}

func TestTranscriptSnapshotMapping(t *testing.T) {
	tdir := t.TempDir()
	recs := []transcript.Record{
		{Type: "boundary"}, // skipped
		// Thinking blocks never surface; a bare tool-use turn is condensed.
		{Type: "message", Message: &llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{
			{Type: llm.BlockThinking, Thinking: "secret reasoning"},
			toolUse("t1", "search"), toolUse("t2", "read_file"),
		}}},
		userRec("human turn"),
		assistantRec("found it"),
		toolResultRec("t1", strings.Repeat("x", 3000)),
		toolResultRec("t2", "short result"),
	}
	writeTranscript(t, tdir, "dev", 11, 3, recs)

	snap, err := TranscriptSnapshot(tdir, "dev")(context.Background(), intentParent(11, 3))
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	var got []string
	for _, m := range snap.Messages {
		got = append(got, m.Role+"|"+m.Text)
	}
	want := []string{
		"assistant|tool calls: search, read_file",
		"user|human turn",
		"assistant|found it",
		// tool results carry the resolved tool name and are truncated
		"tool|" + truncateRunes("tool search: "+strings.Repeat("x", 3000), MaxMessageRunes),
		"tool|tool read_file: short result",
	}
	if len(got) != len(want) {
		t.Fatalf("got %d messages, want %d:\n%v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("msg %d:\n got %q\nwant %q", i, got[i], want[i])
		}
	}
}

func TestTranscriptSnapshotTail40(t *testing.T) {
	tdir := t.TempDir()
	var recs []transcript.Record
	for i := 0; i < 45; i++ {
		recs = append(recs, userRec("turn "+itoa(int64(i))))
	}
	writeTranscript(t, tdir, "pack", 1, 1, recs)
	snap, err := TranscriptSnapshot(tdir, "pack")(context.Background(), intentParent(1, 1))
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if len(snap.Messages) != MaxSnapshotMessages {
		t.Fatalf("got %d messages, want %d", len(snap.Messages), MaxSnapshotMessages)
	}
	if snap.Messages[0].Text != "turn 5" || snap.Messages[39].Text != "turn 44" {
		t.Fatalf("kept the wrong tail: %q..%q", snap.Messages[0].Text, snap.Messages[39].Text)
	}
}

func TestTranscriptSnapshotMissingFileIsEmpty(t *testing.T) {
	snap, err := TranscriptSnapshot(t.TempDir(), "dev")(context.Background(), intentParent(1, 1))
	if err != nil {
		t.Fatalf("missing file: %v", err)
	}
	if len(snap.Messages) != 0 {
		t.Fatalf("expected empty snapshot, got %+v", snap.Messages)
	}
}

func TestTranscriptSnapshotRejectsOtherParents(t *testing.T) {
	_, err := TranscriptSnapshot(t.TempDir(), "dev")(context.Background(), Parent{Type: ParentConversation, ID: 1})
	if err == nil {
		t.Fatal("conversation parent should not use the transcript builder")
	}
}

// TestTailTolerantLoad covers the documented norma hazard: a concurrent
// append can leave a partial trailing JSONL line; the loader skips it (after
// one retry) and keeps every earlier message intact.
func TestTailTolerantLoad(t *testing.T) {
	tdir := t.TempDir()
	path := writeTranscript(t, tdir, "dev", 2, 2, []transcript.Record{
		userRec("first"), assistantRec("second"),
	})
	// Append a truncated final line (no newline, half-written JSON).
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	bad, _ := json.Marshal(userRec("lost to the race"))
	f.Write(bad[:len(bad)/2])
	f.Close()

	snap, err := TranscriptSnapshot(tdir, "dev")(context.Background(), intentParent(2, 2))
	if err != nil {
		t.Fatalf("tail-tolerant load: %v", err)
	}
	if len(snap.Messages) != 2 || snap.Messages[0].Text != "first" || snap.Messages[1].Text != "second" {
		t.Fatalf("earlier messages not intact: %+v", snap.Messages)
	}
}

// A complete final line without a trailing newline loads normally.
func TestLoadNoTrailingNewline(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	good := func(text string) []byte {
		b, _ := json.Marshal(userRec(text))
		return b
	}
	body := append(append(good("a"), '\n'), good("b")...)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	recs, err := loadTranscriptJSONL(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(recs) != 2 {
		t.Fatalf("got %d records, want 2", len(recs))
	}
}

// Corruption in the middle of the file is a real error, not tolerated.
func TestMidFileCorruptionIsError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	good := func(text string) []byte { b, _ := json.Marshal(userRec(text)); return b }
	var body []byte
	body = append(body, good("a")...)
	body = append(body, '\n')
	body = append(body, []byte("{not json")...)
	body = append(body, '\n')
	body = append(body, good("c")...)
	body = append(body, '\n')
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := loadTranscriptJSONL(path); err == nil {
		t.Fatal("mid-file corruption must error")
	}
}

func TestSnapshotFromRows(t *testing.T) {
	now := time.Unix(1700000000, 0)
	rows := []ActivityRow{
		{Worker: "w1", Kind: "tool_use", Summary: "ran search", Detail: strings.Repeat("d", 3000), CreatedAt: now},
		{Worker: "planner", Kind: "wake", Summary: "planned next", CreatedAt: now},
	}
	snap := SnapshotFromRows(rows, `{"goal":"x"}`)
	if snap.Overview != `{"goal":"x"}` {
		t.Fatalf("overview: %q", snap.Overview)
	}
	if len(snap.Messages) != 2 {
		t.Fatalf("messages: %+v", snap.Messages)
	}
	first := snap.Messages[0]
	if first.Role != "w1" || !strings.HasPrefix(first.Text, "ran search\n") {
		t.Fatalf("row 0: %+v", first)
	}
	// The detail is capped; summary + capped detail + suffix bounds the total.
	if !strings.HasSuffix(first.Text, truncSuffix) {
		t.Fatalf("detail not truncated: %q", first.Text)
	}
	if n := utf8.RuneCountInString(first.Text); n > len("ran search\n")+MaxMessageRunes+utf8.RuneCountInString(truncSuffix) {
		t.Fatalf("detail not truncated: %d runes", n)
	}
	if snap.Messages[1].Text != "planned next" {
		t.Fatalf("row 1: %+v", snap.Messages[1])
	}
	// Cap at the last 40.
	many := make([]ActivityRow, 45)
	for i := range many {
		many[i] = ActivityRow{Worker: "w", Kind: "k", Summary: "s" + itoa(int64(i))}
	}
	if got := len(SnapshotFromRows(many, "").Messages); got != MaxSnapshotMessages {
		t.Fatalf("rows cap: got %d", got)
	}
}

func TestTruncateRunesRuneSafe(t *testing.T) {
	s := strings.Repeat("日", MaxMessageRunes+10)
	got := truncateRunes(s, MaxMessageRunes)
	if !utf8.ValidString(got) {
		t.Fatal("invalid utf8 after truncation")
	}
	if !strings.HasSuffix(got, truncSuffix) {
		t.Fatal("missing truncation suffix")
	}
	if n := utf8.RuneCountInString(got); n != MaxMessageRunes+utf8.RuneCountInString(truncSuffix) {
		t.Fatalf("got %d runes", n)
	}
	if truncateRunes("short", MaxMessageRunes) != "short" {
		t.Fatal("short text must pass through")
	}
}

func TestFreezeSnapshotCapsAndStamps(t *testing.T) {
	msgs := make([]SnapshotMessage, MaxSnapshotMessages+5)
	for i := range msgs {
		msgs[i] = SnapshotMessage{Role: "u", Text: itoa(int64(i))}
	}
	now := time.Unix(123, 0)
	out := freezeSnapshot(Snapshot{Messages: msgs, Overview: "ov"}, intentParent(7, 8), now)
	if len(out.Messages) != MaxSnapshotMessages || out.Messages[0].Text != "5" {
		t.Fatalf("cap: %+v", out.Messages)
	}
	if out.Parent != (Parent{Type: ParentIntent, ID: 8, TaskID: 7}) || !out.TakenAt.Equal(now) || out.Overview != "ov" {
		t.Fatalf("stamp: %+v", out)
	}
	// Aliasing: mutating the source afterwards must not touch the freeze.
	msgs[44].Text = "tampered"
	if out.Messages[len(out.Messages)-1].Text == "tampered" {
		t.Fatal("freeze aliased the source slice")
	}
}

func TestTranscriptSnapshotRespectsCtx(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := TranscriptSnapshot(t.TempDir(), "dev")(ctx, intentParent(1, 1)); !errors.Is(err, context.Canceled) {
		t.Fatalf("ctx: got %v", err)
	}
}
