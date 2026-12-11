package server

// Acceptance tests for the shared-memory design (piece M5). Do not edit.
//
// Contract assumed (docs/specs/shared-memory.md 8.2 to 8.6):
//
//	context.put adds "memory": {"queued", "banks", "skipped"?} while a broker is
//	set (no key while memory is off) and queues a verbatim notes-strategy
//	retain of contextstore.NoteText for the banks of 8.3.
//	context.find and context.pack add "source": "memory"|"files"; pack adds
//	"file": ".aiman_memory.md"|".aiman_context.md". Memory answers when a broker
//	is set and the recall succeeds; otherwise the files answer as today.
//	memory.import {dry_run?} (operator only) answers
//	{"type":"memory_import","dry_run","imported","already","skipped","notes","agent","banks":{bank:n}}.
//	func (s *Server) SetMemoryHome(home string)
//
// Run: go test ./internal/server -run TestContextMemory

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/memory"
	"github.com/bouwerp/aiman/internal/memory/memorytest"
	"github.com/bouwerp/aiman/internal/ptyruntime"

	_ "modernc.org/sqlite"
)

const (
	cmA, cmB, cmH, cmN, cmL = "cm-a", "cm-b", "cm-h", "cm-n", "cm-l"
	cmPidA, cmPidB, cmPidH  = 6101, 6102, 6103
	cmPidN                  = 6104
	cmApp                   = "repo:owner__app"
	cmLib                   = "repo:owner__lib"
)

type cmRigT struct {
	srv   *Server
	b     *memory.Broker
	h     *memorytest.Hindsight
	store *contextstore.Files
	now   *time.Time
}

// cmServer has: a (Owner/App, g1, ABC-1), b (Owner/App, g2), h (a hidden consult
// of a, in Owner/Secret group gh), n (no repo, g1), l (Owner/Lib, g1, no pty).
func cmServer(t *testing.T) (*Server, *contextstore.Files) {
	t.Helper()
	rows := []domain.Session{
		{ID: cmA, Name: cmA, Group: "g1", IssueKey: "ABC-1", RepoName: "Owner/App", TerminalName: cmA,
			Backend: domain.BackendPTY, WorkingDirectory: "/w/a", WorktreePath: "/w/a"},
		{ID: cmB, Name: cmB, Group: "g2", RepoName: "Owner/App", TerminalName: cmB,
			Backend: domain.BackendPTY, WorkingDirectory: "/w/b", WorktreePath: "/w/b"},
		{ID: cmH, Name: cmH, Group: "gh", RepoName: "Owner/Secret", TerminalName: cmH, ParentID: cmA,
			Role: domain.SessionRoleConsult, Backend: domain.BackendPTY, WorkingDirectory: "/tmp/c"},
		{ID: cmN, Name: cmN, Group: "g1", TerminalName: cmN, Backend: domain.BackendPTY, WorkingDirectory: "/w/n"},
		{ID: cmL, Name: cmL, Group: "g1", RepoName: "Owner/Lib", TerminalName: cmL,
			Backend: domain.BackendPTY, WorkingDirectory: "/w/l", WorktreePath: "/w/l"},
	}
	srv, pty, _ := ptyServer(t, rows...)
	for _, id := range []string{cmA, cmB, cmH, cmN} {
		pty.Add(ptyruntime.SessionInfo{ID: id, Name: id, Dir: "/w/" + id})
	}
	pids := map[int]string{cmPidA: cmA, cmPidB: cmB, cmPidH: cmH, cmPidN: cmN}
	srv.procInSession = func(pid int) bool { _, ok := pids[pid]; return ok }
	srv.sessionOfPID = func(pid int) (string, bool) { id, ok := pids[pid]; return id, ok }
	store := contextstore.NewFiles(shortTempDir(t))
	srv.ctxStore = store
	return srv, store
}

func cmRig(t *testing.T) *cmRigT {
	t.Helper()
	srv, store := cmServer(t)
	h := memorytest.New(t)
	db, err := sql.Open("sqlite", filepath.Join(shortTempDir(t), "mem.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.Local)
	b, err := memory.NewBroker(memory.Options{
		Client: memory.NewClient(h.URL(), h.Key, nil),
		DB:     db,
		Dir:    t.TempDir(),
		Now:    func() time.Time { return now },
		LLM:    func() string { return "ok" },
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.SetMemory(b)
	t.Cleanup(func() { h.Check(t) })
	return &cmRigT{srv: srv, b: b, h: h, store: store, now: &now}
}

func (r *cmRigT) drain(t *testing.T) {
	t.Helper()
	for i := 0; i < 10; i++ {
		if err := r.b.Drain(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func cmOK(t *testing.T, resp Response) map[string]any {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("error: %+v", resp.Error)
	}
	raw, _ := json.Marshal(resp.Result)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func cmRetainsFor(r *cmRigT, needle string) []memorytest.Retained {
	var out []memorytest.Retained
	for _, it := range r.h.Retains() {
		if strings.Contains(it.Content, needle) {
			out = append(out, it)
		}
	}
	return out
}

func cmClaudeMemory(t *testing.T, home string) {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	dir := filepath.Join(home, ".claude", "projects", "-nowhere-app", "memory")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := "---\nname: terse\ndescription: The operator wants terse answers.\n---\n\n# Terse\n\nKeep answers short; questions go last.\n"
	if err := os.WriteFile(filepath.Join(dir, "terse.md"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func cmNum(m map[string]any, k string) int {
	f, _ := m[k].(float64)
	return int(f)
}

func TestContextMemoryImportBanksTagsAndIdempotency(t *testing.T) {
	r := cmRig(t)
	ctx := context.Background()
	for _, e := range []domain.ContextEntry{
		{Namespace: domain.ContextNSRepo, Key: "Owner/App", Title: "repo import note", Body: "make ci is the gate"},
		{Namespace: domain.ContextNSHost, Key: "host", Title: "host import note", Body: "docker is rootless"},
		{Namespace: domain.ContextNSGroup, Key: "g1", Title: "group import note", Body: "g1 works on login"},
		{Namespace: domain.ContextNSGroup, Key: "nobody", Title: "orphan import note", Body: "no session has this group"},
		{Namespace: domain.ContextNSRepo, Key: "Owner/App", Title: "expired import note", ValidUntil: time.Now().Add(-time.Hour)},
	} {
		if _, err := r.store.Put(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	home := t.TempDir()
	cmClaudeMemory(t, home)
	r.srv.SetMemoryHome(home)

	want := func(label string, res map[string]any, imported, already, skipped int) {
		t.Helper()
		if res["type"] != "memory_import" {
			t.Fatalf("%s: %+v", label, res)
		}
		if cmNum(res, "imported") != imported || cmNum(res, "already") != already || cmNum(res, "skipped") != skipped {
			t.Errorf("%s: imported %v already %v skipped %v, want %d %d %d", label,
				res["imported"], res["already"], res["skipped"], imported, already, skipped)
		}
	}

	dry := cmOK(t, scopeCall(t, r.srv, "", scopeNoPID, "memory.import", map[string]any{"dry_run": true}))
	want("dry run", dry, 4, 0, 1)
	if dry["dry_run"] != true || cmNum(dry, "notes") != 3 || cmNum(dry, "agent") != 1 {
		t.Errorf("dry run %+v", dry)
	}
	if rows, _ := r.b.QueueRows(ctx); len(rows) != 0 {
		t.Fatalf("a dry run queued %d rows", len(rows))
	}

	run1 := cmOK(t, scopeCall(t, r.srv, "", scopeNoPID, "memory.import", map[string]any{}))
	want("first run", run1, 4, 0, 1)
	banks, _ := run1["banks"].(map[string]any)
	wantBanks := map[string]int{cmApp: 2, cmLib: 1, memory.HostBank: 2}
	for b, n := range wantBanks {
		if cmNum(banks, b) != n {
			t.Errorf("banks %+v, want %s: %d", banks, b, n)
		}
	}
	if dryBanks, _ := dry["banks"].(map[string]any); len(dryBanks) != len(banks) {
		t.Errorf("dry run banks %+v differ from the real run's %+v", dryBanks, banks)
	}
	rows, err := r.b.QueueRows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 5 {
		t.Fatalf("queue rows %d, want 5", len(rows))
	}
	r.drain(t)
	rows, err = r.b.QueueRows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range r.h.Retains() {
		if !slices.Contains(it.Tags, "kind:import") || it.Strategy != "notes" {
			t.Errorf("import retain %+v", it)
		}
		if strings.Contains(it.Content, "group import note") && !slices.Contains(it.Tags, "group:g1") {
			t.Errorf("group note retain has no group tag: %+v", it.Tags)
		}
		if strings.Contains(it.Content, "orphan import note") || strings.Contains(it.Content, "expired import note") {
			t.Errorf("imported %q", it.Content)
		}
	}
	if got := cmRetainsFor(r, "Keep answers short"); len(got) != 1 || got[0].Bank != memory.HostBank {
		t.Errorf("agent memory retains %+v, want one into host", got)
	}

	again := cmOK(t, scopeCall(t, r.srv, "", scopeNoPID, "memory.import", map[string]any{}))
	want("second run", again, 0, 4, 1)
	if after, _ := r.b.QueueRows(ctx); len(after) != len(rows) {
		t.Fatalf("second run changed the queue: %d rows, was %d", len(after), len(rows))
	}

	var imported int
	for _, ev := range memLedger(t, r.srv, domain.MemoryLedger) {
		if string(ev.Kind) == "memory.imported" {
			imported++
			if strings.Contains(string(ev.Payload), "import note") || strings.Contains(string(ev.Payload), "Keep answers") {
				t.Errorf("ledger row holds note text: %s", ev.Payload)
			}
		}
	}
	if imported != 2 {
		t.Errorf("memory.imported rows %d, want 2 (none for the dry run)", imported)
	}
}

func TestContextMemoryImportOperatorOnly(t *testing.T) {
	r := cmRig(t)
	if resp := scopeCall(t, r.srv, cmA, cmPidA, "memory.import", map[string]any{}); resp.Error == nil || resp.Error.Code != CodeNeedsOperator {
		t.Fatalf("session import %+v / %+v, want needs_operator", resp.Error, resp.Result)
	}
	if resp := scopeCall(t, r.srv, "", cmPidB, "memory.import", map[string]any{}); resp.Error == nil || resp.Error.Code != CodeNeedsOperator {
		t.Fatalf("holder import %+v, want needs_operator", resp.Error)
	}
	srv, _ := cmServer(t)
	resp := scopeCall(t, srv, "", scopeNoPID, "memory.import", map[string]any{})
	if resp.Error == nil || resp.Error.Code != CodeUnavailable {
		t.Fatalf("import while off %+v, want unavailable", resp.Error)
	}
	raw, _ := json.Marshal(resp.Error.Data)
	if !strings.Contains(string(raw), `"reason":"off"`) {
		t.Fatalf("data %s, want reason off", raw)
	}
}
