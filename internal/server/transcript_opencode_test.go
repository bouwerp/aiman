package server

import (
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/ptyruntime"
	"github.com/bouwerp/aiman/internal/transcript"

	_ "modernc.org/sqlite"
)

const ocSession = "ses_dcead7b9effedvFx4dVF5m2jTn"

// placeOpenCodeDB copies the transcript package's fixture database to path.
func placeOpenCodeDB(t *testing.T, path string) {
	t.Helper()
	src, err := os.Open(filepath.Join("..", "transcript", "testdata", "opencode", "opencode.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = src.Close() }()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	dst, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
}

func ocSourceWithEnv(home string, env map[string]string) *fileTranscripts {
	f := NewTranscriptSource(home).(*fileTranscripts)
	f.getenv = func(k string) string { return env[k] }
	return f
}

func ocSess(id, agentID string) domain.Session {
	return domain.Session{ID: id, AgentName: "opencode-launch.sh", AgentSessionID: agentID, WorkingDirectory: "/w/" + id}
}

func TestOpenCodeTranscriptSourceLocate(t *testing.T) {
	home := t.TempDir()
	placeOpenCodeDB(t, filepath.Join(home, ".local", "share", "opencode", "opencode.db"))
	alt := t.TempDir()
	placeOpenCodeDB(t, filepath.Join(alt, "abs.db"))
	xdg := t.TempDir()
	placeOpenCodeDB(t, filepath.Join(xdg, "opencode", "rel", "oc.db"))

	cases := []struct {
		name string
		env  map[string]string
		ok   bool
	}{
		{"default", nil, true},
		{"absolute", map[string]string{"OPENCODE_DB": filepath.Join(alt, "abs.db")}, true},
		{"relative", map[string]string{"OPENCODE_DB": "rel/oc.db", "XDG_DATA_HOME": xdg}, true},
		{"memory", map[string]string{"OPENCODE_DB": ":memory:"}, false},
		{"missing", map[string]string{"OPENCODE_DB": filepath.Join(alt, "none.db")}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := ocSourceWithEnv(home, c.env)
			r, err := f.Open(ocSess("s-"+c.name, ocSession), "")
			if !c.ok {
				if !errors.Is(err, transcript.ErrNoTranscript) {
					t.Fatalf("err = %v, want ErrNoTranscript", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			p, err := r.Page(nil, 0)
			if err != nil || len(p.Items) != 6 || p.Capabilities.Agent != "opencode" {
				t.Fatalf("page: %d items, %+v, %v", len(p.Items), p.Capabilities, err)
			}
			again, err := f.Open(ocSess("s-"+c.name, ocSession), "")
			if err != nil || again != r {
				t.Fatalf("second open did not reuse the reader: %v", err)
			}
			if _, err := f.Open(ocSess("s-"+c.name, ocSession), "child"); !errors.Is(err, transcript.ErrNoTranscript) {
				t.Fatalf("sub-agent: %v", err)
			}
		})
	}
	f := ocSourceWithEnv(home, nil)
	if _, err := f.Open(ocSess("s-noid", ""), ""); !errors.Is(err, transcript.ErrNoTranscript) {
		t.Fatalf("no agent session id: %v", err)
	}
	if _, ok := f.WatchPath(ocSess("s-x", ocSession)); ok {
		t.Fatal("WatchPath vouched for an OpenCode session")
	}
}

func TestOpenCodeMissingDatabaseFallsBackToPane(t *testing.T) {
	home := t.TempDir()
	row := domain.Session{
		ID: "oc-pane", Name: "oc-pane", Group: "g", TerminalName: "oc-pane",
		Backend: domain.BackendPTY, AgentName: "opencode-launch.sh", AgentSessionID: ocSession,
		WorkingDirectory: "/w/oc-pane",
	}
	srv, pty, _ := ptyServer(t, row)
	pty.Add(ptyruntime.SessionInfo{ID: row.ID, Name: row.Name, Dir: row.WorkingDirectory})
	pty.SetScreen(row.ID, "❯ opencode pane")
	srv.SetTranscripts(ocSourceWithEnv(home, nil))
	var got trPageReply
	decodeTrResult(t, trCall(t, srv, "session.transcript", map[string]any{"session": row.ID}), &got)
	if got.Source != transcript.SourcePane || len(got.Items) != 1 || !strings.Contains(got.Items[0].Text, "opencode pane") {
		t.Fatalf("missing database: %+v", got)
	}
}

func ocWriter(t *testing.T, path string) *sql.DB {
	t.Helper()
	w, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	w.SetMaxOpenConns(1)
	if _, err := w.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w
}

// TestOpenCodeTranscriptEvent drives the event poll over two pinned OpenCode
// readers of one database: a write to one session notifies only its reader,
// a checkpoint alone notifies none, and the first observation is silent.
func TestOpenCodeTranscriptEvent(t *testing.T) {
	home := t.TempDir()
	dbPath := filepath.Join(home, ".local", "share", "opencode", "opencode.db")
	placeOpenCodeDB(t, dbPath)
	w := ocWriter(t, dbPath)
	if _, err := w.Exec(`INSERT INTO session_v2 (id, project_id, slug, directory, version, time_created, time_updated)
		SELECT 'ses_other', project_id, slug, directory, version, time_created, time_updated FROM session_v2 WHERE id = ?`, ocSession); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}

	srv, _ := transcriptServer(t, nil)
	src := ocSourceWithEnv(home, nil)
	srv.SetTranscripts(src)
	ra, err := src.Open(ocSess("oc-a", ocSession), "")
	if err != nil {
		t.Fatal(err)
	}
	rb, err := src.Open(ocSess("oc-b", "ses_other"), "")
	if err != nil {
		t.Fatal(err)
	}
	if fs := ra.Files(); len(fs) != 0 {
		t.Fatalf("OpenCode reader files = %v, want none (the poll uses its stamp)", fs)
	}
	srv.pinTranscript("oc-a", "", ra)
	srv.pinTranscript("oc-b", "", rb)

	watch := newTranscriptWatch()
	now := time.Now()
	poll := func() map[string]bool {
		now = now.Add(2 * TranscriptEventDebounce)
		got := map[string]bool{}
		for _, p := range srv.collectTranscriptEvents(nil, watch, now) {
			if p.ev.Type != "transcript" || p.ev.Rev < 1 {
				t.Fatalf("event = %+v", p.ev)
			}
			got[p.ev.ID] = true
			watch.commit(p, now)
		}
		return got
	}
	if got := poll(); len(got) != 0 {
		t.Fatalf("first observation sent %v", got)
	}
	add := func(session, id string, at int64) {
		t.Helper()
		if _, err := w.Exec(`INSERT INTO session_message (id, session_id, type, seq, time_created, time_updated, data)
			VALUES (?, ?, 'user', (SELECT coalesce(max(seq),0)+1 FROM session_message WHERE session_id = ?), ?, ?, '{"text":"x"}')`,
			id, session, session, at, at); err != nil {
			t.Fatal(err)
		}
	}
	add(ocSession, "msg_ev1", 1796123900000)
	if got := poll(); !got["oc-a"] || got["oc-b"] {
		t.Fatalf("write to a: events %v", got)
	}
	if got := poll(); len(got) != 0 {
		t.Fatalf("idle poll sent %v", got)
	}
	if _, err := w.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	if got := poll(); len(got) != 0 {
		t.Fatalf("checkpoint sent %v", got)
	}
	add("ses_other", "msg_ev2", 1796123900100)
	if got := poll(); got["oc-a"] || !got["oc-b"] {
		t.Fatalf("write to b after checkpoint: events %v", got)
	}
}
