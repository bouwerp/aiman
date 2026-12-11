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
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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

// down marks the engine unhealthy and moves past the broker's health cache.
func (r *cmRigT) down() {
	r.h.SetHealthy(false)
	*r.now = r.now.Add(time.Minute)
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

func cmStrings(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

func cmMemory(t *testing.T, put map[string]any) map[string]any {
	t.Helper()
	m, ok := put["memory"].(map[string]any)
	if !ok {
		t.Fatalf("put result has no memory object: %+v", put)
	}
	return m
}

func cmPut(t *testing.T, r *cmRigT, caller string, pid int, params map[string]any) map[string]any {
	t.Helper()
	put := cmOK(t, scopeCall(t, r.srv, caller, pid, "context.put", params))
	id, _ := put["id"].(string)
	if id == "" {
		t.Fatalf("put %+v has no id", put)
	}
	if _, err := r.store.Get(context.Background(), id); err != nil {
		t.Fatalf("put did not write the file: %v", err)
	}
	return put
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

func TestContextMemoryPutWritesFileAndRetainsSessionNote(t *testing.T) {
	r := cmRig(t)
	put := cmPut(t, r, cmA, cmPidA, map[string]any{
		"title": "CGO off", "abstract": "Builds need CGO off.", "body": "The host libc is too old for cgo.", "group": "g1",
	})
	if put["type"] != "context_put" {
		t.Fatalf("put %+v", put)
	}
	m := cmMemory(t, put)
	if m["queued"] != true || !slices.Equal(cmStrings(m["banks"]), []string{cmApp}) {
		t.Fatalf("memory %+v, want queued into %s", m, cmApp)
	}
	r.drain(t)
	got := cmRetainsFor(r, "CGO off")
	if len(got) != 1 {
		t.Fatalf("retains %+v, want one", got)
	}
	it := got[0]
	if it.Bank != cmApp || it.Strategy != "notes" {
		t.Errorf("retain bank %s strategy %q", it.Bank, it.Strategy)
	}
	if !strings.Contains(it.Content, "The host libc is too old for cgo.") {
		t.Errorf("content %q is not the note verbatim", it.Content)
	}
	for _, tag := range []string{"session:" + cmA, "group:g1", "issue:ABC-1", "kind:note"} {
		if !slices.Contains(it.Tags, tag) {
			t.Errorf("tags %v lack %s", it.Tags, tag)
		}
	}

	// A repo note for the session's own repository is retained too.
	own := cmMemory(t, cmPut(t, r, cmA, cmPidA, map[string]any{"title": "Own repo note", "repo": "owner/app"}))
	if own["queued"] != true {
		t.Errorf("own repo note: %+v", own)
	}
}

func TestContextMemoryPutBankRules(t *testing.T) {
	r := cmRig(t)
	cases := []struct {
		name    string
		caller  string
		pid     int
		params  map[string]any
		banks   []string
		skipped string
	}{
		{"session other repo", cmA, cmPidA, map[string]any{"title": "other repo", "repo": "Owner/Other"}, nil, "other_repo"},
		{"session host", cmA, cmPidA, map[string]any{"title": "session host", "ns": "host", "key": "host"}, nil, "host"},
		{"session no repo", cmN, cmPidN, map[string]any{"title": "no repo", "group": "g1"}, nil, "no_bank"},
		{"hidden helper", cmH, cmPidH, map[string]any{"title": "hidden", "group": "gh"}, nil, "hidden"},
		{"holder without identity", "", cmPidB, map[string]any{"title": "anonymous", "group": "g2"}, nil, "no_identity"},
		{"operator repo", "", scopeNoPID, map[string]any{"title": "operator repo", "repo": "Owner/App"}, []string{cmApp}, ""},
		{"operator host", "", scopeNoPID, map[string]any{"title": "operator host", "ns": "host", "key": "host"}, []string{memory.HostBank}, ""},
		{"operator group", "", scopeNoPID, map[string]any{"title": "operator group", "group": "g1"}, []string{cmApp, cmLib}, ""},
		{"operator group of hidden only", "", scopeNoPID, map[string]any{"title": "hidden group", "group": "gh"}, nil, "no_bank"},
		{"operator group nobody", "", scopeNoPID, map[string]any{"title": "nobody group", "group": "nobody"}, nil, "no_bank"},
	}
	for _, c := range cases {
		m := cmMemory(t, cmPut(t, r, c.caller, c.pid, c.params))
		if c.skipped != "" {
			if m["queued"] == true || m["skipped"] != c.skipped {
				t.Errorf("%s: memory %+v, want skipped %s", c.name, m, c.skipped)
			}
			continue
		}
		if m["queued"] != true || !slices.Equal(cmStrings(m["banks"]), c.banks) {
			t.Errorf("%s: memory %+v, want banks %v", c.name, m, c.banks)
		}
	}
	r.drain(t)

	for _, title := range []string{"other repo", "session host", "no repo", "hidden", "anonymous", "hidden group", "nobody group"} {
		if got := cmRetainsFor(r, title); len(got) != 0 {
			t.Errorf("%q reached the engine: %+v", title, got)
		}
	}
	if got := cmRetainsFor(r, "operator repo"); len(got) != 1 || got[0].Bank != cmApp || !slices.Equal(got[0].Tags, []string{"kind:note"}) {
		t.Errorf("operator repo retain %+v", got)
	}
	if got := cmRetainsFor(r, "operator host"); len(got) != 1 || got[0].Bank != memory.HostBank {
		t.Errorf("operator host retain %+v", got)
	}
	got := cmRetainsFor(r, "operator group")
	var banks []string
	for _, it := range got {
		banks = append(banks, it.Bank)
		if !slices.Contains(it.Tags, "group:g1") || !slices.Contains(it.Tags, "kind:note") || it.Strategy != "notes" {
			t.Errorf("operator group retain %+v", it)
		}
	}
	sort.Strings(banks)
	if !slices.Equal(banks, []string{cmApp, cmLib}) {
		t.Errorf("operator group retains went to %v", banks)
	}
}

func TestContextMemoryPutOffAndDown(t *testing.T) {
	srv, store := cmServer(t)
	put := cmOK(t, scopeCall(t, srv, cmA, cmPidA, "context.put", map[string]any{"title": "while off", "group": "g1"}))
	if _, ok := put["memory"]; ok {
		t.Errorf("memory off but the put reports memory: %+v", put)
	}
	if _, err := store.Get(context.Background(), put["id"].(string)); err != nil {
		t.Fatal(err)
	}

	r := cmRig(t)
	r.down()
	m := cmMemory(t, cmPut(t, r, cmA, cmPidA, map[string]any{"title": "while down", "group": "g1"}))
	if m["queued"] != true {
		t.Fatalf("put while the engine is down did not queue: %+v", m)
	}
	rows, err := r.b.QueueRows(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Bank != cmApp {
		t.Fatalf("queue %+v", rows)
	}
	if len(r.h.Retains()) != 0 {
		t.Fatal("a retain reached an unhealthy engine")
	}
}

func cmHits(t *testing.T, res map[string]any) []map[string]any {
	t.Helper()
	list, _ := res["hits"].([]any)
	out := make([]map[string]any, 0, len(list))
	for _, x := range list {
		out = append(out, x.(map[string]any))
	}
	return out
}

func TestContextMemoryFindSwitchesOnHealth(t *testing.T) {
	r := cmRig(t)
	stored, err := r.store.Put(context.Background(), domain.ContextEntry{
		Namespace: domain.ContextNSGroup, Key: "g1", Title: "Cookie host", Abstract: "Set the cookie on the API host.",
	})
	if err != nil {
		t.Fatal(err)
	}
	r.h.SetRecall(cmApp, memorytest.Result{ID: "m1", Text: "Set the session cookie on the API host, not on the SPA.",
		Type: "world", Score: 0.9, At: time.Now().Add(-2*time.Hour - time.Minute)})

	res := cmOK(t, scopeCall(t, r.srv, cmA, cmPidA, "context.find", map[string]any{"text": "cookie", "repo": "owner/other"}))
	if res["type"] != "context_find" || res["source"] != "memory" {
		t.Fatalf("find %+v, want source memory", res)
	}
	hits := cmHits(t, res)
	if len(hits) != 1 {
		t.Fatalf("hits %+v", hits)
	}
	h := hits[0]
	for _, k := range []string{"id", "type", "title", "abstract", "age", "status"} {
		if _, ok := h[k]; !ok {
			t.Errorf("hit has no %s: %+v", k, h)
		}
	}
	if h["id"] != "m1" || h["type"] != "fact" || h["status"] != "memory" || h["age"] != "2h" {
		t.Errorf("hit %+v", h)
	}
	if !strings.Contains(h["abstract"].(string), "not on the SPA") || h["title"] == "" {
		t.Errorf("hit text %+v", h)
	}
	for _, c := range r.h.Recalls() {
		if c.Bank != cmApp && c.Bank != memory.HostBank {
			t.Errorf("a session's find widened its scope to %s", c.Bank)
		}
		if c.Bank == cmApp && (!slices.Equal(c.Tags, []string{"group:g1"}) || c.TagsMatch != "all") {
			t.Errorf("find recall filter %+v", c)
		}
		if c.Query != "cookie" {
			t.Errorf("recall query %q", c.Query)
		}
	}

	// Operator with a repo reads memory; with only a group, the files.
	op := cmOK(t, scopeCall(t, r.srv, "", scopeNoPID, "context.find", map[string]any{"text": "cookie", "repo": "Owner/App"}))
	if op["source"] != "memory" {
		t.Errorf("operator repo find %+v", op)
	}
	opg := cmOK(t, scopeCall(t, r.srv, "", scopeNoPID, "context.find", map[string]any{"text": "cookie", "group": "g1"}))
	if opg["source"] != "files" {
		t.Errorf("operator group find %+v, want files", opg)
	}

	r.down()
	files := cmOK(t, scopeCall(t, r.srv, cmA, cmPidA, "context.find", map[string]any{"text": "cookie", "group": "g1"}))
	if files["source"] != "files" {
		t.Fatalf("find while down %+v, want files", files)
	}
	if hits := cmHits(t, files); len(hits) != 1 || hits[0]["id"] != stored.ID {
		t.Fatalf("files hits %+v, want %s", hits, stored.ID)
	}

	srv, store := cmServer(t)
	if _, err := store.Put(context.Background(), domain.ContextEntry{Namespace: domain.ContextNSGroup, Key: "g1", Title: "Cookie again"}); err != nil {
		t.Fatal(err)
	}
	off := cmOK(t, scopeCall(t, srv, cmA, cmPidA, "context.find", map[string]any{"text": "cookie", "group": "g1"}))
	if off["source"] != "files" || len(cmHits(t, off)) != 1 {
		t.Fatalf("find while off %+v", off)
	}
}

func TestContextMemoryFindBoundsHits(t *testing.T) {
	r := cmRig(t)
	long := strings.Repeat("word ", 800)
	var rs []memorytest.Result
	for i := 0; i < 5; i++ {
		rs = append(rs, memorytest.Result{ID: "m" + string(rune('a'+i)), Text: long, Type: "observation", Score: 0.5})
	}
	r.h.SetRecall(cmApp, rs...)
	res := cmOK(t, scopeCall(t, r.srv, cmA, cmPidA, "context.find", map[string]any{"text": "word", "limit": 2}))
	hits := cmHits(t, res)
	if res["source"] != "memory" || len(hits) != 2 {
		t.Fatalf("find %+v, want 2 memory hits", res)
	}
	for _, h := range hits {
		if h["type"] != "observation" {
			t.Errorf("type %v", h["type"])
		}
		if n := utf8.RuneCountInString(h["title"].(string)); n > 81 {
			t.Errorf("title is %d runes", n)
		}
		if n := utf8.RuneCountInString(h["abstract"].(string)); n > 1001 {
			t.Errorf("abstract is %d runes", n)
		}
		if strings.Contains(h["abstract"].(string), "\n") {
			t.Error("abstract is not one line")
		}
	}
}

func TestContextMemoryPackWithOverview(t *testing.T) {
	r := cmRig(t)
	r.h.SetPages(cmApp, memorytest.Page{ID: "p1", Name: "overview", Body: "A Go CLI that runs coding agents.\nBuild with make ci."})
	r.h.SetRecall(cmApp, memorytest.Result{ID: "m1", Text: "Tests need TMPDIR=/tmp for socket paths.", Score: 0.8})
	res := cmOK(t, scopeCall(t, r.srv, "", scopeNoPID, "context.pack", map[string]any{
		"repo": "Owner/App", "group": "g1", "task": "fix the login cookie", "issue": "ABC-1", "session": cmA,
	}))
	if res["type"] != "context_pack" || res["source"] != "memory" || res["file"] != ".aiman_memory.md" {
		t.Fatalf("pack %+v", res)
	}
	text := res["text"].(string)
	if !strings.HasPrefix(text, "# Memory\n") {
		t.Errorf("text does not start with # Memory: %q", text)
	}
	for _, want := range []string{"## Overview (owner/app)", "A Go CLI that runs coding agents.", "## Recalled", "- Tests need TMPDIR=/tmp for socket paths."} {
		if !strings.Contains(text, want) {
			t.Errorf("pack lacks %q:\n%s", want, text)
		}
	}
	if strings.Index(text, "## Overview") > strings.Index(text, "## Recalled") {
		t.Error("overview after recalled items")
	}
	var sawRepo bool
	for _, c := range r.h.Recalls() {
		if c.Query != "fix the login cookie" {
			t.Errorf("recall query %q, want the task", c.Query)
		}
		if c.Bank == cmApp {
			sawRepo = true
			if !slices.Equal(c.Tags, []string{"group:g1"}) || c.TagsMatch != "all" {
				t.Errorf("operator pack recall is not group-scoped: %+v", c)
			}
		}
	}
	if !sawRepo {
		t.Error("pack did not recall the repo bank")
	}

	// A session's pack uses its own scope.
	own := cmOK(t, scopeCall(t, r.srv, cmA, cmPidA, "context.pack", map[string]any{"task": "the cookie", "repo": "owner/other"}))
	if own["source"] != "memory" {
		t.Fatalf("session pack %+v", own)
	}
	for _, c := range r.h.Recalls() {
		if c.Bank != cmApp && c.Bank != memory.HostBank {
			t.Errorf("session pack recalled %s", c.Bank)
		}
	}
}

func TestContextMemoryPackBoundedByBudget(t *testing.T) {
	r := cmRig(t)
	r.h.SetPages(cmApp, memorytest.Page{ID: "p1", Name: "overview", Body: strings.Repeat("Overview line.\n", 400)})
	var rs []memorytest.Result
	for i := 0; i < 60; i++ {
		rs = append(rs, memorytest.Result{ID: "m" + strings.Repeat("x", i+1), Text: strings.Repeat("fact text ", 30), Score: 0.5})
	}
	r.h.SetRecall(cmApp, rs...)
	res := cmOK(t, scopeCall(t, r.srv, cmA, cmPidA, "context.pack", map[string]any{"task": "anything"}))
	text := res["text"].(string)
	if n := utf8.RuneCountInString(text); n > memory.DefaultRecallBudget*4 {
		t.Fatalf("pack is %d runes, over recall_budget*4 = %d", n, memory.DefaultRecallBudget*4)
	}
	if !strings.HasPrefix(text, "# Memory\n") {
		t.Errorf("pack does not start with # Memory: %q", text[:40])
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "Overview") && line != "Overview line." {
			t.Errorf("an overview line was cut mid-way: %q", line)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if strings.HasPrefix(line, "- ") && line != "- "+strings.TrimSpace(strings.Repeat("fact text ", 30)) {
			t.Errorf("a recalled line was cut mid-way: %q", line)
		}
	}
}

func TestContextMemoryPackWithoutOverview(t *testing.T) {
	for name, pages := range map[string][]memorytest.Page{
		"no page":    nil,
		"empty page": {{ID: "p1", Name: "overview", Body: "  "}},
		"other page": {{ID: "p2", Name: "notes", Body: "not the overview"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := cmRig(t)
			if pages != nil {
				r.h.SetPages(cmApp, pages...)
			}
			r.h.SetRecall(cmApp, memorytest.Result{ID: "m1", Text: "Use make ci before pushing.", Score: 0.7})
			res := cmOK(t, scopeCall(t, r.srv, cmA, cmPidA, "context.pack", map[string]any{"task": "push"}))
			text, _ := res["text"].(string)
			if res["source"] != "memory" || strings.Contains(text, "## Overview") || strings.Contains(text, "not the overview") {
				t.Fatalf("pack %+v", res)
			}
			if !strings.Contains(text, "- Use make ci before pushing.") {
				t.Fatalf("pack text %q", text)
			}
		})
	}
}

func TestContextMemoryPackFallsBackToFiles(t *testing.T) {
	r := cmRig(t)
	if _, err := r.store.Put(context.Background(), domain.ContextEntry{
		Namespace: domain.ContextNSGroup, Key: "g1", Title: "File note", Abstract: "From the files.",
	}); err != nil {
		t.Fatal(err)
	}
	check := func(label string, res map[string]any) {
		t.Helper()
		if res["source"] != "files" || res["file"] != ".aiman_context.md" || !strings.Contains(res["text"].(string), "From the files.") {
			t.Errorf("%s: pack %+v, want the files pack", label, res)
		}
	}
	// Memory up but empty: no page, no recall item.
	check("empty memory", cmOK(t, scopeCall(t, r.srv, "", scopeNoPID, "context.pack", map[string]any{"group": "g1", "repo": "Owner/App", "task": "x"})))
	// Operator with no repo.
	check("no repo", cmOK(t, scopeCall(t, r.srv, "", scopeNoPID, "context.pack", map[string]any{"group": "g1", "task": "x"})))
	r.h.SetRecall(cmApp, memorytest.Result{ID: "m1", Text: "memory fact", Score: 0.5})
	r.down()
	check("down", cmOK(t, scopeCall(t, r.srv, "", scopeNoPID, "context.pack", map[string]any{"group": "g1", "repo": "Owner/App", "task": "x"})))

	srv, store := cmServer(t)
	if _, err := store.Put(context.Background(), domain.ContextEntry{Namespace: domain.ContextNSGroup, Key: "g1", Title: "Off note", Abstract: "From the files."}); err != nil {
		t.Fatal(err)
	}
	check("off", cmOK(t, scopeCall(t, srv, "", scopeNoPID, "context.pack", map[string]any{"group": "g1", "repo": "Owner/App"})))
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
