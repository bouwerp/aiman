package noteeval

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/transcript"
)

func TestHostSourceListsEndedSessionsFromLedger(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()
	wd := filepath.Join(root, "app@feat-x")
	fixture, err := os.ReadFile("../transcript/testdata/claude/session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	tdir := filepath.Join(home, ".claude/projects", transcript.ClaudeSlug(wd))
	if err := os.MkdirAll(tdir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"ended-conv.jsonl", "live-conv.jsonl"} {
		if err := os.WriteFile(filepath.Join(tdir, n), fixture, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "aiman.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	mustExec(t, db, `CREATE TABLE sessions (id TEXT PRIMARY KEY, repo_name TEXT, agent_name TEXT, created_at DATETIME,
		role TEXT, agent_session_id TEXT, agent_session_path TEXT, working_directory TEXT)`)
	mustExec(t, db, `CREATE TABLE session_events (session_id TEXT, seq INTEGER, at DATETIME, actor TEXT, kind TEXT, payload TEXT, hash TEXT)`)
	since := time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC)
	at := since.Add(time.Hour)
	ev := `INSERT INTO session_events VALUES (?, 1, ?, 'aiman', 'session.created', ?, '')`
	mustExec(t, db, ev, "ended", at, `{"repo":"owner/app","branch":"feat/x","agent":"claude"}`)
	mustExec(t, db, ev, "hid", at, `{"repo":"owner/app","branch":"feat/x","role":"consult"}`)
	mustExec(t, db, ev, "ws", at, `{"branch":"feat/x","repos":[{"repo":"owner/app"}]}`)
	mustExec(t, db, ev, "rev", at, `{"repo":"owner/app","branch":"feat/x","review":"owner/app#3"}`)
	mustExec(t, db, ev, "live", at, `{"repo":"owner/app","branch":"feat/x","agent":"claude"}`)
	mustExec(t, db, `INSERT INTO sessions VALUES ('live', 'owner/app', 'claude', ?, '', 'live-conv', '', ?)`, at, wd)

	src := NewHostSource(HostSourceOptions{DB: db, Home: home, Roots: []string{root}})
	got, err := src.Sessions(context.Background(), since, []string{"owner/app"})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]Session{}
	for _, s := range got {
		ids[s.ID] = s
	}
	// live row wins for live-conv; ended-conv comes from disk; hidden, workspace and review are skipped.
	if len(got) != 2 || ids["live"].ID == "" || ids["ended-conv"].ID == "" {
		t.Fatalf("sessions = %+v", got)
	}
	e := ids["ended-conv"]
	if e.Repo != "owner/app" || e.Agent != "claude" || len(e.Turns) == 0 || e.Start.IsZero() {
		t.Fatalf("ended = %+v", e)
	}

	dry, err := NewHostSource(HostSourceOptions{DB: db, Home: home, Roots: []string{root}, NoTurns: true}).Sessions(context.Background(), since, nil)
	if err != nil || len(dry) != 2 || len(dry[0].Turns)+len(dry[1].Turns) != 0 {
		t.Fatalf("dry = %+v %v", dry, err)
	}
}

func TestCountByRepo(t *testing.T) {
	sp := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	got := CountByRepo([]Session{
		{Repo: "o/a", Start: sp.Add(-time.Hour)}, {Repo: "O/A", Start: sp.Add(-2 * time.Hour)},
		{Repo: "o/a", Start: sp}, {Repo: "o/b", Start: sp.Add(time.Hour)},
		{Repo: "o/b", Start: sp.Add(-100 * 24 * time.Hour)},
	}, Config{Since: sp.Add(-30 * 24 * time.Hour), Split: sp})
	if len(got) != 2 || got[0] != (RepoCount{"o/a", 2, 1}) || got[1] != (RepoCount{"o/b", 0, 1}) {
		t.Fatalf("counts = %+v", got)
	}
}
