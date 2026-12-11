package memory

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Queue row states (spec 4.6).
const (
	stateQueued  = "queued"
	stateHeld    = "held"
	stateSent    = "sent"
	stateDone    = "done"
	stateFailed  = "failed"
	stateDropped = "dropped"
)

// maxAttempts is the failure that drops a row.
const maxAttempts = 3

// keepEnded is how long done and dropped rows stay listed.
const keepEnded = 7 * 24 * time.Hour

const schema = `
CREATE TABLE IF NOT EXISTS memory_retain_queue (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	bank TEXT NOT NULL,
	document TEXT NOT NULL,
	kind TEXT NOT NULL,
	strategy TEXT NOT NULL DEFAULT '',
	session_id TEXT NOT NULL DEFAULT '',
	bytes INTEGER NOT NULL DEFAULT 0,
	sha256 TEXT NOT NULL DEFAULT '',
	state TEXT NOT NULL,
	attempts INTEGER NOT NULL DEFAULT 0,
	next_at INTEGER NOT NULL DEFAULT 0,
	op TEXT NOT NULL DEFAULT '',
	error TEXT NOT NULL DEFAULT '',
	item TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS memory_retain_queue_state ON memory_retain_queue(state, bank, id);
CREATE TABLE IF NOT EXISTS memory_cursors (
	session_id TEXT PRIMARY KEY,
	path TEXT NOT NULL DEFAULT '',
	"offset" INTEGER NOT NULL DEFAULT 0,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS memory_banks (
	id TEXT PRIMARY KEY,
	created_at INTEGER NOT NULL
);`

// queue is the durable retain queue: rows in sqlite, text in dir/<id>.txt.
type queue struct {
	db  *sql.DB
	dir string
}

func openQueue(db *sql.DB, dir string) (*queue, error) {
	if _, err := db.Exec(schema + importedSchema); err != nil {
		return nil, fmt.Errorf("memory: creating queue tables: %w", err)
	}
	return &queue{db: db, dir: dir}, nil
}

// row is a queue row as Drain reads it.
type row struct {
	id                                     int64
	bank, document, kind, strategy, sessID string
	bytes                                  int
	sum, state, op, item                   string
	attempts                               int
	nextAt                                 int64
}

// newRow is one bank's row of a retain.
type newRow struct {
	bank, document, kind, strategy, session string
	item                                    RetainItem // without content
}

func ms(t time.Time) int64 { return t.UnixMilli() }

func (q *queue) textPath(id int64) string {
	return filepath.Join(q.dir, strconv.FormatInt(id, 10)+".txt")
}

// add stores one queued row per bank, all holding text. The rows and files
// exist together or not at all.
func (q *queue) add(ctx context.Context, now time.Time, text string, rows []newRow) ([]int64, error) {
	sum := sha256.Sum256([]byte(text))
	hexSum := hex.EncodeToString(sum[:])
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var ids []int64
	var files []string
	cleanup := func() {
		for _, f := range files {
			_ = os.Remove(f)
		}
	}
	for _, r := range rows {
		item, err := json.Marshal(r.item)
		if err != nil {
			return nil, err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO memory_retain_queue
			(bank, document, kind, strategy, session_id, bytes, sha256, state, item, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.bank, r.document, r.kind, r.strategy, r.session, len(text), hexSum, stateQueued, string(item), ms(now), ms(now))
		if err != nil {
			cleanup()
			return nil, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			cleanup()
			return nil, err
		}
		path := q.textPath(id)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			cleanup()
			return nil, fmt.Errorf("memory: writing queue text: %w", err)
		}
		files = append(files, path)
		ids = append(ids, id)
	}
	if err := tx.Commit(); err != nil {
		cleanup()
		return nil, err
	}
	return ids, nil
}

// QueueRows lists every queue row, oldest first, without text.
func (b *Broker) QueueRows(ctx context.Context) ([]QueueRow, error) {
	rs, err := b.q.db.QueryContext(ctx, `SELECT id, bank, document, kind, session_id, state, attempts, error
		FROM memory_retain_queue ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rs.Close() }()
	out := []QueueRow{}
	for rs.Next() {
		var r QueueRow
		if err := rs.Scan(&r.ID, &r.Bank, &r.Document, &r.Kind, &r.SessionID, &r.State, &r.Attempts, &r.Error); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rs.Err()
}

func (q *queue) counts(ctx context.Context) (QueueCounts, error) {
	rs, err := q.db.QueryContext(ctx, `SELECT state, COUNT(*) FROM memory_retain_queue
		WHERE state IN (?, ?, ?, ?) GROUP BY state`, stateQueued, stateHeld, stateSent, stateFailed)
	if err != nil {
		return QueueCounts{}, err
	}
	defer func() { _ = rs.Close() }()
	var c QueueCounts
	for rs.Next() {
		var state string
		var n int
		if err := rs.Scan(&state, &n); err != nil {
			return QueueCounts{}, err
		}
		switch state {
		case stateQueued:
			c.Queued = n
		case stateHeld:
			c.Held = n
		case stateSent:
			c.Sent = n
		case stateFailed:
			c.Failed = n
		}
	}
	return c, rs.Err()
}

func (q *queue) rowsIn(ctx context.Context, states ...string) ([]row, error) {
	// Only placeholders are joined into the query; the states are arguments.
	//nolint:gosec // G202: the concatenated part is a run of "?" placeholders
	query := `SELECT id, bank, document, kind, strategy, session_id, bytes, sha256, state, op, item, attempts, next_at
		FROM memory_retain_queue WHERE state IN (?` + strings.Repeat(",?", len(states)-1) + `) ORDER BY id`
	args := make([]any, len(states))
	for i, s := range states {
		args[i] = s
	}
	rs, err := q.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rs.Close() }()
	var out []row
	for rs.Next() {
		var r row
		if err := rs.Scan(&r.id, &r.bank, &r.document, &r.kind, &r.strategy, &r.sessID, &r.bytes, &r.sum,
			&r.state, &r.op, &r.item, &r.attempts, &r.nextAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rs.Err()
}

func (q *queue) setState(ctx context.Context, now time.Time, id int64, state string) error {
	_, err := q.db.ExecContext(ctx, `UPDATE memory_retain_queue SET state = ?, updated_at = ? WHERE id = ?`,
		state, ms(now), id)
	return err
}

// cursor is a session's stored transcript cursor and when it last queued.
func (q *queue) cursor(ctx context.Context, session string) (Cursor, time.Time, error) {
	var c Cursor
	var at int64
	err := q.db.QueryRowContext(ctx, `SELECT path, "offset", updated_at FROM memory_cursors WHERE session_id = ?`,
		session).Scan(&c.Path, &c.Offset, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return Cursor{}, time.Time{}, nil
	}
	if err != nil {
		return Cursor{}, time.Time{}, err
	}
	return c, time.UnixMilli(at), nil
}

func (q *queue) setCursor(ctx context.Context, now time.Time, session string, c Cursor) error {
	_, err := q.db.ExecContext(ctx, `INSERT INTO memory_cursors (session_id, path, "offset", updated_at)
		VALUES (?, ?, ?, ?) ON CONFLICT(session_id) DO UPDATE SET path = excluded.path,
		"offset" = excluded."offset", updated_at = excluded.updated_at`, session, c.Path, c.Offset, ms(now))
	return err
}

func (q *queue) bankMade(ctx context.Context, bank string) (bool, error) {
	var n int
	err := q.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_banks WHERE id = ?`, bank).Scan(&n)
	return n > 0, err
}

func (q *queue) markBank(ctx context.Context, now time.Time, bank string) error {
	_, err := q.db.ExecContext(ctx, `INSERT OR IGNORE INTO memory_banks (id, created_at) VALUES (?, ?)`, bank, ms(now))
	return err
}

// prune deletes done and dropped rows older than keepEnded.
func (q *queue) prune(ctx context.Context, now time.Time) error {
	_, err := q.db.ExecContext(ctx, `DELETE FROM memory_retain_queue WHERE state IN (?, ?) AND updated_at < ?`,
		stateDone, stateDropped, ms(now.Add(-keepEnded)))
	return err
}
