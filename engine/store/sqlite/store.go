// Package sqlite implements store.GraphStore on top of SQLite via the
// pure-Go modernc.org/sqlite driver (CGO_ENABLED=0 safe).
//
// Design notes:
//   - Schema is generated from the pack: every Domain.Entities entry with a
//     DedupKey and SoftIdentity=false gets ONE partial unique index over
//     json_extract(payload, '$.<field>') expressions, WHERE type='<name>' —
//     the ARTEX db/schema.sql:83-91 mechanism, pack-declared (D9).
//   - SoftIdentity types get no unique index; UpsertEntity does advisory
//     matching on the dedupKey payload fields (exact match, no match → insert).
//   - Intent claiming is CAS open→running (ARTEX db/exploration.go).
//   - Frontier ordering: priority DESC, id ASC over open intents.
//   - Timestamps are stored as RFC3339Nano TEXT in UTC.
//
// DSN handling (see Open): ":memory:" maps to a unique shared-cache memory
// URI with MaxOpenConns(1) so the database lives as long as the handle;
// file paths are converted to file:/// URIs with pragmas appended
// (busy_timeout, foreign_keys, WAL for files).
//
// Connection policy (see Open): file DBs run WAL with a bounded connection
// pool (min(8, max(4, NumCPU))) plus a bounded busy-retry on every
// autocommit write; a pool of >1 lets WAL do its job (one writer + many
// readers) instead of serializing every statement behind one connection.
// ":memory:" keeps exactly one connection: a shared-cache memory DB only
// exists while at least one connection holds it, and concurrent connections
// to the same shared cache serialize on table-level locks (SQLITE_LOCKED),
// so one connection is both required for lifetime and optimal for
// throughput.
package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // pure-Go SQLite driver, registered as "sqlite"
	sqlite3 "modernc.org/sqlite"
	sqlite3lib "modernc.org/sqlite/lib"

	"github.com/artex-anything/artex-anything/engine"
	"github.com/artex-anything/artex-anything/engine/store"
	"github.com/artex-anything/artex-anything/pack"
)

// Compile-time assertion: *Store satisfies the FROZEN GraphStore contract.
var _ store.GraphStore = (*Store)(nil)

// Register this implementation as the engine's "sqlite" driver so callers
// can use store.Open after blank-importing this package (see cmd/golden).
func init() {
	store.RegisterDriver("sqlite", Open)
}

// timeLayout is the canonical on-disk timestamp format (UTC).
const timeLayout = time.RFC3339Nano

// memCounter gives every :memory: Open a distinct shared-cache name so
// concurrent in-memory stores (e.g. tests) never see each other's data.
var memCounter atomic.Int64

// Store is a SQLite-backed GraphStore for one pack.
type Store struct {
	db          *sql.DB
	pack        *pack.Pack
	entityTypes map[string]pack.EntityType
	closed      atomic.Bool
}

// entityTypeNameRE is the accepted charset for entity type names. Names end
// up inside generated DDL (dedup index names, WHERE type='...' literals)
// and the sqlite side must not trust hand-built packs (pack.Validate
// enforces the same rule upstream — this is the defense-in-depth guard).
var entityTypeNameRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// Open opens (creating if needed) a SQLite GraphStore at path, generating
// the schema — including per-entity-type dedup indexes — from p.
//
// Connection policy:
//   - ":memory:" → exactly one connection. A shared-cache memory DB lives
//     only while a connection holds it (lifetime), and extra connections to
//     the same shared cache serialize on table locks (SQLITE_LOCKED), so
//     one connection is required AND optimal. Every pragma is guaranteed on
//     the single connection.
//   - file DBs → WAL + bounded pool of min(8, max(4, runtime.NumCPU()))
//     connections. WAL enables one writer concurrent with many readers; a
//     single-connection pool would nullify that and become a global
//     chokepoint across tasks. Writers serialize at the storage engine (as
//     SQLite requires); concurrent writes surface as SQLITE_BUSY, handled
//     two ways: the busy_timeout(10000) pragma (driver-level wait) and a
//     bounded exponential busy-retry on every autocommit write (see
//     withBusyRetry).
//
// Accepted path forms:
//   - ":memory:"      → private-by-construction shared-cache memory DB
//   - "file:..." URI  → passed through (pragmas appended if no query present)
//   - anything else   → filesystem path (absolute paths become file:/// URIs)
func Open(ctx context.Context, path string, p *pack.Pack) (store.GraphStore, error) {
	if p == nil {
		return nil, fmt.Errorf("sqlite store: pack must not be nil")
	}
	if err := validateEntityTypeNames(p); err != nil {
		return nil, err
	}
	isMemory := path == ":memory:"
	dsn := dsnFor(path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlite store: open %s: %w", path, err)
	}
	pool := 1
	if !isMemory {
		pool = filePoolSize()
	}
	db.SetMaxOpenConns(pool)
	db.SetMaxIdleConns(pool)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("sqlite store: ping %s: %w", path, err)
	}
	s := &Store{db: db, pack: p, entityTypes: map[string]pack.EntityType{}}
	for _, et := range p.Domain.Entities {
		s.entityTypes[et.Name] = et
	}
	if err := s.migrate(ctx); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// filePoolSize is the connection-pool bound for file-backed DBs:
// min(8, max(4, runtime.NumCPU())).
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

// validateEntityTypeNames rejects entity type names outside
// ^[a-z][a-z0-9_]{0,63}$ before any pack-derived DDL is generated.
func validateEntityTypeNames(p *pack.Pack) error {
	for _, et := range p.Domain.Entities {
		if !entityTypeNameRE.MatchString(et.Name) {
			return fmt.Errorf("sqlite store: entity type name %q invalid: must match ^[a-z][a-z0-9_]{0,63}$", et.Name)
		}
	}
	return nil
}

// dsnFor builds the driver DSN, appending connection pragmas.
func dsnFor(path string) string {
	filePragmas := "_pragma=busy_timeout(10000)" +
		"&_pragma=foreign_keys(ON)" +
		"&_pragma=journal_mode(WAL)" +
		"&_pragma=synchronous(NORMAL)"
	memPragmas := "_pragma=busy_timeout(10000)" +
		"&_pragma=foreign_keys(ON)"

	if strings.HasPrefix(path, "file:") {
		if strings.Contains(path, "?") {
			return path
		}
		return path + "?" + filePragmas
	}
	if path == ":memory:" {
		// Unique shared-cache name per Open: shared cache lets the single
		// pooled connection see a stable in-memory database, while the
		// unique name isolates concurrent Open(":memory:") handles.
		return fmt.Sprintf("file:artex-anything-mem-%d?mode=memory&cache=shared&%s",
			memCounter.Add(1), memPragmas)
	}
	slash := filepath.ToSlash(path)
	if !filepath.IsAbs(path) {
		return "file:" + slash + "?" + filePragmas
	}
	// Absolute path → canonical file:/// URI (escapes spaces/unicode; sqlite
	// URI parsing understands the empty authority + /C:/... form on Windows).
	u := url.URL{Scheme: "file", Path: "/" + slash}
	return u.String() + "?" + filePragmas
}

// --- Connection plumbing: closed guard + busy retry ----------------------
//
// With WAL engaged and a >1-connection pool on file DBs, concurrent writers
// serialize at the storage engine and surplus writes return SQLITE_BUSY.
// The busy_timeout pragma makes the driver wait (10s default), but the wait
// can still expire under sustained contention or with a shorter per-DSN
// override — so every autocommit write also goes through withBusyRetry,
// a bounded exponential backoff that respects ctx cancellation. Single-
// statement autocommit writes are always safe to retry: a BUSY failure
// means SQLite did not commit (the statement is rolled back atomically).

// errStoreClosed is returned by every write when the store has been closed.
var errStoreClosed = errors.New("sqlite store: store closed")

// busyRetryBackoffs is the bounded exponential backoff between write
// retries after SQLITE_BUSY (~860ms total worst case).
var busyRetryBackoffs = []time.Duration{
	10 * time.Millisecond,
	50 * time.Millisecond,
	100 * time.Millisecond,
	250 * time.Millisecond,
	500 * time.Millisecond,
}

// isBusy reports whether err is a SQLITE_BUSY/SQLITE_LOCKED error. It uses
// the driver's typed error code when available (*sqlite.Error.Code) and
// falls back to message matching so future driver versions or wrapped
// errors still classify.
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
			return fmt.Errorf("sqlite store: write still busy after %d retries: %w", attempt, err)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("sqlite store: write abandoned while busy: %w", err)
		case <-time.After(busyRetryBackoffs[attempt]):
		}
	}
}

// checkOpen reports errStoreClosed once the store has been closed.
func (s *Store) checkOpen() error {
	if s.closed.Load() {
		return errStoreClosed
	}
	return nil
}

// exec runs one write statement on the autocommit path (retry-on-busy +
// closed guard). All writes outside explicit transactions go through this.
func (s *Store) exec(ctx context.Context, q string, args ...any) (sql.Result, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	var res sql.Result
	err := withBusyRetry(ctx, func() error {
		r, e := s.db.ExecContext(ctx, q, args...)
		res = r
		return e
	})
	return res, err
}

// queryRowScan runs one statement that returns a single row (RETURNING
// writes and scalar reads) and scans it (retry-on-busy + closed guard).
func (s *Store) queryRowScan(ctx context.Context, q string, dest []any, args ...any) error {
	if err := s.checkOpen(); err != nil {
		return err
	}
	return withBusyRetry(ctx, func() error {
		return s.db.QueryRowContext(ctx, q, args...).Scan(dest...)
	})
}

// beginTx opens a write transaction, retrying Begin on SQLITE_BUSY (the
// statements inside hold the write lock and cannot see BUSY; Commit can, in
// rare checkpoint-starved cases — the busy_timeout pragma covers that).
func (s *Store) beginTx(ctx context.Context) (*sql.Tx, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	var tx *sql.Tx
	err := withBusyRetry(ctx, func() error {
		t, e := s.db.BeginTx(ctx, nil)
		if e == nil {
			tx = t
		}
		return e
	})
	return tx, err
}

// migrate creates tables and pack-derived indexes (idempotent).
func (s *Store) migrate(ctx context.Context) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS tasks (
			id          INTEGER PRIMARY KEY,
			pack        TEXT NOT NULL,
			goal        TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			status      TEXT NOT NULL DEFAULT 'open',
			created_at  TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS nodes (
			id              INTEGER PRIMARY KEY,
			task_id         INTEGER NOT NULL REFERENCES tasks(id),
			kind            TEXT NOT NULL,
			state           TEXT NOT NULL,
			priority        INTEGER NOT NULL DEFAULT 0,
			payload         TEXT NOT NULL DEFAULT '{}',
			origin          TEXT NOT NULL DEFAULT '',
			owner           TEXT NOT NULL DEFAULT '',
			created_at      TEXT NOT NULL,
			updated_at      TEXT NOT NULL,
			content_version INTEGER NOT NULL DEFAULT 1
		)`,
		// Frontier: kind+state+priority DESC+id (covering; ORDER BY matches).
		`CREATE INDEX IF NOT EXISTS idx_nodes_frontier
			ON nodes(task_id, kind, state, priority DESC, id)`,
		`CREATE INDEX IF NOT EXISTS idx_nodes_task_kind
			ON nodes(task_id, kind, id)`,
		// Idempotent lineage edges; self-loops rejected by CHECK.
		`CREATE TABLE IF NOT EXISTS edges (
			task_id INTEGER NOT NULL REFERENCES tasks(id),
			from_id INTEGER NOT NULL,
			rel     TEXT NOT NULL,
			to_id   INTEGER NOT NULL,
			PRIMARY KEY (task_id, from_id, rel, to_id),
			CHECK (from_id <> to_id)
		)`,
		`CREATE TABLE IF NOT EXISTS entities (
			id         INTEGER PRIMARY KEY,
			type       TEXT NOT NULL,
			payload    TEXT NOT NULL DEFAULT '{}',
			task_ids   TEXT NOT NULL DEFAULT '[]',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_entities_type ON entities(type)`,
		`CREATE TABLE IF NOT EXISTS anchors (
			task_id   INTEGER NOT NULL REFERENCES tasks(id),
			node_id   INTEGER NOT NULL REFERENCES nodes(id),
			entity_id INTEGER NOT NULL REFERENCES entities(id),
			PRIMARY KEY (task_id, node_id, entity_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_anchors_entity ON anchors(task_id, entity_id)`,
		`CREATE TABLE IF NOT EXISTS activity (
			id         INTEGER PRIMARY KEY,
			task_id    INTEGER NOT NULL REFERENCES tasks(id),
			node_id    INTEGER,
			worker     TEXT NOT NULL DEFAULT '',
			kind       TEXT NOT NULL DEFAULT '',
			tool       TEXT NOT NULL DEFAULT '',
			is_error   INTEGER NOT NULL DEFAULT 0,
			summary    TEXT NOT NULL DEFAULT '',
			detail     TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_activity_task ON activity(task_id, id)`,
		// Approvals: persisted human-in-the-loop decisions for guard "ask"
		// rules (CAS pending → approved|denied in DecideApproval).
		`CREATE TABLE IF NOT EXISTS approvals (
			id         INTEGER PRIMARY KEY,
			task_id    INTEGER NOT NULL REFERENCES tasks(id),
			tool       TEXT NOT NULL,
			input      TEXT NOT NULL DEFAULT '',
			status     TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','denied')),
			reason     TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			timeout_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_approvals_task ON approvals(task_id, status, id)`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("sqlite store: migrate: %w", err)
		}
	}
	// Pack-derived dedup indexes: one partial unique index per hard-identity
	// entity type (ARTEX schema.sql:83-91 mechanism, pack-declared).
	created := map[string]bool{}
	names := make([]string, 0, len(s.entityTypes))
	for name := range s.entityTypes {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		et := s.entityTypes[name]
		if et.SoftIdentity || len(et.DedupKey) == 0 {
			continue
		}
		idxName := dedupIndexName(name, created)
		exprs := make([]string, 0, len(et.DedupKey))
		for _, field := range et.DedupKey {
			path, err := jsonPathFor(field)
			if err != nil {
				return fmt.Errorf("sqlite store: entity type %s: %w", name, err)
			}
			exprs = append(exprs, fmt.Sprintf("json_extract(payload, '%s')", path))
		}
		stmt := fmt.Sprintf(
			"CREATE UNIQUE INDEX IF NOT EXISTS %s ON entities(%s) WHERE type=%s",
			idxName, strings.Join(exprs, ", "), quoteString(name))
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("sqlite store: creating dedup index %s: %w", idxName, err)
		}
	}
	return nil
}

// dedupIndexName derives a deterministic, collision-checked index name from
// an entity type name ("host.subdomain" → "uq_ent_host_subdomain").
func dedupIndexName(entityType string, created map[string]bool) string {
	var b strings.Builder
	for _, r := range strings.ToLower(entityType) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	base := "uq_ent_" + b.String()
	name := base
	for i := 2; created[name]; i++ {
		name = base + "_" + strconv.Itoa(i)
	}
	created[name] = true
	return name
}

// jsonPathFor converts a dotted payload field path ("a.b") into a SQLite
// JSON path ("$.a.b"), rejecting injection-prone field names.
func jsonPathFor(field string) (string, error) {
	if field == "" {
		return "", fmt.Errorf("dedupKey field must not be empty")
	}
	var b strings.Builder
	b.WriteString("$")
	for _, seg := range strings.Split(field, ".") {
		if seg == "" {
			return "", fmt.Errorf("invalid dedupKey field %q", field)
		}
		for _, r := range seg {
			alnum := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-'
			if !alnum {
				return "", fmt.Errorf("invalid character %q in dedupKey field %q", string(r), field)
			}
		}
		b.WriteString(".")
		b.WriteString(seg)
	}
	return b.String(), nil
}

// quoteString renders a Go string as a single-quoted SQL literal (single
// quotes doubled). Only used for pack-declared identifiers/index names.
func quoteString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func nowString() string { return time.Now().UTC().Format(timeLayout) }

func marshalPayload(payload map[string]any) (string, error) {
	if len(payload) == 0 {
		return "{}", nil
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("sqlite store: marshaling payload: %w", err)
	}
	return string(b), nil
}

func unmarshalPayload(s string) (map[string]any, error) {
	if s == "" {
		return map[string]any{}, nil
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		return nil, fmt.Errorf("sqlite store: unmarshaling payload: %w", err)
	}
	return m, nil
}

func parseTime(s string) time.Time {
	t, err := time.Parse(timeLayout, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

const nodeCols = "id, task_id, kind, state, priority, payload, origin, owner, created_at, updated_at"

func scanNode(scan func(dest ...any) error) (engine.Node, error) {
	var (
		n                         engine.Node
		payload, created, updated string
	)
	if err := scan(&n.ID, &n.TaskID, &n.Kind, &n.State, &n.Priority,
		&payload, &n.Origin, &n.Owner, &created, &updated); err != nil {
		return engine.Node{}, err
	}
	p, err := unmarshalPayload(payload)
	if err != nil {
		return engine.Node{}, err
	}
	n.Payload = p
	n.CreatedAt = parseTime(created)
	n.UpdatedAt = parseTime(updated)
	return n, nil
}

// Close releases the underlying database handle. Idempotent (database/sql
// Close is), safe to call on an already-closed store; writes after Close
// return "store closed" instead of panicking or leaking driver errors.
func (s *Store) Close() error {
	s.closed.Store(true)
	return s.db.Close()
}

// --- Tasks -------------------------------------------------------------

func (s *Store) CreateTask(ctx context.Context, packName, goal, description string) (engine.Task, error) {
	created := nowString()
	var id int64
	err := s.queryRowScan(ctx,
		`INSERT INTO tasks(pack, goal, description, status, created_at)
		 VALUES (?,?,?,?,?) RETURNING id`,
		[]any{&id}, packName, goal, description, "open", created)
	if err != nil {
		return engine.Task{}, fmt.Errorf("sqlite store: CreateTask: %w", err)
	}
	return engine.Task{
		ID: id, Pack: packName, Goal: goal, Description: description,
		Status: "open", CreatedAt: parseTime(created),
	}, nil
}

func (s *Store) GetTask(ctx context.Context, id int64) (engine.Task, error) {
	var t engine.Task
	var created string
	err := s.db.QueryRowContext(ctx,
		`SELECT id, pack, goal, description, status, created_at FROM tasks WHERE id=?`, id).
		Scan(&t.ID, &t.Pack, &t.Goal, &t.Description, &t.Status, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return engine.Task{}, fmt.Errorf("sqlite store: task %d not found", id)
	}
	if err != nil {
		return engine.Task{}, fmt.Errorf("sqlite store: GetTask: %w", err)
	}
	t.CreatedAt = parseTime(created)
	return t, nil
}

func (s *Store) SetTaskStatus(ctx context.Context, id int64, status string) error {
	res, err := s.exec(ctx, `UPDATE tasks SET status=? WHERE id=?`, status, id)
	if err != nil {
		return fmt.Errorf("sqlite store: SetTaskStatus: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("sqlite store: task %d not found", id)
	}
	return nil
}

// --- Nodes -------------------------------------------------------------

func (s *Store) AddNode(ctx context.Context, taskID int64, kind string, payload map[string]any,
	priority int, state, origin string) (int64, error) {
	if state == "" {
		state = "open"
	}
	payloadJSON, err := marshalPayload(payload)
	if err != nil {
		return 0, err
	}
	now := nowString()
	var id int64
	err = s.queryRowScan(ctx,
		`INSERT INTO nodes(task_id, kind, state, priority, payload, origin, owner, created_at, updated_at, content_version)
		 VALUES (?,?,?,?,?,?, '', ?, ?, 1) RETURNING id`,
		[]any{&id}, taskID, kind, state, priority, payloadJSON, origin, now, now)
	if err != nil {
		return 0, fmt.Errorf("sqlite store: AddNode: %w", err)
	}
	return id, nil
}

func (s *Store) GetNode(ctx context.Context, taskID, id int64) (engine.Node, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+nodeCols+` FROM nodes WHERE task_id=? AND id=?`, taskID, id)
	n, err := scanNode(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return engine.Node{}, fmt.Errorf("sqlite store: node %d not found in task %d", id, taskID)
	}
	if err != nil {
		return engine.Node{}, fmt.Errorf("sqlite store: GetNode: %w", err)
	}
	return n, nil
}

func (s *Store) ListByKind(ctx context.Context, taskID int64, kind string, limit int) ([]engine.Node, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+nodeCols+` FROM nodes WHERE task_id=? AND kind=? ORDER BY id ASC LIMIT ?`,
		taskID, kind, limit)
	if err != nil {
		return nil, fmt.Errorf("sqlite store: ListByKind: %w", err)
	}
	defer rows.Close()
	return collectNodes(rows)
}

func collectNodes(rows *sql.Rows) ([]engine.Node, error) {
	var out []engine.Node
	for rows.Next() {
		n, err := scanNode(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// SetNodeState writes state and bumps content_version + updated_at.
func (s *Store) SetNodeState(ctx context.Context, taskID, id int64, state string) error {
	res, err := s.exec(ctx,
		`UPDATE nodes SET state=?, updated_at=?, content_version=content_version+1
		 WHERE task_id=? AND id=?`,
		state, nowString(), taskID, id)
	if err != nil {
		return fmt.Errorf("sqlite store: SetNodeState: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("sqlite store: node %d not found in task %d", id, taskID)
	}
	return nil
}

func (s *Store) UpdateNodePayload(ctx context.Context, taskID, id int64, payload map[string]any) error {
	payloadJSON, err := marshalPayload(payload)
	if err != nil {
		return err
	}
	res, err := s.exec(ctx,
		`UPDATE nodes SET payload=?, updated_at=?, content_version=content_version+1
		 WHERE task_id=? AND id=?`,
		payloadJSON, nowString(), taskID, id)
	if err != nil {
		return fmt.Errorf("sqlite store: UpdateNodePayload: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("sqlite store: node %d not found in task %d", id, taskID)
	}
	return nil
}

// --- Edges -------------------------------------------------------------

// Link inserts an edge idempotently (PK on all four columns); self-loops
// are rejected by the from_id<>to_id CHECK. The conflict target is scoped
// to the PK so OR IGNORE semantics never swallow CHECK violations.
func (s *Store) Link(ctx context.Context, taskID int64, from int64, rel string, to int64) error {
	_, err := s.exec(ctx,
		`INSERT INTO edges(task_id, from_id, rel, to_id) VALUES (?,?,?,?)
		 ON CONFLICT(task_id, from_id, rel, to_id) DO NOTHING`,
		taskID, from, rel, to)
	if err != nil {
		return fmt.Errorf("sqlite store: Link: %w", err)
	}
	return nil
}

func (s *Store) EdgesTouching(ctx context.Context, taskID int64, nodeID int64) ([]engine.Edge, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT from_id, rel, to_id FROM edges
		 WHERE task_id=? AND (from_id=? OR to_id=?) ORDER BY from_id, rel, to_id`,
		taskID, nodeID, nodeID)
	if err != nil {
		return nil, fmt.Errorf("sqlite store: EdgesTouching: %w", err)
	}
	defer rows.Close()
	var out []engine.Edge
	for rows.Next() {
		var e engine.Edge
		if err := rows.Scan(&e.From, &e.Rel, &e.To); err != nil {
			return nil, fmt.Errorf("sqlite store: EdgesTouching scan: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// --- Frontier / intent lifecycle ---------------------------------------

// Frontier lists claimable intents: kind='intent' AND state='open' only.
// `paused` (worker supervision pause, ported from ARTEX's intent FSM) is
// deliberately excluded — a paused intent is not claimable until an explicit
// resume CASes it back to `open`.
func (s *Store) Frontier(ctx context.Context, taskID int64, limit int) ([]engine.Node, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+nodeCols+` FROM nodes
		 WHERE task_id=? AND kind='intent' AND state='open'
		 ORDER BY priority DESC, id ASC LIMIT ?`,
		taskID, limit)
	if err != nil {
		return nil, fmt.Errorf("sqlite store: Frontier: %w", err)
	}
	defer rows.Close()
	return collectNodes(rows)
}

// ClaimIntent atomically moves an open intent to running with the given
// owner. Returns true iff this caller won the CAS. Intent FSM:
// open → running → done|blocked|exhausted|stopped, plus the supervision
// side-states: running ⇄ paused (pause/resume), paused → stopped (task
// settle sweep), paused → running (detached chat resume). No CHECK
// constraint pins the set; every transition is a CAS.
func (s *Store) ClaimIntent(ctx context.Context, taskID, id int64, owner string) (bool, error) {
	res, err := s.exec(ctx,
		`UPDATE nodes SET state='running', owner=?, updated_at=?, content_version=content_version+1
		 WHERE task_id=? AND id=? AND kind='intent' AND state='open'`,
		owner, nowString(), taskID, id)
	if err != nil {
		return false, fmt.Errorf("sqlite store: ClaimIntent: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("sqlite store: ClaimIntent rows: %w", err)
	}
	return n == 1, nil
}

// CompareAndSetIntentState is the generic intent-state CAS behind every FSM
// transition above (claim is the open→running special case that also sets
// owner). `paused` is a legal next value: HasActiveIntent counts it, so a
// paused intent keeps the task from settling goalless until resumed or
// swept.
func (s *Store) CompareAndSetIntentState(ctx context.Context, taskID, id int64, expected, next string) (bool, error) {
	res, err := s.exec(ctx,
		`UPDATE nodes SET state=?, updated_at=?, content_version=content_version+1
		 WHERE task_id=? AND id=? AND kind='intent' AND state=?`,
		next, nowString(), taskID, id, expected)
	if err != nil {
		return false, fmt.Errorf("sqlite store: CompareAndSetIntentState: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("sqlite store: CompareAndSetIntentState rows: %w", err)
	}
	return n == 1, nil
}

// SetIntentOwner re-attributes an intent's owner without touching its state
// (the detached chat path resumes a paused intent under owner "chat"; see
// store.GraphStore).
func (s *Store) SetIntentOwner(ctx context.Context, taskID, id int64, owner string) error {
	res, err := s.exec(ctx,
		`UPDATE nodes SET owner=?, updated_at=? WHERE task_id=? AND id=? AND kind='intent'`,
		owner, nowString(), taskID, id)
	if err != nil {
		return fmt.Errorf("sqlite store: SetIntentOwner: %w", err)
	}
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return fmt.Errorf("sqlite store: SetIntentOwner: intent %d not found in task %d", id, taskID)
	}
	return nil
}

func (s *Store) HasActiveIntent(ctx context.Context, taskID int64) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM nodes
		  WHERE task_id=? AND kind='intent' AND state IN ('open','running','paused'))`, taskID).
		Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("sqlite store: HasActiveIntent: %w", err)
	}
	return exists, nil
}

func (s *Store) HasOpenGoal(ctx context.Context, taskID int64) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM nodes
		  WHERE task_id=? AND kind='goal' AND state='open')`, taskID).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("sqlite store: HasOpenGoal: %w", err)
	}
	return exists, nil
}

// --- Anchors -----------------------------------------------------------

func (s *Store) Anchor(ctx context.Context, taskID, nodeID, entityID int64) error {
	_, err := s.exec(ctx,
		`INSERT OR IGNORE INTO anchors(task_id, node_id, entity_id) VALUES (?,?,?)`,
		taskID, nodeID, entityID)
	if err != nil {
		return fmt.Errorf("sqlite store: Anchor: %w", err)
	}
	return nil
}

func (s *Store) AnchoredEntityIDs(ctx context.Context, taskID int64, kinds []string) ([]int64, error) {
	if len(kinds) == 0 {
		return []int64{}, nil
	}
	placeholders := make([]string, len(kinds))
	args := make([]any, 0, len(kinds)+1)
	args = append(args, taskID)
	for i, k := range kinds {
		placeholders[i] = "?"
		args = append(args, k)
	}
	q := `SELECT DISTINCT a.entity_id FROM anchors a
	      JOIN nodes n ON n.id=a.node_id AND n.task_id=a.task_id
	      WHERE a.task_id=? AND n.kind IN (` + strings.Join(placeholders, ",") + `)
	      ORDER BY a.entity_id`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite store: AnchoredEntityIDs: %w", err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("sqlite store: AnchoredEntityIDs scan: %w", err)
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// --- Entities ----------------------------------------------------------

// UpsertEntity inserts or merges one entity per the pack's dedup rules and
// auto-scopes it into taskID (task_ids array-union, ARTEX AddAutoScope).
//
// Hard-identity types (DedupKey set, SoftIdentity false) dedup via the
// generated unique index: a match on all dedupKey fields updates payload +
// task_ids; a miss inserts (constraint race → re-match once).
// SoftIdentity types do advisory matching only (exact dedupKey-field match;
// no unique index, so no constraint is relied upon).
// Types with no DedupKey always insert.
func (s *Store) UpsertEntity(ctx context.Context, taskID int64, entityType string,
	payload map[string]any) (int64, error) {
	et, ok := s.entityTypes[entityType]
	if !ok {
		return 0, fmt.Errorf("sqlite store: entity type %q not declared in pack %q", entityType, s.pack.Name)
	}
	payloadJSON, err := marshalPayload(payload)
	if err != nil {
		return 0, err
	}

	dedupFields := et.DedupKey
	if et.SoftIdentity || len(dedupFields) > 0 {
		if id, found, err := s.matchEntity(ctx, entityType, dedupFields, payload); err != nil {
			return 0, err
		} else if found {
			if err := s.mergeEntity(ctx, id, taskID, payloadJSON); err != nil {
				return 0, err
			}
			return id, nil
		}
	}

	id, err := s.insertEntity(ctx, entityType, payloadJSON, taskID)
	if err == nil {
		return id, nil
	}
	// Lost a race against the unique dedup index: fall back to merge.
	if isUniqueViolation(err) && !et.SoftIdentity && len(dedupFields) > 0 {
		if mid, found, merr := s.matchEntity(ctx, entityType, dedupFields, payload); merr == nil && found {
			if err := s.mergeEntity(ctx, mid, taskID, payloadJSON); err != nil {
				return 0, err
			}
			return mid, nil
		}
	}
	return 0, fmt.Errorf("sqlite store: UpsertEntity(%s): %w", entityType, err)
}

// matchEntity finds an existing entity by exact dedupKey-field match
// (json_extract IS ? — NULL-safe). Returns found=false when the type has no
// dedup fields or no row matches.
func (s *Store) matchEntity(ctx context.Context, entityType string, dedupFields []string,
	payload map[string]any) (int64, bool, error) {
	if len(dedupFields) == 0 {
		return 0, false, nil
	}
	conds := make([]string, 0, len(dedupFields)+1)
	args := make([]any, 0, len(dedupFields)+1)
	conds = append(conds, "type=?")
	args = append(args, entityType)
	for _, field := range dedupFields {
		path, err := jsonPathFor(field)
		if err != nil {
			return 0, false, fmt.Errorf("entity type %s: %w", entityType, err)
		}
		v, err := scalarDedupValue(payload, field)
		if err != nil {
			return 0, false, fmt.Errorf("entity type %s: %w", entityType, err)
		}
		conds = append(conds, fmt.Sprintf("json_extract(payload, '%s') IS ?", path))
		args = append(args, v)
	}
	q := `SELECT id FROM entities WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY id LIMIT 1`
	var id int64
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("sqlite store: entity match: %w", err)
	}
	return id, true, nil
}

// scalarDedupValue reads a (possibly dotted) field path from a payload map
// and requires it to be bindable as a scalar (nil for missing paths,
// matching SQL NULL on the json side). Non-scalar values (maps/slices) under
// a dedupKey field cannot bind to the driver — report that clearly naming
// the field instead of leaking a raw driver bind error.
func scalarDedupValue(payload map[string]any, field string) (any, error) {
	cur := any(payload)
	for _, seg := range strings.Split(field, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, nil
		}
		cur, ok = m[seg]
		if !ok {
			return nil, nil
		}
	}
	switch cur.(type) {
	case nil, string, bool, int, int64, float64, []byte:
		return cur, nil
	default:
		return nil, fmt.Errorf(
			"dedupKey field %q holds a non-scalar value (%T); dedup keys must be scalars (string/number/bool/null)", field, cur)
	}
}

// mergeEntity updates the payload and unions taskID into task_ids. The
// read-modify-write runs in one transaction: with a pooled handle (>1
// connection) concurrent merges of the same entity would otherwise race
// between SELECT task_ids and UPDATE and lose a scope entry (WAL serializes
// writers, so the transaction guarantees both merges apply).
func (s *Store) mergeEntity(ctx context.Context, id, taskID int64, payloadJSON string) error {
	tx, err := s.beginTx(ctx)
	if err != nil {
		return fmt.Errorf("sqlite store: entity merge: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var taskIDsJSON string
	err = tx.QueryRowContext(ctx, `SELECT task_ids FROM entities WHERE id=?`, id).Scan(&taskIDsJSON)
	if err != nil {
		return fmt.Errorf("sqlite store: entity merge load: %w", err)
	}
	taskIDs, err := parseTaskIDs(taskIDsJSON)
	if err != nil {
		return err
	}
	has := false
	for _, v := range taskIDs {
		if v == taskID {
			has = true
			break
		}
	}
	if !has {
		taskIDs = append(taskIDs, taskID)
		sort.Slice(taskIDs, func(i, j int) bool { return taskIDs[i] < taskIDs[j] })
	}
	b, err := json.Marshal(taskIDs)
	if err != nil {
		return fmt.Errorf("sqlite store: entity merge marshal: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`UPDATE entities SET payload=?, task_ids=?, updated_at=? WHERE id=?`,
		payloadJSON, string(b), nowString(), id); err != nil {
		return fmt.Errorf("sqlite store: entity merge update: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlite store: entity merge commit: %w", err)
	}
	return nil
}

func (s *Store) insertEntity(ctx context.Context, entityType, payloadJSON string, taskID int64) (int64, error) {
	taskIDs, _ := json.Marshal([]int64{taskID})
	now := nowString()
	var id int64
	err := s.queryRowScan(ctx,
		`INSERT INTO entities(type, payload, task_ids, created_at, updated_at)
		 VALUES (?,?,?,?,?) RETURNING id`,
		[]any{&id}, entityType, payloadJSON, string(taskIDs), now, now)
	if err != nil {
		return 0, err
	}
	return id, nil
}

func parseTaskIDs(s string) ([]int64, error) {
	if s == "" {
		return nil, nil
	}
	var out []int64
	if err := json.Unmarshal([]byte(s), &out); err != nil {
		return nil, fmt.Errorf("sqlite store: parsing task_ids %q: %w", s, err)
	}
	return out, nil
}

// isUniqueViolation classifies an insert failure as a unique-constraint
// violation. Primary check is the driver's typed error code (extended codes
// SQLITE_CONSTRAINT_UNIQUE / SQLITE_CONSTRAINT_PRIMARYKEY) — robust across
// driver versions that reword messages; the string match is retained only
// as a fallback for wrapped/foreign error types.
func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	var serr *sqlite3.Error
	if errors.As(err, &serr) {
		switch serr.Code() {
		case sqlite3lib.SQLITE_CONSTRAINT_UNIQUE, sqlite3lib.SQLITE_CONSTRAINT_PRIMARYKEY:
			return true
		}
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "unique constraint")
}

func (s *Store) GetEntity(ctx context.Context, id int64) (engine.Entity, error) {
	var (
		e       engine.Entity
		payload string
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT id, type, payload FROM entities WHERE id=?`, id).
		Scan(&e.ID, &e.Type, &payload)
	if errors.Is(err, sql.ErrNoRows) {
		return engine.Entity{}, fmt.Errorf("sqlite store: entity %d not found", id)
	}
	if err != nil {
		return engine.Entity{}, fmt.Errorf("sqlite store: GetEntity: %w", err)
	}
	p, err := unmarshalPayload(payload)
	if err != nil {
		return engine.Entity{}, err
	}
	e.Payload = p
	return e, nil
}

func (s *Store) ListEntitiesInScope(ctx context.Context, taskID int64) ([]engine.Entity, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, type, payload FROM entities
		 WHERE EXISTS (SELECT 1 FROM json_each(entities.task_ids) WHERE json_each.value = ?)
		 ORDER BY id ASC`, taskID)
	if err != nil {
		return nil, fmt.Errorf("sqlite store: ListEntitiesInScope: %w", err)
	}
	defer rows.Close()
	var out []engine.Entity
	for rows.Next() {
		var e engine.Entity
		var payload string
		if err := rows.Scan(&e.ID, &e.Type, &payload); err != nil {
			return nil, fmt.Errorf("sqlite store: ListEntitiesInScope scan: %w", err)
		}
		p, err := unmarshalPayload(payload)
		if err != nil {
			return nil, err
		}
		e.Payload = p
		out = append(out, e)
	}
	return out, rows.Err()
}

// --- Activity ----------------------------------------------------------

// escapeLike escapes LIKE wildcards in user text so q matches literally
// (paired with the ESCAPE '\' clause in SearchActivity).
func escapeLike(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(q)
}

func (s *Store) AppendActivity(ctx context.Context, taskID, nodeID int64, worker, kind, toolName, summary, detail string) (int64, error) {
	return s.appendActivityRow(ctx, taskID, nodeID, worker, kind, toolName, summary, detail)
}

// appendActivityRow inserts one activity row and returns its id. The engine
// hands the same id to its event stream, so the id must be assigned (and
// visible for TailActivity replay) atomically with the write — hence
// RETURNING on the single pooled connection.
func (s *Store) appendActivityRow(ctx context.Context, taskID, nodeID int64, worker, kind, toolName, summary, detail string) (int64, error) {
	var id int64
	err := s.queryRowScan(ctx,
		`INSERT INTO activity(task_id, node_id, worker, kind, tool, is_error, summary, detail, created_at)
		 VALUES (?,?,?,?,?,0,?,?,?) RETURNING id`,
		[]any{&id}, taskID, nodeID, worker, kind, toolName, summary, detail, nowString())
	if err != nil {
		return 0, fmt.Errorf("sqlite store: AppendActivity: %w", err)
	}
	return id, nil
}

func (s *Store) SearchActivity(ctx context.Context, taskID int64, q string, excludeNodeID int64, limit int) ([]store.ActivityHit, error) {
	if limit <= 0 {
		limit = 50
	}
	// User text is escaped for LIKE so literal searches work ("100%" must
	// not silently become a wildcard pattern); ESCAPE declares '\'.
	like := "%" + escapeLike(q) + "%"
	qry := `SELECT id, node_id, worker, kind, tool, is_error, summary, created_at FROM activity
	        WHERE task_id=? AND (summary LIKE ? ESCAPE '\' OR detail LIKE ? ESCAPE '\')
	          AND kind NOT IN ('thinking','usage')`
	args := []any{taskID, like, like}
	if excludeNodeID > 0 {
		qry += ` AND (node_id IS NULL OR node_id <> ?)`
		args = append(args, excludeNodeID)
	}
	qry += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, qry, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite store: SearchActivity: %w", err)
	}
	defer rows.Close()
	var out []store.ActivityHit
	for rows.Next() {
		var (
			h         store.ActivityHit
			nodeID    sql.NullInt64
			isError   int
			createdAt string
		)
		if err := rows.Scan(&h.ID, &nodeID, &h.Worker, &h.Kind, &h.Tool, &isError, &h.Summary, &createdAt); err != nil {
			return nil, fmt.Errorf("sqlite store: SearchActivity scan: %w", err)
		}
		h.NodeID = nodeID.Int64
		h.IsError = isError != 0
		h.CreatedAt = parseTime(createdAt)
		out = append(out, h)
	}
	return out, rows.Err()
}

// TailActivity replays activity rows with id > afterID in id ASC order
// (SSE backlog semantics: Last-Event-ID resumes exactly after it).
func (s *Store) TailActivity(ctx context.Context, taskID, afterID int64, limit int) ([]store.ActivityRow, error) {
	qry := `SELECT id, node_id, worker, kind, tool, is_error, summary, detail, created_at
	        FROM activity WHERE task_id=? AND id>? ORDER BY id ASC`
	args := []any{taskID, afterID}
	if limit > 0 {
		qry += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, qry, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite store: TailActivity: %w", err)
	}
	defer rows.Close()
	var out []store.ActivityRow
	for rows.Next() {
		var (
			r         store.ActivityRow
			nodeID    sql.NullInt64
			isError   int
			createdAt string
		)
		if err := rows.Scan(&r.ID, &nodeID, &r.Worker, &r.Kind, &r.Tool, &isError, &r.Summary, &r.Detail, &createdAt); err != nil {
			return nil, fmt.Errorf("sqlite store: TailActivity scan: %w", err)
		}
		r.NodeID = nodeID.Int64
		r.IsError = isError != 0
		r.CreatedAt = parseTime(createdAt)
		out = append(out, r)
	}
	return out, rows.Err()
}

// --- Usage ledger -------------------------------------------------------

// AppendUsage records one token-usage entry as an activity row of kind
// "usage" with the structured counts as detail JSON. One ledger: the rows
// flow through the same activity table (and TailActivity replay) as the
// execution trace.
func (s *Store) AppendUsage(ctx context.Context, taskID, nodeID int64, worker, model string, inTok, outTok, cacheRead int64) error {
	detail, err := json.Marshal(usageDetail{
		Model:           model,
		InputTokens:     inTok,
		OutputTokens:    outTok,
		CacheReadTokens: cacheRead,
	})
	if err != nil {
		return fmt.Errorf("sqlite store: AppendUsage marshal: %w", err)
	}
	if _, err := s.appendActivityRow(ctx, taskID, nodeID, worker, "usage", "", "", string(detail)); err != nil {
		return fmt.Errorf("sqlite store: AppendUsage: %w", err)
	}
	return nil
}

// usageDetail is the AppendUsage detail-JSON shape (input_tokens_reported
// is absent on pre-honest-metering rows; a missing field unmarshals as
// false, which matches those rows' semantics: input unknown).
type usageDetail struct {
	Model           string `json:"model"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
	InputReported   bool   `json:"input_tokens_reported"`
}

// UsageTotals sums a task's usage rows. ByWorker/ByModel count input+output
// tokens per worker (activity column) and per model (detail JSON);
// ByWorkerSplit carries the per-role input/output/cache-read breakdown and
// InputUnreported counts rows whose provider reported no input count. Rows
// with unparsable detail are tolerated (counted as zero) — totals must
// survive a corrupt row, not fail the whole task view.
func (s *Store) UsageTotals(ctx context.Context, taskID int64) (store.UsageTotals, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT worker, detail FROM activity WHERE task_id=? AND kind='usage' ORDER BY id ASC`, taskID)
	if err != nil {
		return store.UsageTotals{}, fmt.Errorf("sqlite store: UsageTotals: %w", err)
	}
	defer rows.Close()
	totals := store.UsageTotals{ByWorker: map[string]int64{}, ByModel: map[string]int64{}, ByWorkerSplit: map[string]store.TokenSplit{}}
	for rows.Next() {
		var worker, detail string
		if err := rows.Scan(&worker, &detail); err != nil {
			return store.UsageTotals{}, fmt.Errorf("sqlite store: UsageTotals scan: %w", err)
		}
		var d usageDetail
		if err := json.Unmarshal([]byte(detail), &d); err != nil {
			continue // corrupt detail row: counted as zero, never fatal
		}
		totals.InputTokens += d.InputTokens
		totals.OutputTokens += d.OutputTokens
		totals.CacheReadTokens += d.CacheReadTokens
		totals.ByWorker[worker] += d.InputTokens + d.OutputTokens
		totals.ByModel[d.Model] += d.InputTokens + d.OutputTokens
		split := totals.ByWorkerSplit[worker]
		split.Input += d.InputTokens
		split.Output += d.OutputTokens
		split.CacheRead += d.CacheReadTokens
		totals.ByWorkerSplit[worker] = split
		if !d.InputReported {
			totals.InputUnreported++
		}
	}
	if err := rows.Err(); err != nil {
		return store.UsageTotals{}, fmt.Errorf("sqlite store: UsageTotals rows: %w", err)
	}
	return totals, nil
}

// --- Task management ------------------------------------------------------

// ListTasks lists tasks newest-first; status "" lists every status.
func (s *Store) ListTasks(ctx context.Context, status string, limit int) ([]engine.Task, error) {
	qry := `SELECT id, pack, goal, description, status, created_at FROM tasks`
	args := []any{}
	if status != "" {
		qry += ` WHERE status=?`
		args = append(args, status)
	}
	qry += ` ORDER BY id DESC`
	if limit > 0 {
		qry += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := s.db.QueryContext(ctx, qry, args...)
	if err != nil {
		return nil, fmt.Errorf("sqlite store: ListTasks: %w", err)
	}
	defer rows.Close()
	var out []engine.Task
	for rows.Next() {
		var t engine.Task
		var created string
		if err := rows.Scan(&t.ID, &t.Pack, &t.Goal, &t.Description, &t.Status, &created); err != nil {
			return nil, fmt.Errorf("sqlite store: ListTasks scan: %w", err)
		}
		t.CreatedAt = parseTime(created)
		out = append(out, t)
	}
	return out, rows.Err()
}

// DeleteTask removes the task and everything hanging off it in ONE
// transaction, then unrefs the task from every entity it scoped: entities
// left with an empty task_ids scope are deleted with it.
func (s *Store) DeleteTask(ctx context.Context, id int64) error {
	tx, err := s.beginTx(ctx)
	if err != nil {
		return fmt.Errorf("sqlite store: DeleteTask: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var exists bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=?)`, id).Scan(&exists); err != nil {
		return fmt.Errorf("sqlite store: DeleteTask: %w", err)
	}
	if !exists {
		return fmt.Errorf("sqlite store: task %d not found", id)
	}

	// Children first (anchors reference nodes and entities).
	for _, stmt := range []string{
		`DELETE FROM anchors WHERE task_id=?`,
		`DELETE FROM edges WHERE task_id=?`,
		`DELETE FROM activity WHERE task_id=?`,
		`DELETE FROM approvals WHERE task_id=?`,
		`DELETE FROM nodes WHERE task_id=?`,
	} {
		if _, err := tx.ExecContext(ctx, stmt, id); err != nil {
			return fmt.Errorf("sqlite store: DeleteTask %s: %w", stmt, err)
		}
	}

	// Entity unref: drop the task from task_ids; delete emptied entities.
	ents, err := tx.QueryContext(ctx,
		`SELECT id, task_ids FROM entities
		 WHERE EXISTS (SELECT 1 FROM json_each(entities.task_ids) WHERE json_each.value = ?)`, id)
	if err != nil {
		return fmt.Errorf("sqlite store: DeleteTask entity scan: %w", err)
	}
	type entRef struct {
		id      int64
		taskIDs string
	}
	var refs []entRef
	for ents.Next() {
		var r entRef
		if err := ents.Scan(&r.id, &r.taskIDs); err != nil {
			ents.Close()
			return fmt.Errorf("sqlite store: DeleteTask entity row: %w", err)
		}
		refs = append(refs, r)
	}
	if err := ents.Err(); err != nil {
		ents.Close()
		return fmt.Errorf("sqlite store: DeleteTask entity rows: %w", err)
	}
	ents.Close()

	for _, r := range refs {
		taskIDs, err := parseTaskIDs(r.taskIDs)
		if err != nil {
			return err
		}
		kept := make([]int64, 0, len(taskIDs))
		for _, tid := range taskIDs {
			if tid != id {
				kept = append(kept, tid)
			}
		}
		if len(kept) == 0 {
			if _, err := tx.ExecContext(ctx, `DELETE FROM entities WHERE id=?`, r.id); err != nil {
				return fmt.Errorf("sqlite store: DeleteTask entity delete: %w", err)
			}
			continue
		}
		b, err := json.Marshal(kept)
		if err != nil {
			return fmt.Errorf("sqlite store: DeleteTask entity marshal: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE entities SET task_ids=?, updated_at=? WHERE id=?`,
			string(b), nowString(), r.id); err != nil {
			return fmt.Errorf("sqlite store: DeleteTask entity unref: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE id=?`, id); err != nil {
		return fmt.Errorf("sqlite store: DeleteTask: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlite store: DeleteTask commit: %w", err)
	}
	return nil
}

// --- Approvals ------------------------------------------------------------

const approvalCols = "id, task_id, tool, input, status, reason, created_at, timeout_at"

func scanApproval(scan func(dest ...any) error) (store.Approval, error) {
	var (
		a                store.Approval
		created, timeout string
	)
	if err := scan(&a.ID, &a.TaskID, &a.Tool, &a.Input, &a.Status, &a.Reason, &created, &timeout); err != nil {
		return store.Approval{}, err
	}
	a.CreatedAt = parseTime(created)
	a.TimeoutAt = parseTime(timeout)
	return a, nil
}

// CreateApproval inserts a pending approval row and returns its id.
func (s *Store) CreateApproval(ctx context.Context, taskID int64, tool, input string, timeoutAt time.Time) (int64, error) {
	var id int64
	err := s.queryRowScan(ctx,
		`INSERT INTO approvals(task_id, tool, input, status, reason, created_at, timeout_at)
		 VALUES (?,?,?,'pending','',?,?) RETURNING id`,
		[]any{&id}, taskID, tool, input, nowString(), timeoutAt.UTC().Format(timeLayout))
	if err != nil {
		return 0, fmt.Errorf("sqlite store: CreateApproval: %w", err)
	}
	return id, nil
}

// DecideApproval CASes pending → approved|denied. Deciding a non-pending
// (or missing) approval is an error: a decision already made is final.
func (s *Store) DecideApproval(ctx context.Context, id int64, approve bool, reason string) error {
	status := "denied"
	if approve {
		status = "approved"
	}
	res, err := s.exec(ctx,
		`UPDATE approvals SET status=?, reason=? WHERE id=? AND status='pending'`,
		status, reason, id)
	if err != nil {
		return fmt.Errorf("sqlite store: DecideApproval: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		var exists bool
		if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM approvals WHERE id=?)`, id).Scan(&exists); err != nil {
			return fmt.Errorf("sqlite store: DecideApproval: %w", err)
		}
		if !exists {
			return fmt.Errorf("sqlite store: approval %d not found", id)
		}
		return fmt.Errorf("sqlite store: approval %d already decided", id)
	}
	return nil
}

// PendingApprovals lists undecided approvals for a task, oldest first.
func (s *Store) PendingApprovals(ctx context.Context, taskID int64) ([]store.Approval, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+approvalCols+` FROM approvals WHERE task_id=? AND status='pending' ORDER BY id ASC`, taskID)
	if err != nil {
		return nil, fmt.Errorf("sqlite store: PendingApprovals: %w", err)
	}
	defer rows.Close()
	return collectApprovals(rows)
}

// ApprovalResult reads one approval; missing or wrong-task ids error.
func (s *Store) ApprovalResult(ctx context.Context, taskID, id int64) (store.Approval, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+approvalCols+` FROM approvals WHERE task_id=? AND id=?`, taskID, id)
	a, err := scanApproval(row.Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return store.Approval{}, fmt.Errorf("sqlite store: approval %d not found in task %d", id, taskID)
	}
	if err != nil {
		return store.Approval{}, fmt.Errorf("sqlite store: ApprovalResult: %w", err)
	}
	return a, nil
}

func collectApprovals(rows *sql.Rows) ([]store.Approval, error) {
	var out []store.Approval
	for rows.Next() {
		a, err := scanApproval(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
