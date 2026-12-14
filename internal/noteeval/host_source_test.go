package noteeval

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/transcript"

	_ "modernc.org/sqlite"
)

func TestHostSourceReadsStoredSessions(t *testing.T) {
	home := t.TempDir()
	wd := filepath.Join(t.TempDir(), "app@main")
	if err := os.MkdirAll(wd, 0o700); err != nil {
		t.Fatal(err)
	}
	task := "intro\n# Task\n\n  fix the deploy retry \n\n## Repositories\nother"
	if err := os.WriteFile(filepath.Join(wd, TaskFileName), []byte(task), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("../transcript/testdata/claude/session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	tdir := filepath.Join(home, ".claude/projects", transcript.ClaudeSlug(wd))
	if err := os.MkdirAll(tdir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tdir, "conv-1.jsonl"), fixture, 0o600); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "aiman.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	mustExec(t, db, `CREATE TABLE sessions (id TEXT PRIMARY KEY, repo_name TEXT, agent_name TEXT, created_at DATETIME,
		role TEXT, agent_session_id TEXT, agent_session_path TEXT, working_directory TEXT)`)
	mustExec(t, db, `CREATE TABLE session_repos (session_id TEXT, ord INTEGER, repo TEXT)`)
	since := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	in := since.Add(time.Hour)
	ins := `INSERT INTO sessions VALUES (?, ?, ?, ?, ?, ?, '', ?)`
	mustExec(t, db, ins, "s1", "owner/app", "claude", in, "", "conv-1", wd)
	mustExec(t, db, ins, "old", "owner/app", "claude", since.Add(-time.Hour), "", "", wd)
	mustExec(t, db, ins, "hidden", "owner/app", "claude", in, "consult", "", wd)
	mustExec(t, db, ins, "norepo", "", "claude", in, "", "", wd)
	mustExec(t, db, ins, "ws", "owner/app", "claude", in, "", "", wd)
	mustExec(t, db, `INSERT INTO session_repos VALUES ('ws', 0, 'owner/app')`)
	mustExec(t, db, ins, "lib", "owner/lib", "codex", in, "", "gone", "")

	got, err := NewHostSource(HostSourceOptions{DB: db, Home: home}).Sessions(context.Background(), since, []string{"OWNER/APP"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "s1" {
		t.Fatalf("sessions = %+v, want s1 only", got)
	}
	s := got[0]
	if s.Task != "fix the deploy retry" || s.Agent != "claude" || !s.Start.Equal(in) {
		t.Fatalf("session = %q %q %v", s.Task, s.Agent, s.Start)
	}
	if len(s.Turns) == 0 {
		t.Fatal("no turns read from the transcript")
	}

	all, err := NewHostSource(HostSourceOptions{DB: db, Home: home}).Sessions(context.Background(), since, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("all sessions = %d, want s1 and lib (missing transcript has no turns)", len(all))
	}
}

func TestTaskSection(t *testing.T) {
	if got := taskSection("# Task\nx\n# Other\ny\n## Next"); got != "x\n# Other\ny" {
		t.Fatalf("taskSection = %q", got)
	}
	if got := taskSection("no task heading"); got != "" {
		t.Fatalf("taskSection = %q", got)
	}
}

func mustExec(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}
