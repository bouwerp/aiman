package main

// Acceptance tests for the shared-memory design (piece M5). Do not edit.
//
// Contract assumed (docs/specs/shared-memory.md 8.4 and 8.6):
//
//	func runMemoryImport(args []string) error // aiman memory import [--dry-run] [--json]
//	func (s *server.Server) SetMemoryHome(home string)
//	memory.import on rpcMethods
//	contextRPC("pack", …) passes --task, --issue, --session and --repos a,b
//	(params task, issue, session, repos as a list).
//
// Text output: "imported <n> (notes <n>, agent <n>), already <n>, skipped <n>",
// prefixed "dry run: " for a dry run, then "  <bank> <n>" per bank.
//
// Run: go test ./cmd/aiman -run 'TestMemoryImport|TestMemoryContextPack'

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/memory"
	"github.com/bouwerp/aiman/internal/memory/memorytest"
	"github.com/bouwerp/aiman/internal/server"

	_ "modernc.org/sqlite"
)

// miHome is a short home directory: the serve socket lives under it.
func miHome(t *testing.T) string {
	t.Helper()
	home, err := os.MkdirTemp("/tmp", "mi-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("HOME", home)
	t.Setenv("AIMAN_ID", "")
	t.Setenv("AIMAN_ENV", "")
	t.Setenv("AIMAN_SOCKET_PATH", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	return home
}

type miRig struct {
	b *memory.Broker
	h *memorytest.Hindsight
}

// miServe runs an in-process serve with a broker over the fake engine and a
// context store holding one repo note and one host note.
func miServe(t *testing.T, home string) *miRig {
	t.Helper()
	dir := filepath.Join(home, ".aiman")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ln, err := server.Listen(dir)
	if err != nil {
		t.Fatal(err)
	}
	store := contextstore.NewFiles(filepath.Join(dir, "context"))
	for _, e := range []domain.ContextEntry{
		{Namespace: domain.ContextNSRepo, Key: "Owner/App", Title: "Repo note", Body: "make ci is the gate"},
		{Namespace: domain.ContextNSHost, Key: "host", Title: "Host note", Body: "docker is rootless here"},
	} {
		if _, err := store.Put(context.Background(), e); err != nil {
			t.Fatal(err)
		}
	}
	h := memorytest.New(t)
	db, err := sql.Open("sqlite", filepath.Join(dir, "mem.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	b, err := memory.NewBroker(memory.Options{
		Client: memory.NewClient(h.URL(), h.Key, nil),
		DB:     db,
		Dir:    filepath.Join(dir, "memory"),
		Now:    time.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := server.New(ln, nil, nil, nil, store, nil, "test")
	srv.SetMemory(b)
	srv.SetMemoryHome(home)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = srv.Serve(ctx) }()
	t.Cleanup(cancel)
	t.Setenv("AIMAN_SOCKET_PATH", server.SocketPath(dir))
	t.Cleanup(func() { h.Check(t) })
	return &miRig{b: b, h: h}
}

func miRun(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var err error
	out := captureStdout(t, func() { err = runMemoryImport(args) })
	return out, err
}

func miJSON(t *testing.T, out string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &m); err != nil {
		t.Fatalf("output %q is not JSON: %v", out, err)
	}
	return m
}

func miNum(m map[string]any, k string) int {
	f, _ := m[k].(float64)
	return int(f)
}

func TestMemoryImportIsOnRPCAllowlist(t *testing.T) {
	if !rpcMethods["memory.import"] {
		t.Fatal("memory.import is not on aiman rpc's allowlist")
	}
}

func TestMemoryImportDryRunWritesNothingThenImportsOnce(t *testing.T) {
	home := miHome(t)
	r := miServe(t, home)
	ctx := context.Background()

	out, err := miRun(t, "--dry-run", "--json")
	if err != nil {
		t.Fatal(err)
	}
	dry := miJSON(t, out)
	if dry["type"] != "memory_import" || dry["dry_run"] != true || miNum(dry, "imported") != 2 || miNum(dry, "notes") != 2 {
		t.Fatalf("dry run %+v", dry)
	}
	if rows, _ := r.b.QueueRows(ctx); len(rows) != 0 {
		t.Fatalf("a dry run queued %d rows", len(rows))
	}

	out, err = miRun(t, "--json")
	if err != nil {
		t.Fatal(err)
	}
	first := miJSON(t, out)
	if miNum(first, "imported") != 2 || miNum(first, "already") != 0 || first["dry_run"] == true {
		t.Fatalf("first run %+v", first)
	}
	banks, _ := first["banks"].(map[string]any)
	if miNum(banks, "repo:owner__app") != 1 || miNum(banks, memory.HostBank) != 1 {
		t.Fatalf("banks %+v", banks)
	}
	rows, err := r.b.QueueRows(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("queue rows %d, want 2", len(rows))
	}

	out, err = miRun(t)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "imported 0 (notes 0, agent 0), already 2, skipped 0") {
		t.Fatalf("second run printed %q", out)
	}
	if after, _ := r.b.QueueRows(ctx); len(after) != len(rows) {
		t.Fatalf("second run queued again: %d rows, was %d", len(after), len(rows))
	}

	for i := 0; i < 8; i++ {
		if err := r.b.Drain(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for _, it := range r.h.Retains() {
		if it.Strategy != "notes" {
			t.Errorf("import retain strategy %q, want notes", it.Strategy)
		}
	}
	if n := len(r.h.Retains()); n != 2 {
		t.Errorf("engine got %d retains, want 2", n)
	}
}

func TestMemoryImportTextOutput(t *testing.T) {
	home := miHome(t)
	miServe(t, home)
	out, err := miRun(t, "--dry-run")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if lines[0] != "dry run: imported 2 (notes 2, agent 0), already 0, skipped 0" {
		t.Fatalf("first line %q", lines[0])
	}
	want := []string{"  host 1", "  repo:owner__app 1"}
	if len(lines) != 3 || lines[1] != want[0] || lines[2] != want[1] {
		t.Fatalf("bank lines %q, want %q (sorted)", lines[1:], want)
	}
}

func TestMemoryImportServeDown(t *testing.T) {
	miHome(t)
	if _, err := miRun(t, "--json"); err == nil {
		t.Fatal("import with no serve answered success")
	}
}

func TestMemoryContextPackFlags(t *testing.T) {
	method, params, err := contextRPC("pack", []string{"--group", "G1", "--repo", "owner/app", "--task", "fix the cookie",
		"--issue", "ABC-1", "--session", "s1"})
	if err != nil || method != "context.pack" {
		t.Fatalf("contextRPC = %s, %v", method, err)
	}
	for k, want := range map[string]string{"group": "G1", "repo": "owner/app", "task": "fix the cookie", "issue": "ABC-1", "session": "s1"} {
		if params[k] != want {
			t.Errorf("params[%s] = %v, want %s", k, params[k], want)
		}
	}
	_, params, err = contextRPC("pack", []string{"--repos", "owner/app,owner/phone", "--task", "t"})
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(params["repos"]); got != "[owner/app owner/phone]" {
		t.Errorf("params[repos] = %#v, want [owner/app owner/phone]", params["repos"])
	}
	raw, _ := json.Marshal(params["repos"])
	if string(raw) != `["owner/app","owner/phone"]` {
		t.Errorf("repos encodes as %s, want a JSON list", raw)
	}
}
