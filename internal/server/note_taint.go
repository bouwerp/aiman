package server

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/bouwerp/aiman/internal/contextstore"

	"github.com/bouwerp/aiman/internal/domain"
)

// TaintTool is one tool call a transcript scan found.
type TaintTool struct{ Name, Command string }

// TaintScan is what one scan read: Path and Offset are where the next scan
// starts. Supported false means the agent has no transcript reader.
type TaintScan struct {
	Supported bool
	Path      string
	Offset    int64
	Tools     []TaintTool
}

// NoteTaintScanner reads the new part of a session's transcript (spec 7.2).
// It is called with the cursor's path and offset, "" and 0 the first time.
type NoteTaintScanner interface {
	Scan(ctx context.Context, sess domain.Session, path string, offset int64) (TaintScan, error)
}

// SetNoteTaintScanner sets the transcript scanner. Without one every
// session is weak with reason no_transcript.
func (s *Server) SetNoteTaintScanner(sc NoteTaintScanner) {
	s.notesMu.Lock()
	s.noteScanner = sc
	s.notesMu.Unlock()
}

// TaintFromTools grades the tools of one scan (spec 7.2). Reasons are sorted
// and unique.
func TaintFromTools(tools []TaintTool) (domain.NoteTaint, []string) {
	set := map[string]bool{}
	for _, t := range tools {
		switch {
		case t.Name == "WebFetch" || t.Name == "WebSearch" || strings.HasPrefix(t.Name, "mcp__"):
			set["tool:"+t.Name] = true
		case t.Name == "Bash":
			cmd := t.Command
			if strings.Contains(cmd, "aiman slack") {
				set["cmd:aiman slack"] = true
			}
			if strings.Contains(cmd, "aiman jira") {
				set["cmd:aiman jira"] = true
			}
			if strings.Contains(cmd, "gh api") {
				set["cmd:gh api"] = true
			}
			if hasShellWord(cmd, "curl") {
				set["cmd:curl"] = true
			}
		}
	}
	if len(set) == 0 {
		return domain.NoteTaintClean, nil
	}
	return domain.NoteTaintWeak, sortedKeys(set)
}

// hasShellWord reports whether word is one of cmd's shell words, split on
// blanks and the shell's separators.
func hasShellWord(cmd, word string) bool {
	f := strings.FieldsFunc(cmd, func(r rune) bool {
		return strings.ContainsRune(" \t\n;&|()<>`'\"", r)
	})
	for _, w := range f {
		if w == word || strings.HasSuffix(w, "/"+word) {
			return true
		}
	}
	return false
}

func sortedKeys(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// taintAcc collects the grade and reasons of a session's sources.
type taintAcc struct {
	grade   domain.NoteTaint
	reasons map[string]bool
}

func (a *taintAcc) add(g domain.NoteTaint, reasons ...string) {
	if g == "" || g == domain.NoteTaintClean {
		return
	}
	a.grade = domain.MaxTaint(a.grade, g)
	if a.reasons == nil {
		a.reasons = map[string]bool{}
	}
	for _, r := range reasons {
		a.reasons[r] = true
	}
}

func (a *taintAcc) result() (domain.NoteTaint, []string) {
	if a.grade == "" {
		return domain.NoteTaintClean, nil
	}
	return a.grade, sortedKeys(a.reasons)
}

// ledgerTaint maps a ledger kind on the writer to its grade and reason.
var ledgerTaint = map[domain.EventKind]struct {
	grade  domain.NoteTaint
	reason string
}{
	domain.EventPeerNote:         {domain.NoteTaintStrong, "peer_note"},
	domain.EventFeedPushed:       {domain.NoteTaintStrong, "feed_push"},
	domain.EventFileShared:       {domain.NoteTaintStrong, "file_shared"},
	domain.EventContextDelivered: {domain.NoteTaintStrong, "delivered"},
	domain.EventGoogleRead:       {domain.NoteTaintWeak, "google_read"},
}

// sessionTaint is the session's taint over its whole history (spec 7.1).
// It is advisory: a failed read of one source leaves that source out.
func (s *Server) sessionTaint(ctx context.Context, sess domain.Session) (domain.NoteTaint, []string) {
	var acc taintAcc
	if sess.ReviewPR != "" || sess.FixPR != "" {
		acc.add(domain.NoteTaintStrong, "review_session")
	}
	if s.todos != nil {
		if list, err := s.todos.Get(sess.ID); err == nil {
			for _, it := range list.Items {
				if strings.HasPrefix(it.Ref, "review:") || strings.HasPrefix(it.Ref, "check:") {
					acc.add(domain.NoteTaintStrong, "todo_ref")
					break
				}
			}
		}
	}
	s.ledgerTaint(ctx, sess.ID, &acc)
	if jiraTaskTainted(sess) {
		acc.add(domain.NoteTaintWeak, "jira_task")
	}
	if intelTainted(sess.WorkingDirectory) {
		acc.add(domain.NoteTaintWeak, "intel")
	}
	s.transcriptTaint(ctx, sess, &acc)
	return acc.result()
}

func (s *Server) ledgerTaint(ctx context.Context, id string, acc *taintAcc) {
	l, ok := s.repo.(sessionEventLister)
	if !ok {
		return
	}
	var since int64
	for {
		page, err := l.ListSessionEvents(ctx, id, since, 1000)
		if err != nil {
			log.Printf("notes: reading the ledger of %s: %v", id, err)
			return
		}
		for _, ev := range page {
			if t, ok := ledgerTaint[ev.Kind]; ok {
				acc.add(t.grade, t.reason)
			}
			since = max(since, ev.Seq)
		}
		if len(page) < 1000 {
			return
		}
	}
}

// jiraTaskTainted reads .aiman_task.md for the issue heading and a
// description that is not the empty placeholder.
func jiraTaskTainted(sess domain.Session) bool {
	if sess.IssueKey == "" || sess.WorkingDirectory == "" {
		return false
	}
	f, err := os.Open(filepath.Join(sess.WorkingDirectory, ".aiman_task.md"))
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	heading := "## " + sess.IssueKey + ":"
	var sawIssue, inDesc bool
	var desc []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, heading):
			sawIssue = true
		case strings.TrimSpace(line) == "### Description":
			inDesc = true
		case inDesc && strings.HasPrefix(line, "#"):
			inDesc = false
		case inDesc:
			desc = append(desc, line)
		}
	}
	text := strings.TrimSpace(strings.Join(desc, "\n"))
	return sawIssue && text != "" && text != "_No description provided._"
}

func intelTainted(dir string) bool {
	if dir == "" {
		return false
	}
	b, err := os.ReadFile(filepath.Join(dir, ".aiman_intel.md"))
	if err != nil {
		return false
	}
	return !strings.Contains(string(b), "No feed facts for this session.")
}

// taintCursor is one row of note_taint_cursor.
type taintCursor struct {
	path    string
	offset  int64
	grade   domain.NoteTaint
	reasons []string
}

// transcriptTaint scans the transcript from the session's cursor and keeps
// the cursor's grade and reasons, which never go down.
func (s *Server) transcriptTaint(ctx context.Context, sess domain.Session, acc *taintAcc) {
	s.notesMu.Lock()
	sc := s.noteScanner
	s.notesMu.Unlock()
	if sc == nil {
		acc.add(domain.NoteTaintWeak, "no_transcript")
		return
	}
	cur := s.loadTaintCursor(ctx, sess.ID)
	acc.add(cur.grade, cur.reasons...)
	res, err := sc.Scan(ctx, sess, cur.path, cur.offset)
	if err != nil {
		acc.add(domain.NoteTaintWeak, "transcript_unreadable")
		return
	}
	if !res.Supported {
		acc.add(domain.NoteTaintWeak, "no_transcript")
		return
	}
	g, reasons := TaintFromTools(res.Tools)
	acc.add(g, reasons...)
	next := taintCursor{path: res.Path, offset: res.Offset}
	var merged taintAcc
	merged.add(cur.grade, cur.reasons...)
	merged.add(g, reasons...)
	next.grade, next.reasons = merged.result()
	s.storeTaintCursor(ctx, sess.ID, next)
}

// taintCursorDB is the database note_taint_cursor lives in: the session
// repository's, when it exposes one.
func (s *Server) taintCursorDB(ctx context.Context) *sql.DB {
	d, ok := s.repo.(interface{ DB() *sql.DB })
	if !ok {
		return nil
	}
	db := d.DB()
	if db == nil {
		return nil
	}
	s.taintTableOnce.Do(func() {
		_, err := db.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS note_taint_cursor(
			session TEXT NOT NULL,
			path TEXT NOT NULL,
			offset INTEGER NOT NULL DEFAULT 0,
			grade TEXT NOT NULL DEFAULT 'clean',
			reasons TEXT NOT NULL DEFAULT '[]',
			PRIMARY KEY(session, path)
		)`)
		s.taintTableErr = err
	})
	if s.taintTableErr != nil {
		return nil
	}
	return db
}

// loadTaintCursor returns the session's cursor: the newest path's offset,
// and the grade and reasons of every row.
func (s *Server) loadTaintCursor(ctx context.Context, id string) taintCursor {
	db := s.taintCursorDB(ctx)
	if db == nil {
		s.notesMu.Lock()
		defer s.notesMu.Unlock()
		return s.taintMem[id]
	}
	rows, err := db.QueryContext(ctx, `SELECT path, offset, grade, reasons FROM note_taint_cursor WHERE session = ? ORDER BY rowid`, id)
	if err != nil {
		log.Printf("notes: reading the taint cursor of %s: %v", id, err)
		return taintCursor{}
	}
	defer func() { _ = rows.Close() }()
	var out taintCursor
	var acc taintAcc
	for rows.Next() {
		var c taintCursor
		var grade, raw string
		if err := rows.Scan(&c.path, &c.offset, &grade, &raw); err != nil {
			return taintCursor{}
		}
		_ = json.Unmarshal([]byte(raw), &c.reasons)
		acc.add(domain.NoteTaint(grade), c.reasons...)
		out.path, out.offset = c.path, c.offset
	}
	out.grade, out.reasons = acc.result()
	return out
}

func (s *Server) storeTaintCursor(ctx context.Context, id string, c taintCursor) {
	db := s.taintCursorDB(ctx)
	if db == nil {
		s.notesMu.Lock()
		if s.taintMem == nil {
			s.taintMem = map[string]taintCursor{}
		}
		s.taintMem[id] = c
		s.notesMu.Unlock()
		return
	}
	reasons, _ := json.Marshal(append([]string{}, c.reasons...))
	if _, err := db.ExecContext(ctx, `INSERT INTO note_taint_cursor(session, path, offset, grade, reasons) VALUES(?,?,?,?,?)
		ON CONFLICT(session, path) DO UPDATE SET offset = excluded.offset, grade = excluded.grade, reasons = excluded.reasons`,
		id, c.path, c.offset, string(c.grade), string(reasons)); err != nil {
		log.Printf("notes: storing the taint cursor of %s: %v", id, err)
	}
}

// notesState is the server's note wiring, kept apart from Server's other
// fields.
type notesState struct {
	notesMu        sync.Mutex
	notes          *contextstore.Notes
	contextHome    string
	injectionOff   atomic.Bool
	findSeen       map[string]map[string]time.Time
	anchorGit      AnchorGit
	cloneDir       func(repo string) string
	noteScanner    NoteTaintScanner
	taintMem       map[string]taintCursor
	taintTableOnce sync.Once
	taintTableErr  error
}
