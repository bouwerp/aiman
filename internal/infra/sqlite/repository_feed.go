package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

const feedHighWaterKey = "high_water"

func ensureFeedTables(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS feed_batches(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			event_ids TEXT NOT NULL,
			up_to_event_id INTEGER NOT NULL,
			state TEXT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			agent TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '',
			error TEXT NOT NULL DEFAULT '',
			started_at INTEGER NOT NULL,
			ended_at INTEGER NOT NULL DEFAULT 0,
			calls INTEGER NOT NULL DEFAULT 0,
			tokens_in INTEGER NOT NULL DEFAULT 0,
			tokens_out INTEGER NOT NULL DEFAULT 0,
			tokens_cache INTEGER NOT NULL DEFAULT 0,
			cost_usd REAL NOT NULL DEFAULT 0,
			duration_ms INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE INDEX IF NOT EXISTS idx_feed_batches_state ON feed_batches(state);`,
		// The action cards and thread holds were removed; older databases drop
		// their tables here.
		`DROP TABLE IF EXISTS feed_actions;`,
		`DROP TABLE IF EXISTS feed_holds;`,
		`CREATE TABLE IF NOT EXISTS feed_state(
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);`,
		// feed_digests holds the digest events FoldDigests makes. id is negative,
		// from the manager's own sequence; members is the JSON array of the
		// folded feed.db event ids and event the JSON of the digest FeedEvent.
		`CREATE TABLE IF NOT EXISTS feed_digests(
			id INTEGER PRIMARY KEY,
			members TEXT NOT NULL,
			event TEXT NOT NULL,
			created_at INTEGER NOT NULL
		);`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	return addFeedCostColumns(db)
}

// addFeedCostColumns adds the cost columns to a feed_batches table made
// before they existed.
func addFeedCostColumns(db *sql.DB) error {
	have := map[string]bool{}
	rows, err := db.Query(`PRAGMA table_info(feed_batches)`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var cid, notnull, pk int
		var name, typ string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		have[name] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, c := range [][2]string{{"calls", "INTEGER"}, {"tokens_in", "INTEGER"}, {"tokens_out", "INTEGER"},
		{"tokens_cache", "INTEGER"}, {"cost_usd", "REAL"}, {"duration_ms", "INTEGER"}} {
		if have[c[0]] {
			continue
		}
		if _, err := db.Exec(`ALTER TABLE feed_batches ADD COLUMN ` + c[0] + ` ` + c[1] + ` NOT NULL DEFAULT 0`); err != nil {
			return err
		}
	}
	return nil
}

func feedMS(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func feedTime(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v).UTC()
}

func feedJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// CutFeedBatch inserts the batch and sets high_water to b.UpToEventID in one
// transaction. It returns the batch with its id.
func (r *Repository) CutFeedBatch(ctx context.Context, b domain.FeedBatch) (domain.FeedBatch, error) {
	ids, err := feedJSON(nonNilInts(b.EventIDs))
	if err != nil {
		return b, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return b, err
	}
	defer func() { _ = tx.Rollback() }()
	res, err := tx.ExecContext(ctx, `INSERT INTO feed_batches(event_ids, up_to_event_id, state, attempts, agent, model, summary, error, started_at, ended_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)`, ids, b.UpToEventID, string(b.State), b.Attempts, b.Agent, b.Model, b.Summary, b.Error,
		feedMS(b.StartedAt), feedMS(b.EndedAt))
	if err != nil {
		return b, err
	}
	if b.ID, err = res.LastInsertId(); err != nil {
		return b, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO feed_state(key, value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, feedHighWaterKey, strconv.FormatInt(b.UpToEventID, 10)); err != nil {
		return b, err
	}
	if err := tx.Commit(); err != nil {
		return b, err
	}
	r.changed(ChangeOther)
	return b, nil
}

func nonNilInts(v []int64) []int64 {
	if v == nil {
		return []int64{}
	}
	return v
}

// FeedHighWater is the newest event id any batch has cut, 0 before the first.
func (r *Repository) FeedHighWater(ctx context.Context) (int64, error) {
	var v string
	err := r.rd.QueryRowContext(ctx, `SELECT value FROM feed_state WHERE key = ?`, feedHighWaterKey).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(v, 10, 64)
}

// UpdateFeedBatch rewrites a batch's mutable fields.
func (r *Repository) UpdateFeedBatch(ctx context.Context, b domain.FeedBatch) error {
	_, err := r.db.ExecContext(ctx, `UPDATE feed_batches SET state=?, attempts=?, agent=?, model=?, summary=?, error=?, started_at=?, ended_at=?,
		calls=?, tokens_in=?, tokens_out=?, tokens_cache=?, cost_usd=?, duration_ms=? WHERE id=?`,
		string(b.State), b.Attempts, b.Agent, b.Model, b.Summary, b.Error, feedMS(b.StartedAt), feedMS(b.EndedAt),
		b.Calls, b.TokensIn, b.TokensOut, b.TokensCache, b.CostUSD, b.DurationMS, b.ID)
	if err == nil {
		r.changed(ChangeOther)
	}
	return err
}

const feedBatchCols = `id, event_ids, up_to_event_id, state, attempts, agent, model, summary, error, started_at, ended_at, calls, tokens_in, tokens_out, tokens_cache, cost_usd, duration_ms`

type feedScanner interface{ Scan(dest ...any) error }

func scanFeedBatch(s feedScanner) (domain.FeedBatch, error) {
	var b domain.FeedBatch
	var ids, state string
	var started, ended int64
	if err := s.Scan(&b.ID, &ids, &b.UpToEventID, &state, &b.Attempts, &b.Agent, &b.Model, &b.Summary, &b.Error, &started, &ended, &b.Calls, &b.TokensIn, &b.TokensOut, &b.TokensCache, &b.CostUSD, &b.DurationMS); err != nil {
		return b, err
	}
	if err := json.Unmarshal([]byte(ids), &b.EventIDs); err != nil {
		return b, err
	}
	b.State = domain.FeedBatchState(state)
	b.StartedAt, b.EndedAt = feedTime(started), feedTime(ended)
	return b, nil
}

// GetFeedBatch reads one batch; a missing id is sql.ErrNoRows.
func (r *Repository) GetFeedBatch(ctx context.Context, id int64) (domain.FeedBatch, error) {
	return scanFeedBatch(r.rd.QueryRowContext(ctx, `SELECT `+feedBatchCols+` FROM feed_batches WHERE id = ?`, id))
}

func (r *Repository) queryFeedBatches(ctx context.Context, query string, args ...any) ([]domain.FeedBatch, error) {
	rows, err := r.rd.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.FeedBatch
	for rows.Next() {
		b, err := scanFeedBatch(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// ListFeedBatches lists batches newest first.
func (r *Repository) ListFeedBatches(ctx context.Context, limit int) ([]domain.FeedBatch, error) {
	return r.queryFeedBatches(ctx, `SELECT `+feedBatchCols+` FROM feed_batches ORDER BY id DESC LIMIT ?`, limit)
}

// RunningFeedBatches lists batches still in state running, oldest first.
func (r *Repository) RunningFeedBatches(ctx context.Context) ([]domain.FeedBatch, error) {
	return r.queryFeedBatches(ctx, `SELECT `+feedBatchCols+` FROM feed_batches WHERE state = 'running' ORDER BY id ASC`)
}

// DailyFeedBatches counts the batches started at or after since.
func (r *Repository) DailyFeedBatches(ctx context.Context, since time.Time) (int, error) {
	var n int
	err := r.rd.QueryRowContext(ctx, `SELECT COUNT(*) FROM feed_batches WHERE started_at >= ?`, feedMS(since)).Scan(&n)
	return n, err
}

// SaveFeedDigest stores a digest event under the next negative id (one below
// the smallest stored, -1 for the first) and returns it with that id.
func (r *Repository) SaveFeedDigest(ctx context.Context, members []int64, e domain.FeedEvent) (domain.FeedEvent, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return e, err
	}
	defer func() { _ = tx.Rollback() }()
	var lowest int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MIN(id), 0) FROM feed_digests`).Scan(&lowest); err != nil {
		return e, err
	}
	e.ID = min(lowest, 0) - 1
	mem, err := feedJSON(nonNilInts(members))
	if err != nil {
		return e, err
	}
	ev, err := feedJSON(e)
	if err != nil {
		return e, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO feed_digests(id, members, event, created_at) VALUES(?,?,?,?)`,
		e.ID, mem, ev, time.Now().UnixMilli()); err != nil {
		return e, err
	}
	if err := tx.Commit(); err != nil {
		return e, err
	}
	r.changed(ChangeOther)
	return e, nil
}

// FeedDigests reads stored digest events by id, ascending id; unknown ids are
// left out.
func (r *Repository) FeedDigests(ctx context.Context, ids []int64) ([]domain.FeedEvent, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	q := `SELECT event FROM feed_digests WHERE id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + `) ORDER BY id` //nolint:gosec // G202: the query adds only ? placeholders
	rows, err := r.rd.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.FeedEvent
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var e domain.FeedEvent
		if err := json.Unmarshal([]byte(raw), &e); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// FeedBatchPage is one batch of a page.
type FeedBatchPage struct {
	domain.FeedBatch
}

// FeedBatchesPage lists batches newest first, those with an id below before
// when it is positive.
func (r *Repository) FeedBatchesPage(ctx context.Context, limit int, before int64) ([]FeedBatchPage, error) {
	q := `SELECT b.id, b.event_ids, b.up_to_event_id, b.state, b.attempts, b.agent, b.model, b.summary, b.error, b.started_at, b.ended_at,
		b.calls, b.tokens_in, b.tokens_out, b.tokens_cache, b.cost_usd, b.duration_ms
		FROM feed_batches b`
	var args []any
	if before > 0 {
		q += ` WHERE b.id < ?`
		args = append(args, before)
	}
	q += ` ORDER BY b.id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := r.rd.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []FeedBatchPage
	for rows.Next() {
		var p FeedBatchPage
		var ids, state string
		var started, ended int64
		b := &p.FeedBatch
		if err := rows.Scan(&b.ID, &ids, &b.UpToEventID, &state, &b.Attempts, &b.Agent, &b.Model, &b.Summary, &b.Error, &started, &ended,
			&b.Calls, &b.TokensIn, &b.TokensOut, &b.TokensCache, &b.CostUSD, &b.DurationMS); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(ids), &b.EventIDs); err != nil {
			return nil, err
		}
		b.State = domain.FeedBatchState(state)
		b.StartedAt, b.EndedAt = feedTime(started), feedTime(ended)
		out = append(out, p)
	}
	return out, rows.Err()
}
