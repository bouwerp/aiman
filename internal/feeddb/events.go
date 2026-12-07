package feeddb

import (
	"context"
	"database/sql"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/domain"
)

const (
	// MaxDocumentBytes caps a stored document; a longer one is cut on a
	// UTF-8 boundary and marked truncated.
	MaxDocumentBytes = 256 << 10
	// DocumentPage is the default and largest page Document returns.
	DocumentPage = 65536

	defaultLimit   = 50
	maxLimit       = 200
	maxSnippet     = 300
	idChunk        = 500
	snippetTokens  = 16
	snippetEllipse = "…"
)

// insertEntities stores an event's entities, normalised and once each, and
// returns them in that form. An entity that does not match its kind's shape
// is left out.
func insertEntities(ctx context.Context, tx *sql.Tx, eventID int64, ents []domain.FeedEntity) ([]domain.FeedEntity, error) {
	if len(ents) == 0 {
		return ents, nil
	}
	out := make([]domain.FeedEntity, 0, len(ents))
	seen := make(map[domain.FeedEntity]bool, len(ents))
	for _, e := range ents {
		n, ok := domain.NormalizeFeedEntity(e)
		if !ok || seen[n] {
			continue
		}
		seen[n] = true
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO entities(event_id, kind, value) VALUES(?,?,?)`,
			eventID, string(n.Kind), n.Value); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, nil
}

func insertDocument(ctx context.Context, tx *sql.Tx, eventID int64, doc *domain.FeedDocument) error {
	if doc == nil {
		return nil
	}
	text, truncated := doc.Text, doc.Truncated
	if len(text) > MaxDocumentBytes {
		text, truncated = cutUTF8(text, MaxDocumentBytes), true
	}
	mime := doc.Mime
	if mime == "" {
		mime = "text/plain"
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO documents(event_id, mime, text, bytes, truncated) VALUES(?,?,?,?,?)`,
		eventID, mime, text, len(text), boolInt(truncated))
	return err
}

// cutUTF8 cuts s to at most n bytes without splitting a rune.
func cutUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// deleteEvents deletes the events matching where, with their entities and
// documents, in one transaction. The FTS rows follow through triggers.
func (w *Writer) deleteEvents(ctx context.Context, where string, args ...any) (int, error) {
	tx, err := w.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	sel := `SELECT id FROM events WHERE ` + where
	for _, q := range []string{
		`DELETE FROM entities WHERE event_id IN (` + sel + `)`,
		`DELETE FROM documents WHERE event_id IN (` + sel + `)`,
	} {
		if _, err := tx.ExecContext(ctx, q, args...); err != nil {
			return 0, err
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM events WHERE `+where, args...) //nolint:gosec // G202: callers pass fixed conditions with ? placeholders
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	return int(n), tx.Commit()
}

// PruneSub deletes events of sub with at < before, with their entities and
// documents.
func (w *Writer) PruneSub(ctx context.Context, sub string, before time.Time) (int, error) {
	return w.deleteEvents(ctx, `sub = ? AND at < ?`, sub, ms(before))
}

// PruneOrphans deletes events whose sub is not in keep, with their entities
// and documents.
func (w *Writer) PruneOrphans(ctx context.Context, keep []string) (int, error) {
	if len(keep) == 0 {
		return w.deleteEvents(ctx, `1 = 1`)
	}
	return w.deleteEvents(ctx, `sub NOT IN (`+marks(len(keep))+`)`, strArgs(keep)...)
}

// Purge is PruneSub with zero before meaning every event of sub.
func (w *Writer) Purge(ctx context.Context, sub string, before time.Time) (int, error) {
	if before.IsZero() {
		return w.deleteEvents(ctx, `sub = ?`, sub)
	}
	return w.PruneSub(ctx, sub, before)
}

func marks(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

func strArgs[S ~string](vs []S) []any {
	out := make([]any, len(vs))
	for i, v := range vs {
		out[i] = string(v)
	}
	return out
}

// fillEntities sets Entities on each event, in the order they were stored.
func (r *Reader) fillEntities(ctx context.Context, evs []domain.FeedEvent) error {
	if len(evs) == 0 {
		return nil
	}
	at := make(map[int64]int, len(evs))
	for i, ev := range evs {
		at[ev.ID] = i
	}
	for start := 0; start < len(evs); start += idChunk {
		end := min(start+idChunk, len(evs))
		args := make([]any, 0, end-start)
		for _, ev := range evs[start:end] {
			args = append(args, ev.ID)
		}
		rows, err := r.db.QueryContext(ctx, `SELECT event_id, kind, value FROM entities WHERE event_id IN (`+marks(len(args))+`) ORDER BY rowid`, args...) //nolint:gosec // G202: only ? placeholders are added
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var e domain.FeedEntity
			var kind string
			if err := rows.Scan(&id, &kind, &e.Value); err != nil {
				_ = rows.Close()
				return err
			}
			e.Kind = domain.FeedEntityKind(kind)
			i := at[id]
			evs[i].Entities = append(evs[i].Entities, e)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

// Event returns one event, sql.ErrNoRows when absent.
func (r *Reader) Event(ctx context.Context, id int64) (domain.FeedEvent, error) {
	evs, err := r.queryEvents(ctx, `SELECT `+eventCols+` FROM events WHERE id = ?`, id)
	if err != nil {
		return domain.FeedEvent{}, err
	}
	if len(evs) == 0 {
		return domain.FeedEvent{}, sql.ErrNoRows
	}
	return evs[0], nil
}

// ByEntity returns up to limit events naming e with an id below beforeID,
// newest first. A beforeID of 0 or less means no upper bound.
func (r *Reader) ByEntity(ctx context.Context, e domain.FeedEntity, beforeID int64, limit int) ([]domain.FeedEvent, error) {
	if n, ok := domain.NormalizeFeedEntity(e); ok {
		e = n
	}
	if beforeID <= 0 {
		beforeID = 1<<63 - 1
	}
	return r.queryEvents(ctx, `SELECT `+eventCols+` FROM events
		WHERE id IN (SELECT event_id FROM entities WHERE kind = ? AND value = ?) AND id < ?
		ORDER BY id DESC LIMIT ?`, string(e.Kind), e.Value, beforeID, clampLimit(limit))
}

func clampLimit(limit int) int {
	switch {
	case limit <= 0:
		return defaultLimit
	case limit > maxLimit:
		return maxLimit
	}
	return limit
}

// Document is one page of an event's document.
type Document struct {
	EventID   int64  `json:"event_id"`
	Mime      string `json:"mime"`
	Bytes     int    `json:"bytes"`
	Truncated bool   `json:"truncated"`
	Offset    int    `json:"offset"`
	Text      string `json:"text"` // cut on a UTF-8 boundary
	EOF       bool   `json:"eof"`
}

// Document returns the page of an event's document starting at offset bytes.
// A limit of 0 or over DocumentPage is DocumentPage. It returns sql.ErrNoRows
// when the event has no document.
func (r *Reader) Document(ctx context.Context, eventID int64, offset, limit int) (Document, error) {
	if limit <= 0 || limit > DocumentPage {
		limit = DocumentPage
	}
	d := Document{EventID: eventID}
	var text string
	var truncated int
	err := r.db.QueryRowContext(ctx, `SELECT mime, text, bytes, truncated FROM documents WHERE event_id = ?`, eventID).
		Scan(&d.Mime, &text, &d.Bytes, &truncated)
	if err != nil {
		return Document{}, err
	}
	d.Truncated = truncated != 0
	offset = max(0, min(offset, len(text)))
	end := min(offset+limit, len(text))
	for end > offset && end < len(text) && !utf8.RuneStart(text[end]) {
		end--
	}
	if end == offset && end < len(text) {
		// A limit smaller than the rune at offset still makes progress.
		_, size := utf8.DecodeRuneInString(text[offset:])
		end = offset + size
	}
	d.Offset, d.Text, d.EOF = offset, text[offset:end], end >= len(text)
	return d, nil
}

// ftsQuery turns operator text into an FTS5 match: each white-space term is
// quoted (a `"` inside doubled), a trailing `*` stays outside the quotes as a
// prefix, and the terms are joined with AND. It returns "" for no terms.
func ftsQuery(text string) string {
	var terms []string
	for _, f := range strings.Fields(text) {
		prefix := strings.HasSuffix(f, "*")
		f = strings.TrimRight(f, "*")
		if f == "" {
			continue
		}
		t := `"` + strings.ReplaceAll(f, `"`, `""`) + `"`
		if prefix {
			t += "*"
		}
		terms = append(terms, t)
	}
	return strings.Join(terms, " AND ")
}

// SearchQuery selects events; every set field narrows the result.
type SearchQuery struct {
	Text     string // terms, see ftsQuery
	Kinds    []domain.FeedSource
	Subs     []string
	Accounts []string
	Entity   *domain.FeedEntity
	Since    time.Time // inclusive
	Until    time.Time // exclusive
	BeforeID int64     // 0 is newest
	Limit    int       // default 50, max 200
}

// SearchHit is one matching event.
type SearchHit struct {
	Event   domain.FeedEvent `json:"event"`
	Snippet string           `json:"snippet,omitempty"` // FTS snippet, at most 300 bytes, "[" and "]" around matches
}

// Search lists events matching q, newest first. more is true when another
// page follows.
func (r *Reader) Search(ctx context.Context, q SearchQuery) (hits []SearchHit, more bool, err error) {
	var conds []string
	var args []any
	match := ftsQuery(q.Text)
	if match != "" {
		conds = append(conds, `(id IN (SELECT rowid FROM events_fts WHERE events_fts MATCH ?)
			OR id IN (SELECT rowid FROM documents_fts WHERE documents_fts MATCH ?))`)
		args = append(args, match, match)
	}
	if len(q.Kinds) > 0 {
		conds = append(conds, `source IN (`+marks(len(q.Kinds))+`)`)
		args = append(args, strArgs(q.Kinds)...)
	}
	if len(q.Subs) > 0 {
		conds = append(conds, `sub IN (`+marks(len(q.Subs))+`)`)
		args = append(args, strArgs(q.Subs)...)
	}
	if len(q.Accounts) > 0 {
		conds = append(conds, `account IN (`+marks(len(q.Accounts))+`)`)
		args = append(args, strArgs(q.Accounts)...)
	}
	if q.Entity != nil {
		e := *q.Entity
		if n, ok := domain.NormalizeFeedEntity(e); ok {
			e = n
		}
		conds = append(conds, `id IN (SELECT event_id FROM entities WHERE kind = ? AND value = ?)`)
		args = append(args, string(e.Kind), e.Value)
	}
	if !q.Since.IsZero() {
		conds = append(conds, `at >= ?`)
		args = append(args, ms(q.Since))
	}
	if !q.Until.IsZero() {
		conds = append(conds, `at < ?`)
		args = append(args, ms(q.Until))
	}
	if q.BeforeID > 0 {
		conds = append(conds, `id < ?`)
		args = append(args, q.BeforeID)
	}
	where := ""
	if len(conds) > 0 {
		where = ` WHERE ` + strings.Join(conds, ` AND `)
	}
	limit := clampLimit(q.Limit)
	args = append(args, limit+1)
	evs, err := r.queryEvents(ctx, `SELECT `+eventCols+` FROM events`+where+` ORDER BY id DESC LIMIT ?`, args...) //nolint:gosec // G202: conditions are fixed text with ? placeholders
	if err != nil {
		return nil, false, err
	}
	if len(evs) > limit {
		evs, more = evs[:limit], true
	}
	hits = make([]SearchHit, len(evs))
	for i, ev := range evs {
		hits[i].Event = ev
		if match != "" {
			if hits[i].Snippet, err = r.snippet(ctx, match, ev.ID); err != nil {
				return nil, false, err
			}
		}
	}
	return hits, more, nil
}

// snippet is the event's FTS snippet for match, else its document's.
func (r *Reader) snippet(ctx context.Context, match string, id int64) (string, error) {
	for _, q := range []string{
		`SELECT snippet(events_fts, -1, '[', ']', ?, ?) FROM events_fts WHERE events_fts MATCH ? AND rowid = ?`,
		`SELECT snippet(documents_fts, -1, '[', ']', ?, ?) FROM documents_fts WHERE documents_fts MATCH ? AND rowid = ?`,
	} {
		var s string
		err := r.db.QueryRowContext(ctx, q, snippetEllipse, snippetTokens, match, id).Scan(&s)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return "", err
		}
		return cutUTF8(strings.Join(strings.Fields(s), " "), maxSnippet), nil
	}
	return "", nil
}

// SubCount is one subscription's events since a time.
type SubCount struct {
	Events int
	Last   time.Time
}

// Counts returns, per subscription, the events at or after since and the
// newest one's time.
func (r *Reader) Counts(ctx context.Context, since time.Time) (map[string]SubCount, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT sub, COUNT(*), MAX(at) FROM events WHERE at >= ? GROUP BY sub`, ms(since))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]SubCount{}
	for rows.Next() {
		var sub string
		var n int
		var last int64
		if err := rows.Scan(&sub, &n, &last); err != nil {
			return nil, err
		}
		out[sub] = SubCount{Events: n, Last: fromMS(last)}
	}
	return out, rows.Err()
}
