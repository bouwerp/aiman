package transcript

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	_ "modernc.org/sqlite" // OpenCode 2 keeps its conversations in SQLite
)

// OpenCodeDBPath is the database OpenCode 2 writes for a user with this home,
// resolved as OpenCode does: OPENCODE_DB when set, an absolute path as it is
// and a relative one under <XDG data dir>/opencode, else opencode.db there.
// The data dir is XDG_DATA_HOME, else ~/.local/share. ":memory:" holds nothing
// another process can read, so it is ErrNoTranscript.
func OpenCodeDBPath(home string, getenv func(string) string) (string, error) {
	data := getenv("XDG_DATA_HOME")
	if data == "" {
		data = filepath.Join(home, ".local", "share")
	}
	dir := filepath.Join(data, "opencode")
	name := getenv("OPENCODE_DB")
	switch {
	case name == ":memory:":
		return "", fmt.Errorf("%w: OPENCODE_DB is in memory", ErrNoTranscript)
	case name == "":
		return filepath.Join(dir, "opencode.db"), nil
	case filepath.IsAbs(name):
		return filepath.Clean(name), nil
	default:
		return filepath.Join(dir, name), nil
	}
}

// openCodeSkew is how far back from the newest time_updated a refresh rereads
// rows. OpenCode stamps rows with its own clock in milliseconds, so a row can
// land with a stamp at or a little below one already read; the reread rows
// are compared by content and only real changes become deltas.
const openCodeSkew = 5000

// openCodeQueryTimeout bounds one refresh's queries.
const openCodeQueryTimeout = 10 * time.Second

// OpenCode reads one OpenCode 2 session from its SQLite database
// (session_message rows, each with its session_part rows). It pages items as
// an Index does: rows change in place, so a position is a refresh count, not
// a byte offset. Each refresh that finds a change moves the position by one;
// an item first seen there is new, an item seen before whose content changed
// is Changed with the new position as its rev, and an item whose row is gone
// is Removed.
//
// The cursor's file id names the database path, the session and this reader
// instance, so a cursor from another session, another database or a reader
// built again (after eviction) answers with Reset.
//
// It opens the database read-only on one connection, which it keeps between
// calls; Close drops the connection and the next call opens it again. It is
// safe for concurrent use.
type OpenCode struct {
	path    string
	session string
	opts    IndexOptions
	fileID  string

	mu       sync.Mutex
	db       *sql.DB
	conn     *sql.Conn
	readVer  int64 // PRAGMA data_version at the last refresh; -1 forces a look
	stampVer int64 // PRAGMA data_version at the last Stamp; -1 forces a look
	loaded   bool
	s        *state
	hashes   map[string]string   // item id to the hash of its built content
	byMsg    map[string][]string // message id to its item ids, in order
	water    int64               // newest time_updated read
	stamp    int64
	stampKey [4]int64
}

// openCodeCaps is what an OpenCode transcript shows.
var openCodeCaps = Capabilities{
	Agent:       "opencode",
	Scrollback:  ScrollbackTranscript,
	ToolResults: true,
	Thinking:    ThinkingFull,
	Processes:   ProcessesNone,
}

// NewOpenCode opens session in the database at path. A missing database, or
// one that has no such session, is ErrNoTranscript.
func NewOpenCode(path, session string, opts IndexOptions) (*OpenCode, error) {
	if opts.MaxFieldBytes <= 0 {
		opts.MaxFieldBytes = DefaultMaxFieldBytes
	}
	if opts.MaxPageBytes <= 0 {
		opts.MaxPageBytes = DefaultMaxPageBytes
	}
	if session == "" {
		return nil, fmt.Errorf("%w: no OpenCode session id", ErrNoTranscript)
	}
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: OpenCode database %s", ErrNoTranscript, path)
	}
	r := &OpenCode{
		path:     path,
		session:  session,
		opts:     opts,
		fileID:   newOpenCodeFileID(path, session),
		s:        newState(0),
		hashes:   map[string]string{},
		byMsg:    map[string][]string{},
		readVer:  -1,
		stampVer: -1,
	}
	r.s.fileID = r.fileID
	ctx, cancel := context.WithTimeout(context.Background(), openCodeQueryTimeout)
	defer cancel()
	r.mu.Lock()
	defer r.mu.Unlock()
	conn, err := r.connLocked(ctx)
	if err != nil {
		return nil, err
	}
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM session_v2 WHERE id = ?`, session).Scan(&n); err != nil {
		_ = r.closeLocked()
		return nil, fmt.Errorf("opencode database %s: %w", path, err)
	}
	if n == 0 {
		_ = r.closeLocked()
		return nil, fmt.Errorf("%w: OpenCode session %s not in %s", ErrNoTranscript, session, path)
	}
	return r, nil
}

// Path is the database file.
func (r *OpenCode) Path() string { return r.path }

// FileID is the id cursors from this reader carry.
func (r *OpenCode) FileID() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fileID
}

// Close drops the database connection. The reader stays usable.
func (r *OpenCode) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.closeLocked()
}

func (r *OpenCode) closeLocked() error {
	var err error
	if r.conn != nil {
		err = r.conn.Close()
		r.conn = nil
	}
	if r.db != nil {
		err = errors.Join(err, r.db.Close())
		r.db = nil
	}
	r.readVer, r.stampVer = -1, -1
	return err
}

// connLocked returns the held connection, opening it when there is none.
// data_version is per connection, so every query goes through this one.
func (r *OpenCode) connLocked(ctx context.Context) (*sql.Conn, error) {
	if r.conn != nil {
		return r.conn, nil
	}
	u := url.URL{Scheme: "file", Path: r.path}
	db, err := sql.Open("sqlite", u.String()+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("opencode database %s: %w", r.path, err)
	}
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("opencode database %s: %w", r.path, err)
	}
	r.db, r.conn, r.readVer, r.stampVer = db, conn, -1, -1
	return conn, nil
}

// moved reports whether any connection committed since the last look kept
// in seen, recording the new data_version there. Refresh and Stamp keep their
// own, so one never hides a commit from the other. A fresh connection always
// counts as moved.
func moved(ctx context.Context, conn *sql.Conn, seen *int64) (bool, error) {
	var v int64
	if err := conn.QueryRowContext(ctx, `PRAGMA data_version`).Scan(&v); err != nil {
		return false, err
	}
	changed := *seen < 0 || v != *seen
	*seen = v
	return changed, nil
}

// withConn runs fn on the held connection. A failure drops the connection so
// the next call opens the file again, which recovers from a replaced file.
func (r *OpenCode) withConn(fn func(ctx context.Context, conn *sql.Conn) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), openCodeQueryTimeout)
	defer cancel()
	conn, err := r.connLocked(ctx)
	if err != nil {
		return err
	}
	if err := fn(ctx, conn); err != nil {
		_ = r.closeLocked()
		return fmt.Errorf("opencode database %s: %w", r.path, err)
	}
	return nil
}

// Stamp is a number that changes when this session's rows change and stays
// put otherwise: a write to another session, or a checkpoint, leaves it. The
// event poll compares it between ticks. It looks at the session's rows only
// after PRAGMA data_version says another connection committed.
func (r *OpenCode) Stamp() (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	err := r.withConn(func(ctx context.Context, conn *sql.Conn) error {
		changed, err := moved(ctx, conn, &r.stampVer)
		if err != nil || !changed {
			return err
		}
		var key [4]int64
		row := conn.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM session_message WHERE session_id = ?1),
			(SELECT coalesce(max(time_updated), 0) FROM session_message WHERE session_id = ?1),
			(SELECT count(*) FROM session_part WHERE session_id = ?1),
			(SELECT coalesce(max(time_updated), 0) FROM session_part WHERE session_id = ?1)`, r.session)
		if err := row.Scan(&key[0], &key[1], &key[2], &key[3]); err != nil {
			return err
		}
		if key != r.stampKey {
			r.stampKey = key
			r.stamp++
		}
		return nil
	})
	return r.stamp, err
}

// Refresh reads what changed since the last call. It queries the session only
// when data_version moved, or on the first call.
func (r *OpenCode) Refresh() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.refreshLocked()
}

func (r *OpenCode) refreshLocked() error {
	return r.withConn(func(ctx context.Context, conn *sql.Conn) error {
		changed, err := moved(ctx, conn, &r.readVer)
		if err != nil {
			return err
		}
		if r.loaded && !changed {
			return nil
		}
		// The reads below move the water mark and the item hashes before every
		// query is done, so a failure part way starts again from nothing.
		msgs, err := r.changedMessages(ctx, conn)
		if err != nil {
			r.restart()
			return err
		}
		var deltas []Delta
		for _, m := range msgs {
			deltas = append(deltas, r.messageDeltas(m)...)
		}
		gone, err := r.goneMessages(ctx, conn)
		if err != nil {
			r.restart()
			return err
		}
		for _, id := range gone {
			for _, item := range r.byMsg[id] {
				deltas = append(deltas, Delta{Remove: item})
				delete(r.hashes, item)
			}
			delete(r.byMsg, id)
		}
		r.loaded = true
		if len(deltas) == 0 {
			return nil
		}
		pos := r.s.end + 1
		r.s.apply(pos, r.prepare(pos, deltas))
		r.s.compact()
		r.s.end = pos
		return nil
	})
}

// restart drops everything read. The next refresh reads the session whole
// under a new file id, so a reader's cursor answers with Reset.
func (r *OpenCode) restart() {
	r.fileID = newOpenCodeFileID(r.path, r.session)
	r.s = newState(0)
	r.s.fileID = r.fileID
	r.hashes, r.byMsg = map[string]string{}, map[string][]string{}
	r.water, r.loaded = 0, false
}

// newOpenCodeFileID names the database, the session and this reader's read of
// it, so no other session, database or reader shares a cursor with it.
func newOpenCodeFileID(path, session string) string {
	sum := sha256.Sum256([]byte(path + "\x00" + session))
	return "oc:" + hex.EncodeToString(sum[:8]) + "~" + strconv.FormatInt(time.Now().UnixNano(), 36)
}

// ocMessage is one session_message row with its parts, in ordinal order.
type ocMessage struct {
	id, typ  string
	created  int64
	data     []byte
	parts    [][]byte
	partTime []int64
}

// changedMessages reads every message the session touched since the water
// mark less openCodeSkew, through its own row or one of its parts, in seq
// order, each with all its parts.
func (r *OpenCode) changedMessages(ctx context.Context, conn *sql.Conn) ([]*ocMessage, error) {
	since := r.water - openCodeSkew
	if !r.loaded {
		since = -1
	}
	rows, err := conn.QueryContext(ctx, `SELECT id, type, time_created, time_updated, data FROM session_message
		WHERE session_id = ?1 AND (time_updated >= ?2 OR id IN
			(SELECT message_id FROM session_part WHERE session_id = ?1 AND time_updated >= ?2))
		ORDER BY seq, id`, r.session, since)
	if err != nil {
		return nil, err
	}
	var msgs []*ocMessage
	byID := map[string]*ocMessage{}
	for rows.Next() {
		m := &ocMessage{}
		var updated int64
		if err := rows.Scan(&m.id, &m.typ, &m.created, &updated, &m.data); err != nil {
			_ = rows.Close()
			return nil, err
		}
		r.water = max(r.water, updated)
		msgs = append(msgs, m)
		byID[m.id] = m
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	if len(msgs) == 0 {
		return nil, nil
	}
	prows, err := conn.QueryContext(ctx, `SELECT message_id, time_created, time_updated, data FROM session_part
		WHERE session_id = ?1 AND message_id IN (SELECT id FROM session_message
			WHERE session_id = ?1 AND (time_updated >= ?2 OR id IN
				(SELECT message_id FROM session_part WHERE session_id = ?1 AND time_updated >= ?2)))
		ORDER BY message_id, ordinal`, r.session, since)
	if err != nil {
		return nil, err
	}
	for prows.Next() {
		var msg string
		var created, updated int64
		var data []byte
		if err := prows.Scan(&msg, &created, &updated, &data); err != nil {
			_ = prows.Close()
			return nil, err
		}
		r.water = max(r.water, updated)
		if m := byID[msg]; m != nil {
			m.parts = append(m.parts, data)
			m.partTime = append(m.partTime, created)
		}
	}
	return msgs, errors.Join(prows.Err(), prows.Close())
}

// goneMessages lists known messages whose row is gone (a revert or a fork
// dropped them). It reads the session's ids only when the count of rows does
// not match what is known.
func (r *OpenCode) goneMessages(ctx context.Context, conn *sql.Conn) ([]string, error) {
	var n int
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM session_message WHERE session_id = ?`, r.session).Scan(&n); err != nil {
		return nil, err
	}
	// messageDeltas has recorded every message read, so byMsg holds them all.
	if n >= len(r.byMsg) {
		return nil, nil
	}
	rows, err := conn.QueryContext(ctx, `SELECT id FROM session_message WHERE session_id = ?`, r.session)
	if err != nil {
		return nil, err
	}
	live := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		live[id] = true
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	var gone []string
	for id := range r.byMsg {
		if !live[id] {
			gone = append(gone, id)
		}
	}
	return gone, nil
}

// messageDeltas builds a message's items and returns an Add for each new one,
// an Update for each whose content changed and a Remove for each that left.
func (r *OpenCode) messageDeltas(m *ocMessage) []Delta {
	items := buildOpenCodeItems(m)
	var deltas []Delta
	ids := make([]string, 0, len(items))
	now := map[string]bool{}
	for i := range items {
		it := &items[i]
		ids = append(ids, it.ID)
		now[it.ID] = true
		h := itemHash(*it)
		old, seen := r.hashes[it.ID]
		switch {
		case !seen:
			deltas = append(deltas, Delta{Add: it})
		case old != h:
			deltas = append(deltas, Delta{Update: it})
		}
		r.hashes[it.ID] = h
	}
	for _, id := range r.byMsg[m.id] {
		if !now[id] {
			deltas = append(deltas, Delta{Remove: id})
			delete(r.hashes, id)
		}
	}
	r.byMsg[m.id] = ids
	return deltas
}

// itemHash identifies an item's content: its JSON encoding without the rev,
// so pointers compare by what they hold.
func itemHash(it Item) string {
	it.Rev = 0
	raw, err := json.Marshal(it)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return string(sum[:])
}

// prepare caps and stamps deltas as Index.prepare does.
func (r *OpenCode) prepare(pos int64, deltas []Delta) []Delta {
	out := make([]Delta, len(deltas))
	for i, d := range deltas {
		out[i].Remove = d.Remove
		if d.Add != nil {
			it := ocCapItem(*d.Add, r.opts.MaxFieldBytes)
			it.Rev = pos
			out[i].Add = &it
		}
		if d.Update != nil {
			it := ocCapItem(*d.Update, r.opts.MaxFieldBytes)
			it.Rev = pos
			out[i].Update = &it
		}
	}
	return out
}

func (r *OpenCode) header() Page {
	return Page{
		Type:         PageType,
		Source:       SourceTranscript,
		Capabilities: openCodeCaps,
		Items:        []Item{},
		After:        Cursor{FileID: r.fileID, Kind: PositionOffset, Position: r.s.end},
	}
}

func (r *OpenCode) stale(c Cursor) bool {
	return c.FileID != r.fileID || c.Kind != PositionOffset || c.Position > r.s.end
}

// budget charges the reply's envelope as Index.newBudget does.
func (r *OpenCode) budget(header Page, limit int) *pageBudget {
	envelope := envelopeSlack + 2*len(`,"changed":[]`) + len(EncodeCursor(header.After)) + 2
	if raw, err := json.Marshal(header); err == nil {
		envelope += len(raw)
	}
	return newPageBudget(limit, r.opts.MaxPageBytes, envelope)
}

// Page refreshes, then returns up to limit items above before (the newest
// page when before is nil), as Index.Page does.
func (r *OpenCode) Page(before *Cursor, limit int) (Page, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.refreshLocked(); err != nil {
		return r.header(), err
	}
	page := r.header()
	end := len(r.s.entries)
	if before != nil {
		if r.stale(*before) {
			page.Reset = true
		} else {
			end = r.s.above(*before)
		}
	}
	page.Items, page.Before = r.s.newest(end, r.budget(page, limit), page.After)
	return page, nil
}

// After refreshes, then returns what changed past c, as Index.After does.
func (r *OpenCode) After(c Cursor, limit int) (Page, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.refreshLocked(); err != nil {
		return r.header(), err
	}
	page := r.header()
	b := r.budget(page, limit)
	if r.stale(c) {
		page.Reset = true
		page.Items, page.Before = r.s.newest(len(r.s.entries), b, page.After)
		return page, nil
	}
	if c.Position == r.s.end && c.sub == 0 {
		return page, nil
	}
	fillAfter(&page, r.s.eventsPast(c), b)
	return page, nil
}

// Item returns one item by id, as last refreshed.
func (r *OpenCode) Item(id string) (Item, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.s.byID[id]
	if !ok {
		return Item{}, false
	}
	return e.item, true
}
