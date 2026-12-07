package feeddb

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Request is one operator request the collector runs for a subscription
// (test, dry run, purge).
type Request struct {
	ID, Sub, Op, State, Result, Error string
	StartedAt, EndedAt                time.Time
}

// StartRequest records a request as running. A zero StartedAt is now.
func (w *Writer) StartRequest(ctx context.Context, r Request) error {
	if r.ID == "" {
		return fmt.Errorf("feed request has no id")
	}
	if r.StartedAt.IsZero() {
		r.StartedAt = time.Now()
	}
	_, err := w.db.ExecContext(ctx, `INSERT INTO requests(id, sub, op, state, started_at) VALUES(?,?,?,'running',?)`,
		r.ID, r.Sub, r.Op, ms(r.StartedAt))
	return err
}

// FinishRequest sets a request's end state, result and error, ended now.
func (w *Writer) FinishRequest(ctx context.Context, id, state, result, errText string) error {
	res, err := w.db.ExecContext(ctx, `UPDATE requests SET state = ?, result = ?, error = ?, ended_at = ? WHERE id = ?`,
		state, result, errText, time.Now().UnixMilli(), id)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("feed request %s: %w", id, sql.ErrNoRows)
	}
	return nil
}

// RequestSeen reports whether a request with this id was started.
func (w *Writer) RequestSeen(ctx context.Context, id string) (bool, error) {
	var n int
	if err := w.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM requests WHERE id = ?`, id).Scan(&n); err != nil {
		return false, err
	}
	return n > 0, nil
}

// Requests lists a subscription's requests, newest start first; an empty sub
// is every subscription.
func (r *Reader) Requests(ctx context.Context, sub string) ([]Request, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT id, sub, op, state, result, error, started_at, COALESCE(ended_at, 0)
		FROM requests WHERE ? = '' OR sub = ? ORDER BY started_at DESC, id DESC`, sub, sub)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Request
	for rows.Next() {
		var q Request
		var started, ended int64
		if err := rows.Scan(&q.ID, &q.Sub, &q.Op, &q.State, &q.Result, &q.Error, &started, &ended); err != nil {
			return nil, err
		}
		q.StartedAt, q.EndedAt = fromMS(started), fromMS(ended)
		out = append(out, q)
	}
	return out, rows.Err()
}
