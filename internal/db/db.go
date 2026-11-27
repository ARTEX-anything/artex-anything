// Package db implements the global application database for the server:
// one SQLite file (typically <DataDir>/app.db) holding runtime settings
// today and conversation/session tables in later stages.
//
// Ported from ARTEX server/manager.go:263-337 (AGPL-3.0); adapted:
// Postgres→sqlite, typed getters.
//
// Design notes (patterns copied from engine/store/sqlite/store.go):
//   - Same pure-Go driver (modernc.org/sqlite, CGO_ENABLED=0 safe) — no new
//     driver dependency is introduced.
//   - Same DSN handling: file paths become file:/// URIs with pragmas
//     appended (busy_timeout, foreign_keys, WAL, synchronous=NORMAL), so the
//     absolute Windows paths the server passes (<DataDir>/app.db) work.
//   - Same connection policy for file DBs: WAL + bounded pool of
//     min(8, max(4, NumCPU())) connections, and every autocommit write goes
//     through the same bounded busy-retry (withBusyRetry).
//   - Migrations are an ordered list of idempotent DDL statements, run
//     top-to-bottom on every Open — extending the schema is appending one
//     more CREATE TABLE IF NOT EXISTS (the store's style). Later stages
//     append conversations/session tables to the same list, never edit it.
package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, registered as "sqlite"
	sqlite3 "modernc.org/sqlite"
	sqlite3lib "modernc.org/sqlite/lib"
)

// Settings keys (ARTEX manager.go:251-288 key naming, "workers" ported here).
const (
	// SettingWorkers is the persisted concurrent worker count.
	SettingWorkers = "workers"
)

// DefaultWorkers is the concurrent worker count when the setting is unset
// (ARTEX manager.go:283-284).
const DefaultWorkers = 3

// migrations is the ordered, idempotent schema list. ALWAYS append — never
// edit or reorder existing entries — so an existing app.db upgrades in place
// on the next Open.
var migrations = []string{
	`CREATE TABLE IF NOT EXISTS settings (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL
	)`,

	// Standalone conversations (chat threads) + their activity stream. Ported
	// from ARTEX db/schema.sql §I; adapted: no llm_profile_id (one global LLM
	// profile here), TIMESTAMPTZ→TEXT (RFC3339 UTC), BIGSERIAL→INTEGER
	// (sqlite rowid AUTOINCREMENT), partial indexes dropped (no tool_use_id).
	`CREATE TABLE IF NOT EXISTS conversations (
		id         INTEGER PRIMARY KEY,
		agent_key  TEXT NOT NULL,
		title      TEXT NOT NULL DEFAULT '',
		pinned_at  TEXT,
		created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
		updated_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
	)`,
	`CREATE TABLE IF NOT EXISTS conversation_activities (
		id              INTEGER PRIMARY KEY,
		conversation_id INTEGER NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
		worker          TEXT,
		kind            TEXT,
		tool            TEXT,
		is_error        INTEGER NOT NULL DEFAULT 0,
		summary         TEXT,
		detail          TEXT,
		created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
	)`,
	`CREATE INDEX IF NOT EXISTS idx_conversations_pinned ON conversations(pinned_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_conversations_updated ON conversations(updated_at DESC, id DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_conv_act ON conversation_activities(conversation_id, id)`,
}

// DB is a handle to the global application SQLite database.
type DB struct {
	db     *sql.DB
	closed atomic.Bool
}

// Open opens (creating if needed) the app database at path. The server
// passes filepath.Join(dataDir, "app.db"). Close must be called to release
// the underlying handle; writes after Close return a "db closed" error.
func Open(ctx context.Context, path string) (*DB, error) {
	dsn := dsnFor(path)
	sqldb, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("appdb: open %s: %w", path, err)
	}
	pool := filePoolSize()
	sqldb.SetMaxOpenConns(pool)
	sqldb.SetMaxIdleConns(pool)
	if err := sqldb.PingContext(ctx); err != nil {
		sqldb.Close()
		return nil, fmt.Errorf("appdb: ping %s: %w", path, err)
	}
	d := &DB{db: sqldb}
	if err := d.migrate(ctx); err != nil {
		sqldb.Close()
		return nil, err
	}
	return d, nil
}

// filePoolSize is the connection-pool bound for file-backed DBs:
// min(8, max(4, runtime.NumCPU())) — engine/store/sqlite's policy.
func filePoolSize() int {
	n := runtime.NumCPU()
	if n < 4 {
		n = 4
	}
	if n > 8 {
		n = 8
	}
	return n
}

// dsnFor builds the driver DSN for a file path, appending connection pragmas
// (same pragmas as engine/store/sqlite). Absolute Windows paths become
// canonical file:/// URIs (escapes spaces/unicode; sqlite URI parsing
// understands the /C:/... form).
func dsnFor(path string) string {
	filePragmas := "_pragma=busy_timeout(10000)" +
		"&_pragma=foreign_keys(ON)" +
		"&_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(NORMAL)"
	if strings.HasPrefix(path, "file:") {
		if strings.Contains(path, "?") {
			return path
		}
		return path + "?" + filePragmas
	}
	slash := filepath.ToSlash(path)
	if !filepath.IsAbs(path) {
		return "file:" + slash + "?" + filePragmas
	}
	u := url.URL{Scheme: "file", Path: "/" + slash}
	return u.String() + "?" + filePragmas
}

// migrate runs the ordered migration list (idempotent on every Open).
func (d *DB) migrate(ctx context.Context) error {
	for _, stmt := range migrations {
		if _, err := d.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("appdb: migrate: %w", err)
		}
	}
	return nil
}

// --- Connection plumbing: closed guard + busy retry ------------------------
//
// Copied from engine/store/sqlite/store.go: WAL + a >1-connection pool means
// concurrent writers serialize at the storage engine and surplus writes
// return SQLITE_BUSY; busy_timeout(10000) makes the driver wait, and every
// autocommit write additionally gets the bounded exponential backoff.

// errDBClosed is returned by every write when the DB has been closed.
var errDBClosed = errors.New("appdb: db closed")

// busyRetryBackoffs is the bounded exponential backoff between write retries
// after SQLITE_BUSY (~860ms total worst case).
var busyRetryBackoffs = []time.Duration{
	10 * time.Millisecond,
	50 * time.Millisecond,
	100 * time.Millisecond,
	250 * time.Millisecond,
	500 * time.Millisecond,
}

// isBusy reports whether err is a SQLITE_BUSY/SQLITE_LOCKED error.
func isBusy(err error) bool {
	if err == nil {
		return false
	}
	var serr *sqlite3.Error
	if errors.As(err, &serr) {
		switch serr.Code() {
		case sqlite3lib.SQLITE_BUSY, sqlite3lib.SQLITE_LOCKED:
			return true
		}
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "SQLITE_BUSY") ||
		strings.Contains(msg, "SQLITE_LOCKED") ||
		strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked")
}

// withBusyRetry runs op, retrying with bounded exponential backoff while it
// reports SQLITE_BUSY. Backoff sleeps abort early when ctx is done.
func withBusyRetry(ctx context.Context, op func() error) error {
	for attempt := 0; ; attempt++ {
		err := op()
		if !isBusy(err) {
			return err
		}
		if attempt >= len(busyRetryBackoffs) {
			return fmt.Errorf("appdb: write still busy after %d retries: %w", attempt, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("appdb: write abandoned while busy: %w", err)
		case <-time.After(busyRetryBackoffs[attempt]):
		}
	}
}

// checkOpen reports errDBClosed once the DB has been closed.
func (d *DB) checkOpen() error {
	if d.closed.Load() {
		return errDBClosed
	}
	return nil
}

// exec runs one write statement on the autocommit path (retry-on-busy +
// closed guard).
func (d *DB) exec(ctx context.Context, q string, args ...any) error {
	if err := d.checkOpen(); err != nil {
		return err
	}
	return withBusyRetry(ctx, func() error {
		_, err := d.db.ExecContext(ctx, q, args...)
		return err
	})
}

// Close releases the underlying database handle. Idempotent (database/sql
// Close is); writes after Close return "db closed".
func (d *DB) Close() error {
	d.closed.Store(true)
	return d.db.Close()
}

// --- Settings ---------------------------------------------------------------

// GetSetting returns the stored value for key; ok is false when the key has
// no row (not an error).
func (d *DB) GetSetting(key string) (value string, ok bool, err error) {
	if err := d.checkOpen(); err != nil {
		return "", false, err
	}
	ctx := context.Background()
	err = withBusyRetry(ctx, func() error {
		return d.db.QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, key).Scan(&value)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("appdb: GetSetting(%s): %w", key, err)
	}
	return value, true, nil
}

// SetSetting upserts one setting row.
func (d *DB) SetSetting(key, value string) error {
	return d.exec(context.Background(),
		`INSERT INTO settings(key, value) VALUES (?,?)
		 ON CONFLICT(key) DO UPDATE SET value=excluded.value`,
		key, value)
}

// --- Workers setting ---------------------------------------------------------
//
// Ported from ARTEX server/manager.go:317-337 (AGPL-3.0); adapted:
// Postgres→sqlite. Workers() is read per task start by the server, so a
// change applies to tasks started afterwards (existing tasks keep the count
// they started with).

// Workers returns the configured concurrent worker count. Default 3 when the
// setting is unset or holds an unparsable/non-positive value.
func (d *DB) Workers() int {
	v, ok, err := d.GetSetting(SettingWorkers)
	if err != nil || !ok {
		return DefaultWorkers
	}
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n <= 0 {
		return DefaultWorkers
	}
	return n
}

// SetWorkers persists the concurrent worker count. Values <=0 are rejected
// with a descriptive error; the stored value is left unchanged.
func (d *DB) SetWorkers(n int) error {
	if n <= 0 {
		return fmt.Errorf("appdb: SetWorkers: workers must be > 0 (got %d)", n)
	}
	return d.SetSetting(SettingWorkers, strconv.Itoa(n))
}
