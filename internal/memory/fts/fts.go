// Package fts is a memory engine in one SQLite file: FTS5 chunks ranked by
// BM25 with a recency boost. It needs no LLM and no network.
package fts

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode"

	_ "modernc.org/sqlite" // driver "sqlite"

	"github.com/bouwerp/aiman/internal/memory"
)

const (
	ChunkTokens = 256      // most tokens in one chunk
	Version     = "fts5-1" // Version() answer
	MaxHits     = 100      // most hits of one Recall

	maxCandidates = 1000
	maxQueryTerms = 32
	statusDone    = "completed"
)

// Options configures a Store.
type Options struct {
	// Now is the retain time and the recency clock; nil is time.Now.
	Now func() time.Time
}

// Store is the FTS5 engine. It is safe for concurrent use.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

var _ memory.Engine = (*Store)(nil)

const schema = `
CREATE TABLE IF NOT EXISTS fts_banks(bank TEXT PRIMARY KEY, created_at INTEGER);
CREATE TABLE IF NOT EXISTS fts_ops(op TEXT PRIMARY KEY, bank TEXT, status TEXT, created_at INTEGER);
CREATE VIRTUAL TABLE IF NOT EXISTS fts_chunks USING fts5(
	text, bank UNINDEXED, document UNINDEXED, tags UNINDEXED, id UNINDEXED, created_at UNINDEXED,
	tokenize = 'porter unicode61 remove_diacritics 2');
`

// Open opens the store at path, making the file and its tables.
func Open(path string) (*Store, error) { return OpenWith(path, Options{}) }

// OpenWith is Open with options.
func OpenWith(path string, o Options) (*Store, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("fts: create tables: %w", err)
	}
	now := o.Now
	if now == nil {
		now = time.Now
	}
	return &Store{db: db, now: now}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) Capabilities() memory.Caps { return memory.Caps{} }

func (s *Store) Health(ctx context.Context) error {
	var one int
	return s.db.QueryRowContext(ctx, `SELECT 1`).Scan(&one)
}

func (s *Store) Version(context.Context) (string, error) { return Version, nil }

func (s *Store) Banks(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT bank FROM fts_banks ORDER BY bank`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var b string
		if err := rows.Scan(&b); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Store) CreateBank(ctx context.Context, bank string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR IGNORE INTO fts_banks(bank, created_at) VALUES(?, ?)`,
		bank, s.now().UnixMilli())
	return err
}

type queryer interface {
	QueryRowContext(ctx context.Context, q string, args ...any) *sql.Row
}

func bankExists(ctx context.Context, q queryer, bank string) error {
	var n int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM fts_banks WHERE bank = ?`, bank).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("bank %q: %w", bank, memory.ErrNotFound)
	}
	return nil
}

func encodeTags(tags []string) (string, error) {
	seen := map[string]bool{}
	var out []string
	for _, t := range tags {
		if strings.Contains(t, "|") {
			return "", fmt.Errorf("tag %q holds '|': %w", t, memory.ErrInvalid)
		}
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	if len(out) == 0 {
		return "", nil
	}
	sort.Strings(out)
	return "|" + strings.Join(out, "|") + "|", nil
}

func decodeTags(s string) []string {
	s = strings.Trim(s, "|")
	if s == "" {
		return nil
	}
	return strings.Split(s, "|")
}

func (s *Store) Retain(ctx context.Context, bank, op string, item memory.RetainItem) error {
	tags, err := encodeTags(item.Tags)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := bankExists(ctx, tx, bank); err != nil {
		return err
	}
	var known int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM fts_ops WHERE op = ?`, op).Scan(&known); err != nil {
		return err
	}
	if known > 0 {
		return nil
	}
	doc := item.DocumentID
	if doc != "" && item.UpdateMode != "append" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM fts_chunks WHERE bank = ? AND document = ?`, bank, doc); err != nil {
			return err
		}
	}
	if doc == "" {
		doc = op
	}
	now := s.now().UnixMilli()
	for n, c := range Chunk(item.Content, ChunkTokens) {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO fts_chunks(text, bank, document, tags, id, created_at) VALUES(?,?,?,?,?,?)`,
			c, bank, doc, tags, fmt.Sprintf("%s-%d", op, n), now); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO fts_ops(op, bank, status, created_at) VALUES(?,?,?,?)`,
		op, bank, statusDone, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) Operation(ctx context.Context, bank, op string) (string, error) {
	var st string
	err := s.db.QueryRowContext(ctx, `SELECT status FROM fts_ops WHERE op = ? AND bank = ?`, op, bank).Scan(&st)
	if errors.Is(err, sql.ErrNoRows) {
		return "not_found", nil
	}
	return st, err
}

func (s *Store) Recall(ctx context.Context, bank string, q memory.RecallQuery) ([]memory.Hit, error) {
	if err := bankExists(ctx, s.db, bank); err != nil {
		return nil, err
	}
	switch q.TagsMatch {
	case "", "any", "all", "any_strict", "all_strict", "exact":
	default:
		return nil, fmt.Errorf("tags_match %q: %w", q.TagsMatch, memory.ErrInvalid)
	}
	match := Query(q.Query)
	if match == "" {
		return nil, nil
	}
	if len(q.Types) > 0 {
		ok := false
		for _, t := range q.Types {
			if t == "world" || t == "experience" {
				ok = true
			}
		}
		if !ok {
			return nil, nil
		}
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, text, tags, created_at, bm25(fts_chunks) FROM fts_chunks
		 WHERE fts_chunks MATCH ? AND bank = ? ORDER BY bm25(fts_chunks) LIMIT ?`, match, bank, maxCandidates)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	now := s.now()
	var hits []memory.Hit
	for rows.Next() {
		var id, text, tags string
		var created int64
		var bm float64
		if err := rows.Scan(&id, &text, &tags, &created, &bm); err != nil {
			return nil, err
		}
		have := decodeTags(tags)
		if !tagsMatch(q.TagsMatch, q.Tags, have) {
			continue
		}
		at := time.UnixMilli(created).UTC()
		age := now.Sub(at).Hours() / 24
		if age < 0 {
			age = 0
		}
		hits = append(hits, memory.Hit{
			ID: id, Text: text, Type: "world", Tags: have, MentionedAt: at,
			Score: -bm * (1 + 0.5*math.Pow(2, -age/30)),
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].Score != hits[j].Score {
			return hits[i].Score > hits[j].Score
		}
		return hits[i].ID < hits[j].ID
	})
	if len(hits) > MaxHits {
		hits = hits[:MaxHits]
	}
	if q.MaxTokens > 0 {
		sum := 0
		for i, h := range hits {
			sum += Tokens(h.Text)
			if sum > q.MaxTokens {
				hits = hits[:i]
				break
			}
		}
	}
	return hits, nil
}

func tagsMatch(mode string, want, have []string) bool {
	if len(want) == 0 {
		return true
	}
	set := map[string]bool{}
	for _, t := range have {
		set[t] = true
	}
	wantSet := map[string]bool{}
	nWant, nAny := 0, 0
	for _, t := range want {
		if !wantSet[t] {
			wantSet[t] = true
			nWant++
			if set[t] {
				nAny++
			}
		}
	}
	switch mode {
	case "all":
		return len(have) == 0 || nAny == nWant
	case "all_strict":
		return nAny == nWant
	case "any_strict":
		return nAny > 0
	case "exact":
		return len(set) == nWant && nAny == nWant
	default: // "" and "any"
		return len(have) == 0 || nAny > 0
	}
}

func (s *Store) Forget(ctx context.Context, bank, id string) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM fts_chunks WHERE bank = ? AND id = ?`, bank, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("memory %q: %w", id, memory.ErrNotFound)
	}
	return nil
}

func (s *Store) BankStats(ctx context.Context, bank string) (memory.BankStatus, error) {
	if err := bankExists(ctx, s.db, bank); err != nil {
		return memory.BankStatus{}, err
	}
	bs := memory.BankStatus{ID: bank}
	err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(DISTINCT document), COUNT(*) FROM fts_chunks WHERE bank = ?`, bank).Scan(&bs.Documents, &bs.Facts)
	return bs, err
}

func (s *Store) LLMTokensSince(context.Context, string, time.Time) (int, error) { return 0, nil }

func (s *Store) Reflect(context.Context, string, string, []string) (memory.ReflectResult, error) {
	return memory.ReflectResult{}, memory.ErrUnsupported
}

func (s *Store) PageTree(context.Context, string) ([]memory.Page, error) {
	return nil, memory.ErrUnsupported
}

func (s *Store) ReadPage(context.Context, string, string) (memory.Page, error) {
	return memory.Page{}, memory.ErrUnsupported
}

// Tokens estimates the token count of s: ceil(runes / 4).
func Tokens(s string) int {
	n := 0
	for range s {
		n++
	}
	return (n + 3) / 4
}

// Chunk splits text into chunks of at most maxTokens tokens.
func Chunk(text string, maxTokens int) []string {
	if maxTokens < 1 {
		maxTokens = 1
	}
	var out []string
	cur := ""
	flush := func() {
		if c := strings.TrimSpace(cur); c != "" {
			out = append(out, c)
		}
		cur = ""
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		pieces := []string{line}
		if Tokens(line) > maxTokens {
			pieces = splitLine(line, maxTokens)
		}
		for _, p := range pieces {
			switch {
			case cur == "":
				cur = p
			case Tokens(cur+"\n"+p) <= maxTokens:
				cur += "\n" + p
			default:
				flush()
				cur = p
			}
		}
	}
	flush()
	return out
}

// splitLine cuts an over-long line at whitespace into word groups, and a
// word over the limit into pieces of max*4 runes.
func splitLine(line string, maxTokens int) []string {
	var out []string
	group := ""
	for _, w := range strings.Fields(line) {
		if Tokens(w) > maxTokens {
			if group != "" {
				out = append(out, group)
				group = ""
			}
			r := []rune(w)
			step := maxTokens * 4
			for i := 0; i < len(r); i += step {
				out = append(out, string(r[i:min(i+step, len(r))]))
			}
			continue
		}
		switch {
		case group == "":
			group = w
		case Tokens(group+" "+w) <= maxTokens:
			group += " " + w
		default:
			out = append(out, group)
			group = w
		}
	}
	if group != "" {
		out = append(out, group)
	}
	return out
}

// Query turns free text into a safe FTS5 MATCH expression: the first 32
// distinct lower-case letter and digit runs, quoted, joined with OR.
func Query(q string) string {
	toks := strings.FieldsFunc(strings.ToLower(q), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	seen := map[string]bool{}
	var parts []string
	for _, t := range toks {
		if seen[t] {
			continue
		}
		seen[t] = true
		parts = append(parts, `"`+strings.ReplaceAll(t, `"`, `""`)+`"`)
		if len(parts) == maxQueryTerms {
			break
		}
	}
	return strings.Join(parts, " OR ")
}
