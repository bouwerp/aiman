package server

// Acceptance tests for the shared-memory design (piece M2). Do not edit.
//
// Contract assumed (docs/specs/shared-memory.md 4.9 and 5):
//
//	func (s *Server) SetMemory(b *memory.Broker) // nil: memory is off
//
// SetMemory wires b.SetLedger to the session ledger (domain.MemoryLedger for
// operator calls) and b.SetRedactions to s.exactRedactions. Every memory.*
// method but memory.status answers unavailable with data.reason "off" while no
// broker is set, before any other check. Recall, reflect, pages and forget
// answer unavailable with data.reason "down" when the engine is not healthy;
// retain and retain_turns queue instead. CodeMemoryBudget is "memory_budget".
//
// Run: go test ./internal/server -run TestMemory

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/memory"
	"github.com/bouwerp/aiman/internal/memory/memorytest"
	"github.com/bouwerp/aiman/internal/ptyruntime"
	"github.com/bouwerp/aiman/internal/secretstore"
	"github.com/bouwerp/aiman/internal/transcript"

	_ "modernc.org/sqlite"
)

const (
	memA, memB, memH = "mem-a", "mem-b", "mem-h"
	memPidA          = 5101
	memPidB          = 5102
	memPidH          = 5103
	memBank          = "repo:owner__app"
)

type memTurns struct {
	mu    sync.Mutex
	items []transcript.Item
}

func (f *memTurns) Turns(_ context.Context, _ domain.Session, after memory.Cursor) ([]transcript.Item, memory.Cursor, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.items, memory.Cursor{Path: "/t/x.jsonl", Offset: after.Offset + int64(len(f.items))}, nil
}

type memRigT struct {
	srv   *Server
	b     *memory.Broker
	h     *memorytest.Hindsight
	turns *memTurns
	now   *time.Time
}

func memServer(t *testing.T) *Server {
	t.Helper()
	rows := []domain.Session{
		{ID: memA, Name: memA, Group: "g1", IssueKey: "ABC-1", RepoName: "Owner/App", TerminalName: memA,
			Backend: domain.BackendPTY, WorkingDirectory: "/w/a", WorktreePath: "/w/a"},
		{ID: memB, Name: memB, Group: "g2", RepoName: "Owner/App", TerminalName: memB,
			Backend: domain.BackendPTY, WorkingDirectory: "/w/b", WorktreePath: "/w/b"},
		{ID: memH, Name: memH, Group: "g1", RepoName: "Owner/App", TerminalName: memH, ParentID: memA,
			Role: domain.SessionRoleConsult, Backend: domain.BackendPTY, WorkingDirectory: "/tmp/c"},
	}
	srv, pty, _ := ptyServer(t, rows...)
	for _, id := range []string{memA, memB, memH} {
		pty.Add(ptyruntime.SessionInfo{ID: id, Name: id, Dir: "/w/" + id})
	}
	pids := map[int]string{memPidA: memA, memPidB: memB, memPidH: memH}
	srv.procInSession = func(pid int) bool { _, ok := pids[pid]; return ok }
	srv.sessionOfPID = func(pid int) (string, bool) { id, ok := pids[pid]; return id, ok }
	return srv
}

func memRig(t *testing.T, cfg memory.Config) *memRigT {
	t.Helper()
	srv := memServer(t)
	h := memorytest.New(t)
	db, err := sql.Open("sqlite", filepath.Join(shortTempDir(t), "mem.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.Local)
	turns := &memTurns{}
	b, err := memory.NewBroker(memory.Options{
		Client: memory.NewClient(h.URL(), h.Key, nil),
		DB:     db,
		Dir:    t.TempDir(),
		Config: cfg,
		Now:    func() time.Time { return now },
		LLM:    func() string { return "ok" },
		Turns:  turns,
	})
	if err != nil {
		t.Fatal(err)
	}
	srv.SetMemory(b)
	t.Cleanup(func() { h.Check(t) })
	return &memRigT{srv: srv, b: b, h: h, turns: turns, now: &now}
}

func (r *memRigT) drain(t *testing.T) {
	t.Helper()
	for i := 0; i < 8; i++ {
		if err := r.b.Drain(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

func memOK(t *testing.T, resp Response) map[string]any {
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

func memCode(t *testing.T, resp Response, code string) {
	t.Helper()
	if resp.Error == nil || resp.Error.Code != code {
		t.Fatalf("got %+v / %+v, want %s", resp.Error, resp.Result, code)
	}
}

func memReason(t *testing.T, resp Response, reason string) {
	t.Helper()
	memCode(t, resp, CodeUnavailable)
	raw, _ := json.Marshal(resp.Error.Data)
	if !strings.Contains(string(raw), `"reason":"`+reason+`"`) {
		t.Fatalf("data %s, want reason %s", raw, reason)
	}
}

func memLedger(t *testing.T, srv *Server, id string) []domain.SessionEvent {
	t.Helper()
	lister, ok := srv.repo.(sessionEventLister)
	if !ok {
		t.Fatal("repository has no ledger")
	}
	rows, err := lister.ListSessionEvents(context.Background(), id, 0, 500)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func memProse(n int) string {
	return strings.Repeat("the build needs CGO off on the host because of the old libc ", n/60+1)[:n]
}

func TestMemoryRPCsUnavailableWhenOff(t *testing.T) {
	srv := memServer(t)
	for method, params := range map[string]map[string]any{
		"memory.recall":  {"query": "q"},
		"memory.retain":  {"text": "x", "host": true},
		"memory.reflect": {"question": "why?"},
		"memory.pages":   {},
		"memory.forget":  {"bank": memBank, "id": "m1"},
	} {
		memReason(t, scopeCall(t, srv, "", scopeNoPID, method, params), "off")
		memReason(t, scopeCall(t, srv, memA, memPidA, method, params), "off")
	}
	memReason(t, scopeCall(t, srv, "", memPidA, "memory.retain_turns", map[string]any{}), "off")
	st := memOK(t, scopeCall(t, srv, "", scopeNoPID, "memory.status", nil))
	if st["type"] != "memory_status" || st["enabled"] != false {
		t.Fatalf("status while off: %+v", st)
	}
}

func TestMemoryResultShapes(t *testing.T) {
	r := memRig(t, memory.Config{})
	r.h.SetRecall(memBank, memorytest.Result{ID: "m1", Text: "use make ci", Score: 0.9})
	r.h.SetPages(memBank, memorytest.Page{ID: "p-1", Name: "overview", Body: "Overview body"})
	r.h.SetReflect("Because.", "m1")

	rec := memOK(t, scopeCall(t, r.srv, memA, memPidA, "memory.recall", map[string]any{"query": "how to build"}))
	if rec["type"] != "memory_recall" || !strings.HasPrefix(rec["text"].(string), "[aiman] memory:") {
		t.Fatalf("recall %+v", rec)
	}
	for _, k := range []string{"banks", "items", "truncated"} {
		if _, ok := rec[k]; !ok {
			t.Errorf("recall result has no %s", k)
		}
	}
	items, _ := rec["items"].([]any)
	if len(items) == 0 {
		t.Fatal("no items")
	}
	item := items[0].(map[string]any)
	for _, k := range []string{"id", "bank", "type", "text", "score"} {
		if _, ok := item[k]; !ok {
			t.Errorf("item has no %s: %+v", k, item)
		}
	}

	ret := memOK(t, scopeCall(t, r.srv, memA, memPidA, "memory.retain", map[string]any{"text": "a durable note"}))
	if ret["type"] != "memory_retain" || ret["queued"] != true || ret["op"] == nil {
		t.Fatalf("retain %+v", ret)
	}
	if banks, _ := ret["banks"].([]any); len(banks) != 1 || banks[0] != memBank {
		t.Fatalf("retain banks %+v", ret["banks"])
	}

	pages := memOK(t, scopeCall(t, r.srv, memA, memPidA, "memory.pages", map[string]any{}))
	if pages["type"] != "memory_pages" {
		t.Fatalf("pages %+v", pages)
	}
	page := memOK(t, scopeCall(t, r.srv, memA, memPidA, "memory.pages", map[string]any{"page": "overview"}))
	if page["type"] != "memory_page" || page["page"].(map[string]any)["text"] != "Overview body" {
		t.Fatalf("page %+v", page)
	}

	ref := memOK(t, scopeCall(t, r.srv, memA, memPidA, "memory.reflect", map[string]any{"question": "why?"}))
	if ref["type"] != "memory_reflect" || ref["answer"] != "Because." {
		t.Fatalf("reflect %+v", ref)
	}

	st := memOK(t, scopeCall(t, r.srv, "", scopeNoPID, "memory.status", nil))
	for _, k := range []string{"enabled", "engine", "llm", "queue", "today", "banks", "recall_failed_24h"} {
		if _, ok := st[k]; !ok {
			t.Errorf("status has no %s", k)
		}
	}
	if st["type"] != "memory_status" || st["enabled"] != true || st["engine"].(map[string]any)["healthy"] != true {
		t.Fatalf("status %+v", st)
	}
}

func TestMemoryRecallForcesScopeIgnoringCallerFilters(t *testing.T) {
	r := memRig(t, memory.Config{})
	memOK(t, scopeCall(t, r.srv, memA, memPidA, "memory.recall", map[string]any{
		"query": "q", "tags": []string{"group:g2"}, "tags_match": "any", "bank": "repo:owner__other", "banks": []string{"host"},
	}))
	calls := r.h.Recalls()
	if len(calls) == 0 {
		t.Fatal("no recall reached the engine")
	}
	for _, c := range calls {
		if c.Bank != memBank && c.Bank != memory.HostBank {
			t.Errorf("caller chose bank %s", c.Bank)
		}
		if c.Bank == memBank && (len(c.Tags) != 1 || c.Tags[0] != "group:g1" || c.TagsMatch != "all") {
			t.Errorf("caller's filter used: %+v", c)
		}
	}
}

func TestMemoryRepoHostAndForgetNeedOperator(t *testing.T) {
	r := memRig(t, memory.Config{})
	r.h.SetRecall(memBank, memorytest.Result{ID: "m1", Text: "stale"})
	memCode(t, scopeCall(t, r.srv, memA, memPidA, "memory.recall", map[string]any{"query": "q", "repo": "owner/other"}), CodeNeedsOperator)
	memCode(t, scopeCall(t, r.srv, memA, memPidA, "memory.retain", map[string]any{"text": "x", "host": true}), CodeNeedsOperator)
	memCode(t, scopeCall(t, r.srv, memA, memPidA, "memory.retain", map[string]any{"text": "x", "repo": "owner/other"}), CodeNeedsOperator)
	memCode(t, scopeCall(t, r.srv, memA, memPidA, "memory.pages", map[string]any{"repo": "owner/other"}), CodeNeedsOperator)
	memCode(t, scopeCall(t, r.srv, memA, memPidA, "memory.reflect", map[string]any{"question": "q", "repo": "owner/other"}), CodeNeedsOperator)
	memCode(t, scopeCall(t, r.srv, memA, memPidA, "memory.forget", map[string]any{"bank": memBank, "id": "m1"}), CodeNeedsOperator)
	// A holder process that names no caller is still a session.
	memCode(t, scopeCall(t, r.srv, "", memPidB, "memory.forget", map[string]any{"bank": memBank, "id": "m1"}), CodeNeedsOperator)
	if len(r.h.Invalidated()) != 0 {
		t.Fatal("a session's forget reached the engine")
	}

	memCode(t, scopeCall(t, r.srv, "", scopeNoPID, "memory.forget", map[string]any{"bank": memBank, "id": "nope"}), CodeNotFound)
	memCode(t, scopeCall(t, r.srv, "", scopeNoPID, "memory.forget", map[string]any{"id": "m1"}), CodeInvalidParams)
	got := memOK(t, scopeCall(t, r.srv, "", scopeNoPID, "memory.forget", map[string]any{"bank": memBank, "id": "m1"}))
	if got["type"] != "memory_forgotten" || got["id"] != "m1" {
		t.Fatalf("forget %+v", got)
	}
	memOK(t, scopeCall(t, r.srv, "", scopeNoPID, "memory.recall", map[string]any{"query": "q", "repo": "Owner/App"}))
	memOK(t, scopeCall(t, r.srv, "", scopeNoPID, "memory.retain", map[string]any{"text": "operator prefers terse", "host": true}))
}

func TestMemoryRetainTurnsOnlyFromSessionItself(t *testing.T) {
	r := memRig(t, memory.Config{})
	r.turns.items = []transcript.Item{{ID: "1", Kind: transcript.KindAssistant, Text: memProse(400)}}
	// The operator, with no holder process, is not the session.
	memCode(t, scopeCall(t, r.srv, "", scopeNoPID, "memory.retain_turns", map[string]any{"session": memA}), CodeSessionScope)
	// Session b's process naming a.
	memCode(t, scopeCall(t, r.srv, memA, memPidB, "memory.retain_turns", map[string]any{}), CodeSessionScope)
	memCode(t, scopeCall(t, r.srv, "", memPidB, "memory.retain_turns", map[string]any{"session": memA}), CodeSessionScope)
	if rows, _ := r.b.QueueRows(context.Background()); len(rows) != 0 {
		t.Fatalf("queued from another session: %+v", rows)
	}
	memCode(t, scopeCall(t, r.srv, memA, memPidA, "memory.retain_turns", map[string]any{"event": "bogus"}), CodeInvalidParams)

	got := memOK(t, scopeCall(t, r.srv, memA, memPidA, "memory.retain_turns", map[string]any{"event": "session_end"}))
	if got["type"] != "memory_retain" || got["queued"] != true {
		t.Fatalf("own retain_turns %+v", got)
	}
	got = memOK(t, scopeCall(t, r.srv, "", memPidA, "memory.retain_turns", map[string]any{"session": memA}))
	if got["queued"] != false || got["skipped"] != "interval" {
		t.Fatalf("second retain_turns inside the interval %+v", got)
	}
	r.drain(t)
	ret := r.h.Retains()
	if len(ret) != 1 || ret[0].DocumentID != "session:"+memA || ret[0].UpdateMode != "append" {
		t.Fatalf("retains %+v", ret)
	}
}

func TestMemoryHiddenSessionRetainRefused(t *testing.T) {
	r := memRig(t, memory.Config{})
	r.turns.items = []transcript.Item{{ID: "1", Kind: transcript.KindAssistant, Text: memProse(400)}}
	resp := scopeCall(t, r.srv, memH, memPidH, "memory.retain", map[string]any{"text": "a helper's fact"})
	memCode(t, resp, CodeSessionScope)
	if !strings.Contains(resp.Error.Message, "hidden sessions do not retain") {
		t.Fatalf("message %q", resp.Error.Message)
	}
	memCode(t, scopeCall(t, r.srv, memH, memPidH, "memory.retain_turns", map[string]any{"event": "session_end"}), CodeSessionScope)
	// The helper reads its parent's scope.
	memOK(t, scopeCall(t, r.srv, memH, memPidH, "memory.recall", map[string]any{"query": "q"}))
	for _, c := range r.h.Recalls() {
		if c.Bank == memBank && (len(c.Tags) != 1 || c.Tags[0] != "group:g1") {
			t.Errorf("helper recall filter %+v", c)
		}
	}
}

func TestMemoryDownIsUnavailableForReadsButRetainQueues(t *testing.T) {
	r := memRig(t, memory.Config{})
	r.h.SetHealthy(false)
	memReason(t, scopeCall(t, r.srv, memA, memPidA, "memory.recall", map[string]any{"query": "q"}), "down")
	memReason(t, scopeCall(t, r.srv, memA, memPidA, "memory.pages", map[string]any{}), "down")
	memReason(t, scopeCall(t, r.srv, memA, memPidA, "memory.reflect", map[string]any{"question": "q"}), "down")
	memReason(t, scopeCall(t, r.srv, "", scopeNoPID, "memory.forget", map[string]any{"bank": memBank, "id": "m1"}), "down")
	got := memOK(t, scopeCall(t, r.srv, memA, memPidA, "memory.retain", map[string]any{"text": "kept for later"}))
	if got["queued"] != true {
		t.Fatalf("retain while down %+v", got)
	}
	st := memOK(t, scopeCall(t, r.srv, "", scopeNoPID, "memory.status", nil))
	if st["engine"].(map[string]any)["healthy"] != false {
		t.Fatalf("status %+v", st)
	}
	var failed int
	for _, ev := range memLedger(t, r.srv, memA) {
		if ev.Kind == domain.EventMemoryRecallFailed {
			failed++
			if !strings.Contains(string(ev.Payload), `"reason":"down"`) {
				t.Errorf("payload %s", ev.Payload)
			}
		}
	}
	if failed != 1 {
		t.Fatalf("memory.recall_failed rows: %d", failed)
	}
}

func TestMemoryRetainBoundsAndBudgetCode(t *testing.T) {
	r := memRig(t, memory.Config{DailyRetainTokens: 1000})
	memCode(t, scopeCall(t, r.srv, memA, memPidA, "memory.retain", map[string]any{"text": ""}), CodeInvalidParams)
	memCode(t, scopeCall(t, r.srv, memA, memPidA, "memory.retain", map[string]any{"text": strings.Repeat("x", 16<<10+1)}), CodeInvalidParams)
	memCode(t, scopeCall(t, r.srv, memA, memPidA, "memory.recall", map[string]any{}), CodeInvalidParams)
	r.h.AddBank(memBank)
	r.h.SetLLM(memBank, memorytest.Bucket{Time: r.now.Add(-time.Hour), Tokens: 1500})
	memCode(t, scopeCall(t, r.srv, memA, memPidA, "memory.reflect", map[string]any{"question": "why?"}), CodeMemoryBudget)
	if CodeMemoryBudget != "memory_budget" {
		t.Fatalf("CodeMemoryBudget = %q", CodeMemoryBudget)
	}
}

func TestMemorySecretValuesNeverReachTheEngine(t *testing.T) {
	r := memRig(t, memory.Config{})
	store := secretstore.New(t.TempDir())
	r.srv.SetSecretStore(store)
	const val = "zq-very-private-token-9876"
	if _, err := store.Set(memA, "API_TOKEN", []byte(val), 0, "test"); err != nil {
		t.Fatal(err)
	}
	memOK(t, scopeCall(t, r.srv, memA, memPidA, "memory.retain", map[string]any{"text": "the deploy token is " + val}))
	r.turns.items = []transcript.Item{{ID: "1", Kind: transcript.KindAssistant, Text: memProse(300) + " token " + val}}
	memOK(t, scopeCall(t, r.srv, memA, memPidA, "memory.retain_turns", map[string]any{"event": "pre_compact"}))
	r.drain(t)
	got := r.h.Retains()
	if len(got) != 2 {
		t.Fatalf("retains %+v", got)
	}
	for _, g := range got {
		if strings.Contains(g.Content, val) {
			t.Fatalf("secret reached the engine: %q", g.Content)
		}
	}
}

func TestMemoryLedgerNeverHoldsText(t *testing.T) {
	r := memRig(t, memory.Config{})
	const (
		noteText = "distinct-note-text-about-flags"
		hostText = "distinct-host-text-about-style"
		query    = "distinct-query-text-about-ci"
	)
	r.turns.items = []transcript.Item{{ID: "1", Kind: transcript.KindAssistant, Text: memProse(300) + " distinct-turn-text"}}
	memOK(t, scopeCall(t, r.srv, memA, memPidA, "memory.retain", map[string]any{"text": noteText}))
	memOK(t, scopeCall(t, r.srv, memA, memPidA, "memory.retain_turns", map[string]any{"event": "session_end"}))
	memOK(t, scopeCall(t, r.srv, "", scopeNoPID, "memory.retain", map[string]any{"text": hostText, "host": true}))
	r.drain(t)
	memOK(t, scopeCall(t, r.srv, memA, memPidA, "memory.recall", map[string]any{"query": query}))
	r.h.SetRecall(memBank, memorytest.Result{ID: "m9", Text: "x"})
	memOK(t, scopeCall(t, r.srv, "", scopeNoPID, "memory.forget", map[string]any{"bank": memBank, "id": "m9"}))
	r.h.SetHealthy(false)
	*r.now = r.now.Add(time.Minute)
	scopeCall(t, r.srv, memA, memPidA, "memory.recall", map[string]any{"query": query})

	kinds := map[domain.EventKind]int{}
	for _, id := range []string{memA, domain.MemoryLedger} {
		for _, ev := range memLedger(t, r.srv, id) {
			if !strings.HasPrefix(string(ev.Kind), "memory.") {
				continue
			}
			kinds[ev.Kind]++
			p := string(ev.Payload)
			for _, bad := range []string{noteText, hostText, query, "distinct-turn-text", r.h.Key} {
				if strings.Contains(p, bad) {
					t.Errorf("%s on %s holds %q: %s", ev.Kind, id, bad, p)
				}
			}
		}
	}
	if kinds[domain.EventMemoryRetained] != 3 || kinds[domain.EventMemoryForgotten] != 1 || kinds[domain.EventMemoryRecallFailed] != 1 {
		t.Fatalf("ledger kinds %v", kinds)
	}
	var onMemoryLedger bool
	for _, ev := range memLedger(t, r.srv, domain.MemoryLedger) {
		if ev.Kind == domain.EventMemoryRetained {
			onMemoryLedger = true
		}
	}
	if !onMemoryLedger || domain.MemoryLedger != "memory" {
		t.Fatal("the operator's retain is not on the memory ledger")
	}
}
