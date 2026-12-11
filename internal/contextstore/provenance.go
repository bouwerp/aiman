package contextstore

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

var (
	ErrNotFound         = errors.New("context note not found")
	ErrAmbiguous        = errors.New("context note id prefix matches more than one note")
	ErrInvalidNote      = errors.New("invalid context note")
	ErrSupersedeRefused = errors.New("supersede refused")
	ErrHotFull          = errors.New("hot tier is full")
	ErrTainted          = errors.New("note taint caps it below hot")
	ErrForgotten        = errors.New("context note forgotten")
)

// minPrefix is the shortest id prefix Note and the other id lookups accept.
const minPrefix = 8

// Note is one note with its provenance, tier and anchor rows.
type Note struct {
	Entry  domain.ContextEntry
	Prov   domain.NoteProvenance
	Tier   domain.NoteTierState
	Anchor AnchorState
}

// Anchor states written by the janitor's anchor check.
const (
	AnchorOK       = "ok"
	AnchorStale    = "stale"
	AnchorUnmerged = "unmerged"
)

// AnchorState is the last anchor check of a note.
type AnchorState struct {
	State     string    `json:"state"`
	Changed   bool      `json:"changed"`
	CheckedAt time.Time `json:"checked_at"`
}

// PutRequest is one note write. Serve fills Prov from the caller; Put sets
// its ID, Hash, State and Created.
type PutRequest struct {
	Entry      domain.ContextEntry
	Prov       domain.NoteProvenance
	Tier       domain.NoteTier // "" is StartTier
	Redactions int
}

// PutResult is what a put stored, or the note a dedup put matched.
type PutResult struct {
	Entry      domain.ContextEntry
	Prov       domain.NoteProvenance
	Tier       domain.NoteTier
	Dedup      bool
	Superseded string
	Similar    []string
	Redactions int
}

// NotesOptions opens a note store.
type NotesOptions struct {
	Root       string
	DB, Reader *sql.DB
	Now        func() time.Time // nil is time.Now
	Tiers      TierConfig       // a zero field takes its default
}

// Notes is the note store: files under Root for content, sqlite for
// provenance, tiers, uses and anchors. sqlite is the authority on everything
// but content. One process writes it; mu orders that process's writes.
type Notes struct {
	files *Files
	ix    *Index
	db    *sql.DB
	rd    *sql.DB
	clock func() time.Time
	cfg   TierConfig
	mu    sync.Mutex
}

// OpenNotes opens the store, creating its tables, and runs the one-time
// upgrade of notes written before provenance existed (spec 5.10).
func OpenNotes(ctx context.Context, o NotesOptions) (*Notes, error) {
	if o.DB == nil {
		return nil, errors.New("opening notes: no database")
	}
	rd := o.Reader
	if rd == nil {
		rd = o.DB
	}
	ix, err := OpenIndex(o.DB, rd)
	if err != nil {
		return nil, err
	}
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS context_provenance(
			id TEXT PRIMARY KEY,
			hash TEXT NOT NULL DEFAULT '',
			session TEXT NOT NULL DEFAULT '',
			vendor TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			repo TEXT NOT NULL DEFAULT '',
			sha TEXT NOT NULL DEFAULT '',
			group_name TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT '',
			taint TEXT NOT NULL DEFAULT 'clean',
			taint_reasons TEXT NOT NULL DEFAULT '[]',
			state TEXT NOT NULL DEFAULT 'active',
			created INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE TABLE IF NOT EXISTS context_tiers(
			id TEXT PRIMARY KEY,
			bank TEXT NOT NULL,
			tier TEXT NOT NULL,
			ttl_until INTEGER NOT NULL DEFAULT 0,
			uses INTEGER NOT NULL DEFAULT 0,
			last_used_at INTEGER NOT NULL DEFAULT 0,
			pinned INTEGER NOT NULL DEFAULT 0,
			moved_at INTEGER NOT NULL DEFAULT 0,
			moved_seq INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE INDEX IF NOT EXISTS context_tiers_bank ON context_tiers(bank, tier);`,
		`CREATE TABLE IF NOT EXISTS context_uses(
			seq INTEGER PRIMARY KEY AUTOINCREMENT,
			id TEXT NOT NULL,
			at INTEGER NOT NULL,
			kind TEXT NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS context_uses_id ON context_uses(id, at);`,
		`CREATE TABLE IF NOT EXISTS context_anchors(
			id TEXT PRIMARY KEY,
			state TEXT NOT NULL,
			changed INTEGER NOT NULL DEFAULT 0,
			checked_at INTEGER NOT NULL DEFAULT 0
		);`,
	} {
		if _, err := o.DB.ExecContext(ctx, stmt); err != nil {
			return nil, fmt.Errorf("opening notes: %w", err)
		}
	}
	files := NewFiles(o.Root)
	files.AttachIndex(ix)
	clock := o.Now
	if clock == nil {
		clock = time.Now
	}
	n := &Notes{files: files, ix: ix, db: o.DB, rd: rd, clock: clock, cfg: o.Tiers.withDefaults()}
	if err := n.upgrade(ctx); err != nil {
		return nil, fmt.Errorf("upgrading notes: %w", err)
	}
	return n, nil
}

// Files is the file store under the notes; its index is the notes' index.
func (n *Notes) Files() *Files { return n.files }

// Config is the tier configuration with defaults filled in.
func (n *Notes) Config() TierConfig { return n.cfg }

// now is the store clock cut to whole seconds, the precision sqlite keeps.
func (n *Notes) now() time.Time { return n.clock().UTC().Truncate(time.Second) }

// NoteHash is the hex sha256 of the folded title, a newline and the folded
// body. Folding lower-cases and joins the fields with one space.
func NoteHash(title, body string) string {
	sum := sha256.Sum256([]byte(fold(title) + "\n" + fold(body)))
	return hex.EncodeToString(sum[:])
}

func fold(s string) string { return strings.Join(strings.Fields(strings.ToLower(s)), " ") }

// BankOf is the bank of namespace ns and key: repo:<owner__name> (lower
// case), group:<key> or host.
func BankOf(ns, key string) string {
	switch strings.ToLower(strings.TrimSpace(ns)) {
	case domain.ContextNSRepo:
		return "repo:" + strings.ToLower(SafeKey(key))
	case domain.ContextNSGroup:
		return "group:" + SafeKey(key)
	default:
		return "host"
	}
}

// RepoBank is the bank of repository slug owner/name.
func RepoBank(slug string) string { return BankOf(domain.ContextNSRepo, slug) }

// BankLabel names a bank for people: owner/app, group g1, host.
func BankLabel(bank string) string {
	if rest, ok := strings.CutPrefix(bank, "repo:"); ok {
		return strings.ReplaceAll(rest, "__", "/")
	}
	if rest, ok := strings.CutPrefix(bank, "group:"); ok {
		return "group " + rest
	}
	return bank
}

// NewNonce is 6 lower-case hex characters for an UNTRUSTED DATA fence.
func NewNonce() string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%06x", time.Now().UnixNano()&0xffffff)
	}
	return hex.EncodeToString(b[:])
}

var symbolRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*$`)

// cleanPaths applies spec 3.1: at most MaxNotePaths repository-relative
// paths, duplicates removed in order.
func cleanPaths(in []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, p := range in {
		p = strings.TrimSpace(p)
		if p == "" || strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\n\r") {
			return nil, fmt.Errorf("%w: path %q", ErrInvalidNote, p)
		}
		for _, el := range strings.Split(p, "/") {
			if el == ".." {
				return nil, fmt.Errorf("%w: path %q", ErrInvalidNote, p)
			}
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	if len(out) > domain.MaxNotePaths {
		return nil, fmt.Errorf("%w: more than %d paths", ErrInvalidNote, domain.MaxNotePaths)
	}
	return out, nil
}

func cleanSymbols(in []string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, s := range in {
		s = strings.TrimSpace(s)
		if !symbolRe.MatchString(s) {
			return nil, fmt.Errorf("%w: symbol %q", ErrInvalidNote, s)
		}
		if seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	if len(out) > domain.MaxNoteSymbols {
		return nil, fmt.Errorf("%w: more than %d symbols", ErrInvalidNote, domain.MaxNoteSymbols)
	}
	return out, nil
}

func cleanReasons(in []string) []string {
	set := map[string]bool{}
	for _, r := range in {
		if r = strings.TrimSpace(r); r != "" {
			set[r] = true
		}
	}
	out := make([]string, 0, len(set))
	for r := range set {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}

func authorOf(src domain.NoteSource) domain.ContextAuthor {
	switch src {
	case domain.NoteSourceAgent:
		return domain.ContextAuthorAgent
	case domain.NoteSourceOperator, domain.NoteSourceDevice:
		return domain.ContextAuthorHuman
	default:
		return domain.ContextAuthorUnknown
	}
}

// Put stores a note (spec 3, 8). A put with no id whose hash equals an active
// or stale note of the same bank stores nothing and counts a dedup use. A put
// with an id that exists replaces content and provenance and keeps the tier.
func (n *Notes) Put(ctx context.Context, r PutRequest) (PutResult, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now()
	e := r.Entry
	givenID := strings.TrimSpace(e.ID) != ""
	var err error
	if e.Paths, err = cleanPaths(e.Paths); err != nil {
		return PutResult{}, err
	}
	if e.Symbols, err = cleanSymbols(e.Symbols); err != nil {
		return PutResult{}, err
	}
	e.Issue = strings.TrimSpace(e.Issue)
	if strings.TrimSpace(e.Title) == "" {
		return PutResult{}, fmt.Errorf("%w: title is required", ErrInvalidNote)
	}
	switch r.Tier {
	case "", domain.NoteTierHot, domain.NoteTierWarm, domain.NoteTierCold, domain.NoteTierArchive:
	default:
		return PutResult{}, fmt.Errorf("%w: tier %q", ErrInvalidNote, r.Tier)
	}
	prov := r.Prov
	if prov.Source == "" {
		prov.Source = domain.NoteSourceUnknown
	}
	prov.Taint = domain.MaxTaint(prov.Taint, "")
	prov.TaintReasons = cleanReasons(prov.TaintReasons)
	if e.Author == "" {
		e.Author = authorOf(prov.Source)
	}
	if e.Source == "" {
		e.Source = string(prov.Source)
	}
	if prov.Session != "" {
		e.SessionID = prov.Session
	}
	if e.CreatedAt.IsZero() {
		e.CreatedAt = now
	}
	if e, err = normalize(e); err != nil {
		return PutResult{}, fmt.Errorf("%w: %v", ErrInvalidNote, err)
	}
	bank := BankOf(e.Namespace, e.Key)
	hash := NoteHash(e.Title, e.Body)

	if !givenID {
		dup, err := n.rows(ctx, n.rd, `WHERE t.bank = ? AND p.hash = ? AND p.state IN ('active','stale') ORDER BY ci.created, ci.id LIMIT 1`, bank, hash)
		if err != nil {
			return PutResult{}, err
		}
		if len(dup) == 1 {
			tier, err := n.useOne(ctx, dup[0].Entry.ID, UseDedup, now)
			if err != nil {
				return PutResult{}, err
			}
			old, err := n.note(ctx, dup[0].Entry.ID)
			if err != nil {
				return PutResult{}, err
			}
			return PutResult{Entry: old.Entry, Prov: old.Prov, Tier: tier, Dedup: true, Redactions: r.Redactions}, nil
		}
	}

	var target *noteRow
	if e.Supersedes != "" {
		id, err := n.resolve(ctx, n.rd, e.Supersedes)
		if err != nil {
			return PutResult{}, err
		}
		t, err := n.row(ctx, n.rd, id)
		if err != nil {
			return PutResult{}, err
		}
		if !mayReplace(prov, t.Prov) {
			return PutResult{}, ErrSupersedeRefused
		}
		target = &t
		e.Supersedes = id
	}

	var existing *noteRow
	if givenID {
		if old, err := n.row(ctx, n.rd, e.ID); err == nil {
			existing = &old
		} else if !errors.Is(err, ErrNotFound) {
			return PutResult{}, err
		}
	}

	similar, err := n.similar(ctx, bank, e.Title, e.ID)
	if err != nil {
		return PutResult{}, err
	}

	ceiling := TierCap(e.Type, prov.Taint)
	tier := r.Tier
	if tier == "" {
		tier = StartTier(prov.Source, e.Type, prov.Taint)
	}
	if target != nil && target.Tier.Tier != domain.NoteTierArchive {
		tier = target.Tier.Tier
	}
	tier = minTier(tier, ceiling)

	stored, p, mtime, _, err := n.files.writeFile(e, string(prov.Taint))
	if err != nil {
		return PutResult{}, err
	}
	if err := n.ix.Upsert(ctx, stored, p, mtime); err != nil {
		return PutResult{}, fmt.Errorf("indexing note: %w", err)
	}

	prov.ID, prov.Hash, prov.State, prov.Created = stored.ID, hash, domain.NoteStateActive, now
	if existing != nil && !existing.Prov.Created.IsZero() {
		prov.Created = existing.Prov.Created
	}
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return PutResult{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if err := writeProv(ctx, tx, prov); err != nil {
		return PutResult{}, err
	}
	if existing != nil {
		tier = minTier(existing.Tier.Tier, ceiling)
		if tier != existing.Tier.Tier {
			if err := n.move(ctx, tx, stored.ID, tier, now); err != nil {
				return PutResult{}, err
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE context_tiers SET bank = ? WHERE id = ?`, bank, stored.ID); err != nil {
			return PutResult{}, err
		}
	} else if err := n.insertTier(ctx, tx, stored.ID, bank, tier, now); err != nil {
		return PutResult{}, err
	}
	if target != nil {
		if err := setState(ctx, tx, target.Entry.ID, domain.NoteStateSuperseded); err != nil {
			return PutResult{}, err
		}
		if err := n.move(ctx, tx, target.Entry.ID, domain.NoteTierArchive, now); err != nil {
			return PutResult{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return PutResult{}, err
	}
	res := PutResult{Entry: stored, Prov: prov, Tier: tier, Similar: similar, Redactions: r.Redactions}
	if target != nil {
		res.Superseded = target.Entry.ID
	}
	return res, nil
}

// mayReplace is spec 8's supersede rule for writer w over note old.
func mayReplace(w, old domain.NoteProvenance) bool {
	if w.Source == domain.NoteSourceOperator {
		return true
	}
	writerWeaker := w.Taint != domain.NoteTaintClean || w.Source != old.Source
	oldTrusted := old.Taint == domain.NoteTaintClean || old.Source == domain.NoteSourceOperator
	return !writerWeaker || !oldTrusted
}

// similar lists active notes of bank whose folded title equals title.
func (n *Notes) similar(ctx context.Context, bank, title, self string) ([]string, error) {
	rows, err := n.rd.QueryContext(ctx, `SELECT ci.id, ci.title FROM context_index ci
		JOIN context_provenance p ON p.id = ci.id JOIN context_tiers t ON t.id = ci.id
		WHERE t.bank = ? AND p.state = 'active' AND ci.id <> ?`, bank, self)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	want := fold(title)
	var out []string
	for rows.Next() {
		var id, t string
		if err := rows.Scan(&id, &t); err != nil {
			return nil, err
		}
		if fold(t) == want {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out, rows.Err()
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func writeProv(ctx context.Context, x execer, p domain.NoteProvenance) error {
	reasons, err := json.Marshal(cleanReasons(p.TaintReasons))
	if err != nil {
		return err
	}
	_, err = x.ExecContext(ctx, `INSERT INTO context_provenance(id, hash, session, vendor, model, repo, sha, group_name, source, taint, taint_reasons, state, created)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET hash=excluded.hash, session=excluded.session, vendor=excluded.vendor,
		  model=excluded.model, repo=excluded.repo, sha=excluded.sha, group_name=excluded.group_name,
		  source=excluded.source, taint=excluded.taint, taint_reasons=excluded.taint_reasons,
		  state=excluded.state, created=excluded.created`,
		p.ID, p.Hash, p.Session, p.Vendor, p.Model, p.Repo, p.SHA, p.Group, string(p.Source),
		string(domain.MaxTaint(p.Taint, "")), string(reasons), string(p.State), unix(p.Created))
	return err
}

func setState(ctx context.Context, x execer, id string, st domain.NoteState) error {
	_, err := x.ExecContext(ctx, `UPDATE context_provenance SET state = ? WHERE id = ?`, string(st), id)
	return err
}

// maxSeq is the newest use row's sequence number, 0 with none.
func maxSeq(ctx context.Context, x interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}) (int64, error) {
	var seq sql.NullInt64
	err := x.QueryRowContext(ctx, `SELECT max(seq) FROM context_uses`).Scan(&seq)
	return seq.Int64, err
}

func (n *Notes) insertTier(ctx context.Context, tx *sql.Tx, id, bank string, tier domain.NoteTier, now time.Time) error {
	seq, err := maxSeq(ctx, tx)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO context_tiers(id, bank, tier, ttl_until, uses, last_used_at, pinned, moved_at, moved_seq)
		VALUES(?,?,?,?,0,0,0,?,?)
		ON CONFLICT(id) DO UPDATE SET bank=excluded.bank, tier=excluded.tier, ttl_until=excluded.ttl_until,
		  moved_at=excluded.moved_at, moved_seq=excluded.moved_seq`,
		id, bank, string(tier), unix(n.ttlUntil(tier, now)), unix(now), seq)
	return err
}

// move sets a note's tier, its TTL from now and the start of its use window.
func (n *Notes) move(ctx context.Context, tx *sql.Tx, id string, tier domain.NoteTier, now time.Time) error {
	seq, err := maxSeq(ctx, tx)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE context_tiers SET tier = ?, ttl_until = ?, moved_at = ?, moved_seq = ? WHERE id = ?`,
		string(tier), unix(n.ttlUntil(tier, now)), unix(now), seq, id)
	return err
}

func unix(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.Unix()
}

func fromUnix(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.Unix(v, 0).UTC()
}

// noteRow is a Note built from sqlite alone, plus its use window start.
type noteRow struct {
	Note
	movedSeq int64
}

const noteSelect = `SELECT ci.id, ci.ns, ci.key, ci.type, ci.created, ci.valid_until, ci.title, ci.abstract,
	ci.body, ci.paths, ci.symbols, ci.issue, ci.supersedes, ci.session,
	p.hash, p.session, p.vendor, p.model, p.repo, p.sha, p.group_name, p.source, p.taint, p.taint_reasons, p.state, p.created,
	t.bank, t.tier, t.ttl_until, t.uses, t.last_used_at, t.pinned, t.moved_at, t.moved_seq,
	COALESCE(a.state, ''), COALESCE(a.changed, 0), COALESCE(a.checked_at, 0)
	FROM context_index ci
	JOIN context_provenance p ON p.id = ci.id
	JOIN context_tiers t ON t.id = ci.id
	LEFT JOIN context_anchors a ON a.id = ci.id `

// rows loads notes; tail is a WHERE / ORDER clause over aliases ci, p, t, a.
func (n *Notes) rows(ctx context.Context, q querier, tail string, args ...any) ([]noteRow, error) {
	rs, err := q.QueryContext(ctx, noteSelect+tail, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rs.Close() }()
	var out []noteRow
	for rs.Next() {
		var r noteRow
		var typ, paths, symbols, reasons, source, taint, state, tier string
		var supersedes, session sql.NullString
		var created, validUntil, pCreated, ttl, lastUsed, movedAt, checked int64
		var pinned, changed int
		e := &r.Entry
		if err := rs.Scan(&e.ID, &e.Namespace, &e.Key, &typ, &created, &validUntil, &e.Title, &e.Abstract,
			&e.Body, &paths, &symbols, &e.Issue, &supersedes, &session,
			&r.Prov.Hash, &r.Prov.Session, &r.Prov.Vendor, &r.Prov.Model, &r.Prov.Repo, &r.Prov.SHA, &r.Prov.Group,
			&source, &taint, &reasons, &state, &pCreated,
			&r.Tier.Bank, &tier, &ttl, &r.Tier.Uses, &lastUsed, &pinned, &movedAt, &r.movedSeq,
			&r.Anchor.State, &changed, &checked); err != nil {
			return nil, err
		}
		e.Type = domain.ContextType(typ)
		if e.Type == "" {
			e.Type = domain.ContextTypeFact
		}
		e.CreatedAt, e.ValidUntil = fromUnix(created), fromUnix(validUntil)
		e.Paths, e.Symbols = splitList(paths), splitList(symbols)
		e.Supersedes, e.SessionID = supersedes.String, session.String
		r.Prov.ID = e.ID
		r.Prov.Source = domain.NoteSource(source)
		r.Prov.Taint = domain.NoteTaint(taint)
		if err := json.Unmarshal([]byte(reasons), &r.Prov.TaintReasons); err != nil || len(r.Prov.TaintReasons) == 0 {
			r.Prov.TaintReasons = nil
		}
		r.Prov.State = domain.NoteState(state)
		r.Prov.Created = fromUnix(pCreated)
		r.Tier.ID = e.ID
		r.Tier.Tier = domain.NoteTier(tier)
		r.Tier.TTLUntil, r.Tier.LastUsed, r.Tier.MovedAt = fromUnix(ttl), fromUnix(lastUsed), fromUnix(movedAt)
		r.Tier.Pinned = pinned != 0
		r.Anchor.Changed = changed != 0
		r.Anchor.CheckedAt = fromUnix(checked)
		out = append(out, r)
	}
	return out, rs.Err()
}

func (n *Notes) row(ctx context.Context, q querier, id string) (noteRow, error) {
	list, err := n.rows(ctx, q, `WHERE ci.id = ?`, id)
	if err != nil {
		return noteRow{}, err
	}
	if len(list) == 0 {
		return noteRow{}, ErrNotFound
	}
	return list[0], nil
}

// resolve turns a full id or a unique prefix of 8 or more characters into
// a full id.
func (n *Notes) resolve(ctx context.Context, q querier, id string) (string, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return "", ErrNotFound
	}
	find := func(where string, args ...any) ([]string, error) {
		rs, err := q.QueryContext(ctx, `SELECT ci.id FROM context_index ci
			JOIN context_provenance p ON p.id = ci.id JOIN context_tiers t ON t.id = ci.id `+where+` LIMIT 2`, args...)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rs.Close() }()
		var out []string
		for rs.Next() {
			var s string
			if err := rs.Scan(&s); err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, rs.Err()
	}
	ids, err := find(`WHERE ci.id = ?`, id)
	if err != nil {
		return "", err
	}
	if len(ids) == 0 && len(id) >= minPrefix {
		if ids, err = find(`WHERE substr(ci.id, 1, ?) = ?`, len(id), id); err != nil {
			return "", err
		}
	}
	switch len(ids) {
	case 0:
		return "", ErrNotFound
	case 1:
		return ids[0], nil
	default:
		return "", ErrAmbiguous
	}
}

// Note returns one note by full id or unique prefix. A forgotten note is
// ErrForgotten.
func (n *Notes) Note(ctx context.Context, id string) (Note, error) {
	full, err := n.resolve(ctx, n.rd, id)
	if err != nil {
		return Note{}, err
	}
	note, err := n.note(ctx, full)
	if err != nil {
		return Note{}, err
	}
	if note.Prov.State == domain.NoteStateForgotten {
		return Note{}, ErrForgotten
	}
	return note, nil
}

// note loads a note by full id with its entry read from the file.
func (n *Notes) note(ctx context.Context, id string) (Note, error) {
	r, err := n.row(ctx, n.rd, id)
	if err != nil {
		return Note{}, err
	}
	if e, err := n.files.Get(ctx, id); err == nil {
		r.Entry = *e
	}
	return r.Note, nil
}

// Forget marks one note forgotten and archives it.
func (n *Notes) Forget(ctx context.Context, id string) ([]string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	full, err := n.resolve(ctx, n.rd, id)
	if err != nil {
		return nil, err
	}
	if err := n.forget(ctx, []string{full}); err != nil {
		return nil, err
	}
	return []string{full}, nil
}

// ForgetSession forgets every note the session wrote that is not forgotten.
func (n *Notes) ForgetSession(ctx context.Context, session string) ([]string, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if strings.TrimSpace(session) == "" {
		return nil, fmt.Errorf("%w: session is required", ErrInvalidNote)
	}
	list, err := n.rows(ctx, n.rd, `WHERE p.session = ? AND p.state <> 'forgotten' ORDER BY ci.id`, session)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(list))
	for _, r := range list {
		ids = append(ids, r.Entry.ID)
	}
	if err := n.forget(ctx, ids); err != nil {
		return nil, err
	}
	return ids, nil
}

func (n *Notes) forget(ctx context.Context, ids []string) error {
	now := n.now()
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, id := range ids {
		if err := setState(ctx, tx, id, domain.NoteStateForgotten); err != nil {
			return err
		}
		if err := n.move(ctx, tx, id, domain.NoteTierArchive, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE context_tiers SET pinned = 0 WHERE id = ?`, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Verify marks a stale note active again and stamps sha when given. The tier
// stays as it is.
func (n *Notes) Verify(ctx context.Context, id, sha string) (Note, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	full, err := n.resolve(ctx, n.rd, id)
	if err != nil {
		return Note{}, err
	}
	r, err := n.row(ctx, n.rd, full)
	if err != nil {
		return Note{}, err
	}
	if r.Prov.State == domain.NoteStateForgotten {
		return Note{}, ErrForgotten
	}
	if r.Prov.State == domain.NoteStateStale {
		if err := setState(ctx, n.db, full, domain.NoteStateActive); err != nil {
			return Note{}, err
		}
	}
	if sha = strings.TrimSpace(sha); sha != "" {
		if _, err := n.db.ExecContext(ctx, `UPDATE context_provenance SET sha = ? WHERE id = ?`, sha, full); err != nil {
			return Note{}, err
		}
	}
	return n.note(ctx, full)
}

// SetAnchor stores an anchor check. Stale makes an active note stale and
// drops it to cold (the pin flag stays); ok makes a stale note active and
// keeps its tier; unmerged changes only the anchor row.
func (n *Notes) SetAnchor(ctx context.Context, id string, a AnchorState) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch a.State {
	case AnchorOK, AnchorStale, AnchorUnmerged:
	default:
		return fmt.Errorf("%w: anchor state %q", ErrInvalidNote, a.State)
	}
	full, err := n.resolve(ctx, n.rd, id)
	if err != nil {
		return err
	}
	r, err := n.row(ctx, n.rd, full)
	if err != nil {
		return err
	}
	now := n.now()
	if a.CheckedAt.IsZero() {
		a.CheckedAt = now
	}
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	changed := 0
	if a.Changed {
		changed = 1
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO context_anchors(id, state, changed, checked_at) VALUES(?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET state=excluded.state, changed=excluded.changed, checked_at=excluded.checked_at`,
		full, a.State, changed, unix(a.CheckedAt)); err != nil {
		return err
	}
	switch {
	case a.State == AnchorStale && (r.Prov.State == domain.NoteStateActive || r.Prov.State == domain.NoteStateStale):
		if err := setState(ctx, tx, full, domain.NoteStateStale); err != nil {
			return err
		}
		if tierRank(r.Tier.Tier) > tierRank(domain.NoteTierCold) {
			if err := n.move(ctx, tx, full, domain.NoteTierCold, now); err != nil {
				return err
			}
		}
	case a.State == AnchorOK && r.Prov.State == domain.NoteStateStale:
		if err := setState(ctx, tx, full, domain.NoteStateActive); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Anchored lists active and stale notes that name paths or symbols: the
// notes the anchor check reads.
func (n *Notes) Anchored(ctx context.Context) ([]Note, error) {
	list, err := n.rows(ctx, n.rd, `WHERE (ci.paths <> '' OR ci.symbols <> '') AND p.state IN ('active','stale') ORDER BY ci.id`)
	if err != nil {
		return nil, err
	}
	out := make([]Note, 0, len(list))
	for _, r := range list {
		out = append(out, r.Note)
	}
	return out, nil
}

// Reindex reads note files newer than the high-water mark (spec 17.3). It
// never trusts frontmatter: a file with no provenance row, or whose hash
// differs from its row, becomes source unknown, taint strong, tier cold.
func (n *Notes) Reindex(ctx context.Context) (updated, removed int, err error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	now := n.now()
	changed := func(e domain.ContextEntry) error { return n.reconcile(ctx, e, now) }
	gone := func(id string) error {
		for _, stmt := range []string{
			`DELETE FROM context_provenance WHERE id = ?`, `DELETE FROM context_tiers WHERE id = ?`,
			`DELETE FROM context_anchors WHERE id = ?`, `DELETE FROM context_uses WHERE id = ?`,
		} {
			if _, err := n.db.ExecContext(ctx, stmt, id); err != nil {
				return err
			}
		}
		return nil
	}
	return n.files.reindex(ctx, changed, gone)
}

// reconcile checks one re-read file against its provenance and tier rows.
func (n *Notes) reconcile(ctx context.Context, e domain.ContextEntry, now time.Time) error {
	bank := BankOf(e.Namespace, e.Key)
	hash := NoteHash(e.Title, e.Body)
	var provHash string
	var source, taint string
	err := n.db.QueryRowContext(ctx, `SELECT hash, source, taint FROM context_provenance WHERE id = ?`, e.ID).Scan(&provHash, &source, &taint)
	noProv := errors.Is(err, sql.ErrNoRows)
	if err != nil && !noProv {
		return err
	}
	var tier domain.NoteTier
	var hasTier bool
	var rawTier string
	switch terr := n.db.QueryRowContext(ctx, `SELECT tier FROM context_tiers WHERE id = ?`, e.ID).Scan(&rawTier); {
	case terr == nil:
		hasTier, tier = true, domain.NoteTier(rawTier)
	case !errors.Is(terr, sql.ErrNoRows):
		return terr
	}
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	distrust := func(reason string) error {
		created := e.CreatedAt
		if created.IsZero() {
			created = now
		}
		if noProv {
			if err := writeProv(ctx, tx, domain.NoteProvenance{ID: e.ID, Hash: hash, Source: domain.NoteSourceUnknown,
				Taint: domain.NoteTaintStrong, TaintReasons: []string{reason}, State: domain.NoteStateActive, Created: created}); err != nil {
				return err
			}
		} else if _, err := tx.ExecContext(ctx, `UPDATE context_provenance SET hash = ?, source = ?, taint = ?, taint_reasons = ? WHERE id = ?`,
			hash, string(domain.NoteSourceUnknown), string(domain.NoteTaintStrong), `["`+reason+`"]`, e.ID); err != nil {
			return err
		}
		if !hasTier {
			return n.insertTier(ctx, tx, e.ID, bank, domain.NoteTierCold, now)
		}
		if tierRank(tier) > tierRank(domain.NoteTierCold) {
			return n.move(ctx, tx, e.ID, domain.NoteTierCold, now)
		}
		return nil
	}
	switch {
	case noProv:
		if err := distrust("no_provenance"); err != nil {
			return err
		}
	case provHash != hash:
		if err := distrust("hash_mismatch"); err != nil {
			return err
		}
	case !hasTier:
		start := StartTier(domain.NoteSource(source), e.Type, domain.NoteTaint(taint))
		if err := n.insertTier(ctx, tx, e.ID, bank, start, now); err != nil {
			return err
		}
	default:
		if _, err := tx.ExecContext(ctx, `UPDATE context_tiers SET bank = ? WHERE id = ?`, bank, e.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// upgrade gives every note file a provenance and a tier row once (spec 5.10).
func (n *Notes) upgrade(ctx context.Context) error {
	var done string
	err := n.db.QueryRowContext(ctx, `SELECT v FROM context_index_meta WHERE k = 'notes_upgraded'`).Scan(&done)
	if err == nil {
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var all []domain.ContextEntry
	if n.files.root != "" {
		if err := n.files.walk(func(e domain.ContextEntry) error {
			all = append(all, e)
			return nil
		}); err != nil {
			return err
		}
	}
	superseded := Superseded(all)
	now := n.now()
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, e := range all {
		src := domain.NoteSourceUnknown
		switch e.Author {
		case domain.ContextAuthorAgent:
			src = domain.NoteSourceAgent
		case domain.ContextAuthorHuman:
			src = domain.NoteSourceOperator
		}
		state, tier := domain.NoteStateActive, domain.NoteTierWarm
		if IsEpisode(e.Type) {
			tier = domain.NoteTierCold
		}
		if superseded[e.ID] {
			state, tier = domain.NoteStateSuperseded, domain.NoteTierArchive
		}
		repo := ""
		if e.Namespace == domain.ContextNSRepo {
			repo = strings.ToLower(strings.ReplaceAll(e.Key, "__", "/"))
		}
		created := e.CreatedAt
		if created.IsZero() {
			created = now
		}
		reasons, _ := json.Marshal([]string{"upgrade"})
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO context_provenance(id, hash, session, repo, source, taint, taint_reasons, state, created)
			VALUES(?,?,?,?,?,?,?,?,?)`, e.ID, NoteHash(e.Title, e.Body), e.SessionID, repo, string(src),
			string(domain.NoteTaintClean), string(reasons), string(state), unix(created)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO context_tiers(id, bank, tier, ttl_until, moved_at) VALUES(?,?,?,?,?)`,
			e.ID, BankOf(e.Namespace, e.Key), string(tier), unix(n.ttlUntil(tier, now)), unix(now)); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO context_index_meta(k, v) VALUES('notes_upgraded', ?)
		ON CONFLICT(k) DO UPDATE SET v = excluded.v`, now.Format(time.RFC3339)); err != nil {
		return err
	}
	return tx.Commit()
}
