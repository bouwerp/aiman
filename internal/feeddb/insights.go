package feeddb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

const (
	// MaxInsightBytes caps an insight's text.
	MaxInsightBytes = 1200
	// MaxInsightEvents caps the events one insight cites.
	MaxInsightEvents = 50
)

var dayRe = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)

// InsightWriter is serve's handle on the insights table. It never migrates.
type InsightWriter struct{ db *sql.DB }

// OpenInsightWriter opens the file read-write for the insights table only. It
// returns ErrNoDatabase while the collector has not created the file.
func OpenInsightWriter(path string) (*InsightWriter, error) {
	if err := requireFile(path); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", dsn(path, "_txlock=immediate"))
	if err != nil {
		return nil, fmt.Errorf("open feed database insight writer: %w", err)
	}
	db.SetMaxOpenConns(1)
	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &InsightWriter{db: db}, nil
}

// Close closes the handle.
func (w *InsightWriter) Close() error { return w.db.Close() }

// Put stores in as the topic's next version (1 + the newest) in one
// transaction and returns it with ID and Version set. It refuses an empty
// topic or text, text over MaxInsightBytes and more than MaxInsightEvents
// event ids. A zero At is now.
func (w *InsightWriter) Put(ctx context.Context, in domain.FeedInsight) (domain.FeedInsight, error) {
	switch {
	case strings.TrimSpace(in.Topic) == "":
		return in, errors.New("feed insight has no topic")
	case strings.TrimSpace(in.Text) == "":
		return in, errors.New("feed insight has no text")
	case len(in.Text) > MaxInsightBytes:
		return in, fmt.Errorf("feed insight text is %d bytes, over %d", len(in.Text), MaxInsightBytes)
	case len(in.EventIDs) > MaxInsightEvents:
		return in, fmt.Errorf("feed insight cites %d events, over %d", len(in.EventIDs), MaxInsightEvents)
	}
	if in.At.IsZero() {
		in.At = time.Now()
	}
	if in.EventIDs == nil {
		in.EventIDs = []int64{}
	}
	ids, err := json.Marshal(in.EventIDs)
	if err != nil {
		return in, err
	}
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return in, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version), 0) + 1 FROM insights WHERE topic = ?`, in.Topic).Scan(&in.Version); err != nil {
		return in, err
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO insights(topic, kind, grp, version, text, event_ids, at, batch_id) VALUES(?,?,?,?,?,?,?,?)`,
		in.Topic, string(in.Kind), in.Group, in.Version, in.Text, string(ids), ms(in.At), in.BatchID)
	if err != nil {
		return in, err
	}
	if in.ID, err = res.LastInsertId(); err != nil {
		return in, err
	}
	return in, tx.Commit()
}

// PruneInsights deletes every insight with at < before.
func (w *InsightWriter) PruneInsights(ctx context.Context, before time.Time) (int, error) {
	res, err := w.db.ExecContext(ctx, `DELETE FROM insights WHERE at < ?`, ms(before))
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

// InsightQuery selects insights; every set field narrows the result.
type InsightQuery struct {
	Topic    string   // exact topic
	Topics   []string // any of
	Kind     domain.FeedInsightKind
	Group    string
	Day      string // "YYYY-MM-DD", daily only
	Text     string // FTS on insights_fts, same term rules as SearchQuery.Text
	Versions bool   // false: only the newest version of each topic
	Limit    int    // default 50, max 200
}

// Insights lists insights matching q, newest At first.
func (r *Reader) Insights(ctx context.Context, q InsightQuery) ([]domain.FeedInsight, error) {
	var conds []string
	var args []any
	if q.Topic != "" {
		conds = append(conds, `topic = ?`)
		args = append(args, q.Topic)
	}
	if len(q.Topics) > 0 {
		conds = append(conds, `topic IN (`+marks(len(q.Topics))+`)`)
		args = append(args, strArgs(q.Topics)...)
	}
	if q.Kind != "" {
		conds = append(conds, `kind = ?`)
		args = append(args, string(q.Kind))
	}
	if q.Group != "" {
		conds = append(conds, `grp = ?`)
		args = append(args, q.Group)
	}
	if q.Day != "" {
		if !dayRe.MatchString(q.Day) {
			return nil, fmt.Errorf("feed insight day %q: want YYYY-MM-DD", q.Day)
		}
		conds = append(conds, `kind = ? AND topic LIKE 'daily:%' AND substr(topic, -10) = ?`)
		args = append(args, string(domain.FeedInsightDaily), q.Day)
	}
	if match := ftsQuery(q.Text); match != "" {
		conds = append(conds, `id IN (SELECT rowid FROM insights_fts WHERE insights_fts MATCH ?)`)
		args = append(args, match)
	}
	if !q.Versions {
		conds = append(conds, `version = (SELECT MAX(version) FROM insights j WHERE j.topic = insights.topic)`)
	}
	where := ""
	if len(conds) > 0 {
		where = ` WHERE ` + strings.Join(conds, ` AND `)
	}
	args = append(args, clampLimit(q.Limit))
	rows, err := r.db.QueryContext(ctx, `SELECT id, topic, kind, grp, version, text, event_ids, at, batch_id FROM insights`+where+` ORDER BY at DESC, id DESC LIMIT ?`, args...) //nolint:gosec // G202: conditions are fixed text with ? placeholders
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []domain.FeedInsight
	for rows.Next() {
		var in domain.FeedInsight
		var kind, ids string
		var at int64
		if err := rows.Scan(&in.ID, &in.Topic, &kind, &in.Group, &in.Version, &in.Text, &ids, &at, &in.BatchID); err != nil {
			return nil, err
		}
		in.Kind = domain.FeedInsightKind(kind)
		in.At = fromMS(at)
		if err := json.Unmarshal([]byte(ids), &in.EventIDs); err != nil {
			return nil, fmt.Errorf("feed insight %d event ids: %w", in.ID, err)
		}
		out = append(out, in)
	}
	return out, rows.Err()
}
