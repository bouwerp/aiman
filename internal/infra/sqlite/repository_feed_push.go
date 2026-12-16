package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

// ensureFeedPushNotes creates feed_push_notes: one row per feed push steering
// note, its lists as JSON and its times in unix ms like the other feed tables.
func ensureFeedPushNotes(db *sql.DB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS feed_push_notes(
			note INTEGER PRIMARY KEY,
			session_id TEXT NOT NULL,
			pushed_at INTEGER NOT NULL,
			events TEXT NOT NULL,
			subs TEXT NOT NULL,
			rules TEXT NOT NULL,
			topics TEXT NOT NULL,
			facts TEXT NOT NULL,
			outcome TEXT NOT NULL DEFAULT '',
			evidence TEXT NOT NULL DEFAULT '',
			decided_at INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE INDEX IF NOT EXISTS idx_feed_push_notes_pushed ON feed_push_notes(pushed_at);`,
		`CREATE INDEX IF NOT EXISTS idx_feed_push_notes_outcome ON feed_push_notes(outcome);`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			return err
		}
	}
	return nil
}

// AddFeedPushNote stores a pushed note with no outcome.
func (r *Repository) AddFeedPushNote(ctx context.Context, n domain.FeedPushNote) error {
	lists := []any{n.Events, n.Subs, n.Rules, n.Topics, n.Facts}
	enc := make([]any, len(lists))
	for i, l := range lists {
		s, err := feedListJSON(l)
		if err != nil {
			return fmt.Errorf("failed to encode feed push note: %w", err)
		}
		enc[i] = s
	}
	if _, err := r.exec(ctx,
		`INSERT INTO feed_push_notes(note, session_id, pushed_at, events, subs, rules, topics, facts, outcome, evidence, decided_at)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		n.Note, n.SessionID, feedMS(n.PushedAt), enc[0], enc[1], enc[2], enc[3], enc[4], n.Outcome, n.Evidence, feedMS(n.DecidedAt)); err != nil {
		return fmt.Errorf("failed to add feed push note: %w", err)
	}
	return nil
}

// feedListJSON encodes a list, a nil list as [].
func feedListJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	if string(b) == "null" {
		return "[]", nil
	}
	return string(b), nil
}

const feedPushNoteCols = `p.note, p.session_id, p.pushed_at, p.events, p.subs, p.rules, p.topics, p.facts,
	p.outcome, p.evidence, p.decided_at, s.delivered_at`

// PendingFeedPushNotes lists notes with no outcome, oldest first, DeliveredAt
// joined from steer_notes.delivered_at (zero while queued or when the row is
// gone).
func (r *Repository) PendingFeedPushNotes(ctx context.Context) ([]domain.FeedPushNote, error) {
	return r.queryFeedPushNotes(ctx, `SELECT `+feedPushNoteCols+` FROM feed_push_notes p
		LEFT JOIN steer_notes s ON s.id = p.note
		WHERE p.outcome = '' ORDER BY p.pushed_at, p.note`)
}

// ListFeedPushNotes lists notes pushed at or after since, oldest first.
func (r *Repository) ListFeedPushNotes(ctx context.Context, since time.Time) ([]domain.FeedPushNote, error) {
	return r.queryFeedPushNotes(ctx, `SELECT `+feedPushNoteCols+` FROM feed_push_notes p
		LEFT JOIN steer_notes s ON s.id = p.note
		WHERE p.pushed_at >= ? ORDER BY p.pushed_at, p.note`, feedMS(since))
}

// SetFeedPushOutcome stores a note's decided outcome.
func (r *Repository) SetFeedPushOutcome(ctx context.Context, note int64, outcome, evidence string, at time.Time) error {
	if _, err := r.exec(ctx, `UPDATE feed_push_notes SET outcome = ?, evidence = ?, decided_at = ? WHERE note = ?`,
		outcome, evidence, feedMS(at), note); err != nil {
		return fmt.Errorf("failed to set feed push outcome: %w", err)
	}
	return nil
}

// PruneFeedPushNotes deletes notes pushed before before.
func (r *Repository) PruneFeedPushNotes(ctx context.Context, before time.Time) error {
	if _, err := r.exec(ctx, `DELETE FROM feed_push_notes WHERE pushed_at < ?`, feedMS(before)); err != nil {
		return fmt.Errorf("failed to prune feed push notes: %w", err)
	}
	return nil
}

func (r *Repository) queryFeedPushNotes(ctx context.Context, q string, args ...any) ([]domain.FeedPushNote, error) {
	rows, err := r.rd.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to list feed push notes: %w", err)
	}
	defer rows.Close()
	var out []domain.FeedPushNote
	for rows.Next() {
		var n domain.FeedPushNote
		var pushed, decided int64
		var events, subs, rules, topics, facts string
		var delivered sql.NullString
		if err := rows.Scan(&n.Note, &n.SessionID, &pushed, &events, &subs, &rules, &topics, &facts,
			&n.Outcome, &n.Evidence, &decided, &delivered); err != nil {
			return nil, fmt.Errorf("failed to scan feed push note: %w", err)
		}
		n.PushedAt, n.DecidedAt = feedTime(pushed), feedTime(decided)
		if delivered.Valid && delivered.String != "" {
			t, err := parseStoredTime(delivered.String)
			if err != nil {
				return nil, err
			}
			n.DeliveredAt = t.UTC()
		}
		for _, f := range []struct {
			raw string
			dst any
		}{{events, &n.Events}, {subs, &n.Subs}, {rules, &n.Rules}, {topics, &n.Topics}, {facts, &n.Facts}} {
			if err := json.Unmarshal([]byte(f.raw), f.dst); err != nil {
				return nil, fmt.Errorf("failed to decode feed push note %d: %w", n.Note, err)
			}
		}
		out = append(out, n)
	}
	return out, rows.Err()
}
