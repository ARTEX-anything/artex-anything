package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Standalone conversations: ChatGPT-style chat threads bound to an agent key,
// each with an append-only activity stream. Ported from ARTEX
// db/conversation.go + db/schema.sql §I (AGPL-3.0); adapted:
//   - Postgres→sqlite: TIMESTAMPTZ→TEXT (RFC3339 UTC, sqliteTimeLayout),
//     now()→strftime DEFAULT / nowUTC() args, NULLS LAST→sqlite's natural
//     DESC NULL-last ordering, $n→?, RETURNING kept (modernc supports it).
//   - conversations.llm_profile_id dropped: this app has a single global LLM
//     profile (documented deviation), so the profile-override columns and the
//     ConversationTokenSummaries aggregation have no counterpart.
//   - conversation_activities drops tool_use_id and the four token columns
//     (engine-level usage accounting lives with the engine, not here).
//   - ARTEX enforced agent keys via FK to its agents table; there is no
//     agents table here, so ValidAgentKey below validates in the store layer
//     instead (documented deviation).
//
// Like the settings methods, every method is context-free: it runs on
// context.Background() through the shared busy-retry plumbing in db.go.

// sqliteTimeLayout is the RFC3339 UTC form every timestamp column in this
// file is written and compared in (fixed fractional seconds keep values
// produced within the same second still sorting correctly as TEXT).
const sqliteTimeLayout = "2006-01-02T15:04:05.000Z07:00"

// nowUTC is this file's counterpart of Postgres now().
func nowUTC() string { return time.Now().UTC().Format(sqliteTimeLayout) }

// b2i maps a Go bool onto sqlite's INTEGER boolean (no native BOOL type).
func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// AgentKeys are the builtin agent identities a standalone conversation may
// bind to — the same three ARTEX seeds as builtin agents (db/db.go:197-206).
// They also drive the task-scoped orchestration loop, but ARTEX deliberately
// lets standalone conversations reuse them (the conversation runs the generic
// chat agent with that role's prompts, not the autonomous loop), and parity
// is the point of this port: "talk to the planner / a worker / the main
// agent" outside any task.
var AgentKeys = []string{"planner", "mainagent", "worker"}

var agentKeySet = map[string]bool{
	"planner":   true,
	"mainagent": true,
	"worker":    true,
}

// ValidAgentKey reports whether agentKey may open a standalone conversation:
// one of the builtin agent identities (AgentKeys), non-blank.
func ValidAgentKey(agentKey string) bool {
	return agentKeySet[agentKey]
}

// Conversation is one standalone chat thread bound to an agent key.
type Conversation struct {
	ID        int64      `json:"id"`
	AgentKey  string     `json:"agent_key"`
	Title     string     `json:"title"`
	Pinned    bool       `json:"pinned"`
	PinnedAt  *time.Time `json:"pinned_at,omitempty"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`

	// pinnedAt is the raw scan target for the pinned_at column (TEXT NULL —
	// the driver hands it back as string); finalizeConv derives the exported
	// Pinned/PinnedAt pair from it.
	pinnedAt sql.NullString
}

// finalizeConv derives Pinned/PinnedAt from the scanned pinned_at column
// (non-null == pinned), matching ARTEX's scanConv.
func finalizeConv(c *Conversation) {
	if !c.pinnedAt.Valid {
		return
	}
	t, err := parseDBTime(c.pinnedAt.String)
	if err != nil {
		return
	}
	c.Pinned = true
	c.PinnedAt = &t
}

// ConversationPatch updates only the fields whose pointers are non-nil.
type ConversationPatch struct {
	Title  *string
	Pinned *bool
}

// ConvActivity is one recorded step of a conversation (human message or an
// agent execution step). Summary is the list payload; Detail is the full
// blob, lazy-loaded via ConvActivityDetail.
type ConvActivity struct {
	ID        int64     `json:"id"`
	Worker    string    `json:"worker,omitempty"`
	Kind      string    `json:"kind,omitempty"`
	Tool      string    `json:"tool,omitempty"`
	IsError   bool      `json:"is_error"`
	Summary   string    `json:"summary,omitempty"`
	Detail    string    `json:"-"`
	CreatedAt time.Time `json:"created_at"`
}

// convCols is the Conversation column set (ARTEX's convCols, minus the
// dropped llm_profile_id).
const convCols = `id, agent_key, title, pinned_at, created_at, updated_at`

// convActivityCols is the summary-only column set shared by the list and page
// queries (detail is lazy-loaded via ConvActivityDetail).
const convActivityCols = `id, COALESCE(worker,''), COALESCE(kind,''), COALESCE(tool,''), is_error, COALESCE(summary,''), created_at`

// parseDBTime parses one stored timestamp column. The modernc driver hands
// TEXT columns back as string (database/sql does not convert into
// time.Time), so every scan in this file goes through here.
func parseDBTime(s string) (time.Time, error) {
	if t, err := time.Parse(sqliteTimeLayout, s); err == nil {
		return t, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("appdb: bad stored timestamp %q: %w", s, err)
	}
	return t, nil
}

// scanConv scans one conversation row in the convCols shape into c,
// deriving Pinned/PinnedAt from pinned_at (non-null == pinned).
func scanConv(s scanner, c *Conversation) error {
	var pinnedAt, createdAt, updatedAt sql.NullString
	if err := s.Scan(&c.ID, &c.AgentKey, &c.Title, &pinnedAt, &createdAt, &updatedAt); err != nil {
		return err
	}
	c.pinnedAt = pinnedAt
	finalizeConv(c)
	var err error
	if c.CreatedAt, err = parseDBTime(createdAt.String); err != nil {
		return err
	}
	c.UpdatedAt, err = parseDBTime(updatedAt.String)
	return err
}

// scanConvActivity scans one summary row (the convActivityCols shape).
func scanConvActivity(s scanner) (ConvActivity, error) {
	var a ConvActivity
	var createdAt string
	if err := s.Scan(&a.ID, &a.Worker, &a.Kind, &a.Tool, &a.IsError, &a.Summary, &createdAt); err != nil {
		return a, err
	}
	t, err := parseDBTime(createdAt)
	if err != nil {
		return a, err
	}
	a.CreatedAt = t
	return a, nil
}

// scanner is satisfied by both *sql.Row and *sql.Rows.
type scanner interface{ Scan(...any) error }

// CreateConversation opens a new chat thread for agentKey with an initial
// title (empty string allowed). The caller must have validated agentKey with
// ValidAgentKey (deviation: ARTEX enforced this via an agents FK).
func (d *DB) CreateConversation(agentKey, title string) (*Conversation, error) {
	ctx := context.Background()
	if err := d.checkOpen(); err != nil {
		return nil, err
	}
	var c Conversation
	err := withBusyRetry(ctx, func() error {
		return scanConv(d.db.QueryRowContext(ctx, `
INSERT INTO conversations(agent_key, title, pinned_at) VALUES (?, ?, NULL)
RETURNING `+convCols, agentKey, title), &c)
	})
	if err != nil {
		return nil, fmt.Errorf("appdb: CreateConversation: %w", err)
	}
	return &c, nil
}

// ListConversations returns all threads, pinned ones first (newest pin wins
// within the pinned group), then most-recently-updated first — ARTEX's
// ordering. sqlite's DESC puts NULLs last natively, so no NULLS LAST needed.
func (d *DB) ListConversations() ([]*Conversation, error) {
	ctx := context.Background()
	if err := d.checkOpen(); err != nil {
		return nil, err
	}
	rows, err := d.db.QueryContext(ctx, `SELECT `+convCols+` FROM conversations
ORDER BY (pinned_at IS NOT NULL) DESC, pinned_at DESC, updated_at DESC, id DESC`)
	if err != nil {
		return nil, fmt.Errorf("appdb: ListConversations: %w", err)
	}
	defer rows.Close()
	out := []*Conversation{}
	for rows.Next() {
		var c Conversation
		if err := scanConv(rows, &c); err != nil {
			return nil, err
		}
		out = append(out, &c)
	}
	return out, rows.Err()
}

// GetConversation returns one thread (nil, nil if absent).
func (d *DB) GetConversation(id int64) (*Conversation, error) {
	ctx := context.Background()
	if err := d.checkOpen(); err != nil {
		return nil, err
	}
	var c Conversation
	err := scanConv(d.db.QueryRowContext(ctx,
		`SELECT `+convCols+` FROM conversations WHERE id=?`, id), &c)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("appdb: GetConversation(%d): %w", id, err)
	}
	return &c, nil
}

// UpdateConversation applies a partial title/pin mutation and returns the
// updated row (nil, nil if absent). Pinning an already-pinned conversation
// preserves its original pin order (COALESCE); unpinning clears pinned_at.
// Like ARTEX's set_updated_at trigger, any update also bumps updated_at.
func (d *DB) UpdateConversation(id int64, patch ConversationPatch) (*Conversation, error) {
	ctx := context.Background()
	if err := d.checkOpen(); err != nil {
		return nil, err
	}
	// Build the SET list from the non-nil patch fields (ARTEX did this with
	// CASE WHEN ?::boolean ...; explicit list building keeps sqlite's typing
	// free of driver boolean-parameter quirks).
	sets := []string{"updated_at=?"}
	args := []any{nowUTC()}
	if patch.Title != nil {
		sets = append(sets, "title=?")
		args = append(args, *patch.Title)
	}
	if patch.Pinned != nil {
		if *patch.Pinned {
			sets = append(sets, "pinned_at=COALESCE(pinned_at,?)")
			args = append(args, nowUTC())
		} else {
			sets = append(sets, "pinned_at=NULL")
		}
	}
	args = append(args, id)

	var c Conversation
	err := withBusyRetry(ctx, func() error {
		err := scanConv(d.db.QueryRowContext(ctx,
			`UPDATE conversations SET `+strings.Join(sets, ", ")+` WHERE id=? RETURNING `+convCols,
			args...), &c)
		if err != nil {
			c = Conversation{}
		}
		return err
	})
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("appdb: UpdateConversation(%d): %w", id, err)
	}
	return &c, nil
}

// TouchConversation bumps updated_at so the thread floats to the top of the
// list. Unknown ids are a no-op (matching ARTEX).
func (d *DB) TouchConversation(id int64) error {
	return d.exec(context.Background(),
		`UPDATE conversations SET updated_at=? WHERE id=?`, nowUTC(), id)
}

// DeleteConversation removes a thread; its activities cascade via the FK
// (the foreign_keys pragma is enabled by the DSN).
func (d *DB) DeleteConversation(id int64) error {
	return d.exec(context.Background(), `DELETE FROM conversations WHERE id=?`, id)
}

// AppendConvActivity records one step of a conversation and returns its row
// id. Empty worker/kind/tool/summary/detail are stored as NULL (ARTEX's
// NULLIF) and read back as ” via COALESCE.
func (d *DB) AppendConvActivity(convID int64, a ConvActivity) (int64, error) {
	ctx := context.Background()
	if err := d.checkOpen(); err != nil {
		return 0, err
	}
	var id int64
	err := withBusyRetry(ctx, func() error {
		return d.db.QueryRowContext(ctx, `
INSERT INTO conversation_activities(conversation_id, worker, kind, tool, is_error, summary, detail)
VALUES (?, NULLIF(?,''), NULLIF(?,''), NULLIF(?,''), ?, NULLIF(?,''), NULLIF(?,''))
RETURNING id`,
			convID, a.Worker, a.Kind, a.Tool, b2i(a.IsError), a.Summary, a.Detail).Scan(&id)
	})
	if err != nil {
		return 0, fmt.Errorf("appdb: AppendConvActivity(%d): %w", convID, err)
	}
	return id, nil
}

// ConvActivityList returns a conversation's steps after sinceID (exclusive)
// in ascending id order, capped at limit (default 500) — the forward-polling
// cursor API. The returned cursor is the highest id seen (sinceID when there
// are no newer rows), ready to pass back as the next sinceID. Summary-only
// columns (detail is lazy-loaded via ConvActivityDetail).
func (d *DB) ConvActivityList(convID, sinceID int64, limit int) ([]ConvActivity, int64, error) {
	if limit <= 0 {
		limit = 500
	}
	ctx := context.Background()
	if err := d.checkOpen(); err != nil {
		return nil, sinceID, err
	}
	rows, err := d.db.QueryContext(ctx, `SELECT `+convActivityCols+`
FROM conversation_activities WHERE conversation_id=? AND id>? ORDER BY id LIMIT ?`,
		convID, sinceID, limit)
	if err != nil {
		return nil, sinceID, fmt.Errorf("appdb: ConvActivityList(%d): %w", convID, err)
	}
	defer rows.Close()
	out := []ConvActivity{}
	cursor := sinceID
	for rows.Next() {
		a, err := scanConvActivity(rows)
		if err != nil {
			return nil, sinceID, err
		}
		if a.ID > cursor {
			cursor = a.ID
		}
		out = append(out, a)
	}
	return out, cursor, rows.Err()
}

// ConvActivityPage returns one page for reverse (newest-first) pagination: up
// to limit steps ending before id `before` (exclusive; before<=0 = the latest
// page), returned in ASCENDING id order. hasMore reports whether still-older
// steps exist before the returned window, so the client can stop loading
// earlier history on scroll-up. Summary-only columns (detail is
// lazy-loaded via ConvActivityDetail).
func (d *DB) ConvActivityPage(convID, before int64, limit int) ([]ConvActivity, bool, error) {
	if limit <= 0 {
		limit = 200
	}
	ctx := context.Background()
	if err := d.checkOpen(); err != nil {
		return nil, false, err
	}
	// fetch one extra row to detect whether older history remains before this window.
	rows, err := d.db.QueryContext(ctx, `SELECT `+convActivityCols+`
FROM conversation_activities
WHERE conversation_id=? AND (? <= 0 OR id < ?)
ORDER BY id DESC LIMIT ?`, convID, before, before, limit+1)
	if err != nil {
		return nil, false, fmt.Errorf("appdb: ConvActivityPage(%d): %w", convID, err)
	}
	defer rows.Close()
	desc := []ConvActivity{}
	for rows.Next() {
		a, err := scanConvActivity(rows)
		if err != nil {
			return nil, false, err
		}
		desc = append(desc, a)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(desc) > limit
	if hasMore {
		desc = desc[:limit]
	}
	// reverse the newest-first window into ascending id order for display.
	out := make([]ConvActivity, len(desc))
	for i, a := range desc {
		out[len(desc)-1-i] = a
	}
	return out, hasMore, nil
}

// ConvActivityDetail lazily returns the full detail blob for one step of a
// conversation (” when the row is absent or has no detail).
func (d *DB) ConvActivityDetail(convID, id int64) (string, error) {
	ctx := context.Background()
	if err := d.checkOpen(); err != nil {
		return "", err
	}
	var s sql.NullString
	err := d.db.QueryRowContext(ctx,
		`SELECT detail FROM conversation_activities WHERE id=? AND conversation_id=?`, id, convID).Scan(&s)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("appdb: ConvActivityDetail(%d,%d): %w", convID, id, err)
	}
	return s.String, nil
}
