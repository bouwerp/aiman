// Acceptance tests for memory-notes piece P2. Do not edit.
//
// Contract: docs/specs/memory-notes.md sections 3, 5, 7, 8, 9, 12, 18 and
// 22.3. TestOpenAPIListsEveryMethodAndEvent (openapi_spec_test.go) must also
// pass with the context methods of section 12.
//
// Run: go test ./internal/server -run 'TestContextPutStamps|TestContextPutScope|TestGroupMapsToRepo|TestSupersedeRules|TestNoteTaint|TestTaintPropagates|TestNoteAnchor|TestStaleToCold|TestJanitorTierMoves|TestUseResetsTTL|TestContextPin|TestContextVote|TestContextForget|TestContextPackFromPID|TestContextImport|TestContextStatsTiers'

package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/ptyruntime"
	"github.com/bouwerp/aiman/internal/todo"
)

const (
	mnsA  = "na11" // owner/app, group g1, issue ABC-1
	mnsB  = "nb22" // owner/other, group g2
	mnsH  = "nh33" // consult of A
	mnsF  = "nf44" // fixer of A
	mnsG  = "ng55" // no repo, group g1
	mnsN  = "nn66" // no repo, no group
	mnsW  = "nw77" // workspace owner/app + owner/lib
	mnsR  = "nr88" // review session on owner/app
	mnsC  = "nc99" // second clean owner/app session
	mnsUn = 4242   // a holder PID with no known session
)

var mnsPIDs = map[string]int{mnsA: 1001, mnsB: 1002, mnsH: 1003, mnsF: 1004, mnsG: 1005, mnsN: 1006, mnsW: 1007, mnsR: 1008, mnsC: 1009}

// mnsScanner is a NoteTaintScanner scripted per session.
type mnsScanner struct {
	mu    sync.Mutex
	plan  map[string][]TaintScan
	errs  map[string]error
	calls []string // "<session> <path> <offset>"
}

func (f *mnsScanner) Scan(_ context.Context, sess domain.Session, path string, offset int64) (TaintScan, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, sess.ID+" "+path+" "+itoa64(offset))
	if err := f.errs[sess.ID]; err != nil {
		return TaintScan{}, err
	}
	if p := f.plan[sess.ID]; len(p) > 0 {
		f.plan[sess.ID] = p[1:]
		return p[0], nil
	}
	return TaintScan{Supported: true, Path: path, Offset: offset}, nil
}

func itoa64(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// mnsGit is an AnchorGit with fixed answers.
type mnsGit struct {
	mu        sync.Mutex
	heads     map[string]string
	notAnc    map[string]bool // sha -> not an ancestor
	gonePaths map[string]bool
	goneSyms  map[string]bool
	changed   []string
	calls     []string
}

func newMnsGit() *mnsGit {
	return &mnsGit{heads: map[string]string{}, notAnc: map[string]bool{}, gonePaths: map[string]bool{}, goneSyms: map[string]bool{}}
}

func (g *mnsGit) log(s string) {
	g.mu.Lock()
	g.calls = append(g.calls, s)
	g.mu.Unlock()
}

func (g *mnsGit) Head(_ context.Context, dir string) (string, error) {
	g.log("head " + dir)
	g.mu.Lock()
	defer g.mu.Unlock()
	if h, ok := g.heads[dir]; ok {
		return h, nil
	}
	return "deadbeef", nil
}

func (g *mnsGit) IsAncestor(_ context.Context, dir, sha, ref string) (bool, error) {
	g.log("ancestor " + sha + " " + ref)
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.notAnc[sha], nil
}

func (g *mnsGit) MergeBase(_ context.Context, dir, a, b string) (string, error) {
	g.log("merge-base " + a + " " + b)
	return "base", nil
}

func (g *mnsGit) PathExists(_ context.Context, dir, ref, path string) (bool, error) {
	g.log("path " + path)
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.gonePaths[path], nil
}

func (g *mnsGit) SymbolFound(_ context.Context, dir, ref, symbol string) (bool, error) {
	g.log("symbol " + symbol)
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.goneSyms[symbol], nil
}

func (g *mnsGit) ChangedPaths(_ context.Context, dir, base, ref string, paths []string) ([]string, error) {
	g.log("changed " + base + " " + ref)
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.changed, nil
}

type mnsRigT struct {
	srv   *Server
	notes *contextstore.Notes
	scan  *mnsScanner
	git   *mnsGit
	now   time.Time
	home  string
	pids  map[int]string
}

func (r *mnsRigT) advance(d time.Duration) { r.now = r.now.Add(d) }

func mnsRows(extra ...domain.Session) []domain.Session {
	pty := func(s domain.Session) domain.Session {
		s.Name, s.TerminalName, s.Backend = s.ID, s.ID, domain.BackendPTY
		if s.WorkingDirectory == "" {
			s.WorkingDirectory = "/w/" + s.ID
		}
		return s
	}
	rows := []domain.Session{
		pty(domain.Session{ID: mnsA, Group: "g1", IssueKey: "ABC-1", RepoName: "Owner/App", AgentName: "claude", LaunchModel: "fable", WorktreePath: "/w/" + mnsA}),
		pty(domain.Session{ID: mnsB, Group: "g2", RepoName: "Owner/Other", AgentName: "codex", WorktreePath: "/w/" + mnsB}),
		pty(domain.Session{ID: mnsH, Group: "g1", RepoName: "Owner/App", ParentID: mnsA, Role: domain.SessionRoleConsult, AgentName: "claude"}),
		pty(domain.Session{ID: mnsF, Group: "g1", RepoName: "Owner/App", ParentID: mnsA, Role: domain.SessionRoleFixer, FixPR: "owner/app#7", AgentName: "claude"}),
		pty(domain.Session{ID: mnsG, Group: "g1", AgentName: "claude"}),
		pty(domain.Session{ID: mnsN, AgentName: "claude"}),
		pty(domain.Session{ID: mnsW, Group: "g1", AgentName: "claude", WorkingDirectory: "/w/ws", WorktreePath: "/w/ws"}),
		pty(domain.Session{ID: mnsR, Group: "g1", RepoName: "Owner/App", ReviewPR: "owner/app#9", AgentName: "claude"}),
		pty(domain.Session{ID: mnsC, Group: "g1", RepoName: "Owner/App", AgentName: "pi", AgentModel: "anthropic/claude-opus-5-5", WorktreePath: "/w/" + mnsC}),
	}
	for _, e := range extra {
		rows = append(rows, pty(e))
	}
	return rows
}

func mnsRig(t *testing.T, tiers contextstore.TierConfig, extra ...domain.Session) *mnsRigT {
	t.Helper()
	rows := mnsRows(extra...)
	srv, pty, _ := ptyServer(t, rows...)
	pids := map[int]string{}
	for i, row := range rows {
		pid, ok := mnsPIDs[row.ID]
		if !ok {
			pid = 2000 + i
			mnsPIDs[row.ID] = pid
		}
		pids[pid] = row.ID
		pty.Add(ptyruntime.SessionInfo{ID: row.ID, Name: row.ID, Dir: row.WorkingDirectory})
	}
	if rs, ok := srv.repo.(interface {
		SetSessionRepos(ctx context.Context, sessionID string, members []domain.SessionRepo) error
	}); ok {
		if err := rs.SetSessionRepos(context.Background(), mnsW, []domain.SessionRepo{
			{Repo: "Owner/App", Branch: "ws", WorktreePath: "/w/ws/app", Ord: 0},
			{Repo: "Owner/Lib", Branch: "ws", WorktreePath: "/w/ws/lib", Ord: 1},
		}); err != nil {
			t.Fatal(err)
		}
	} else {
		t.Fatal("repository cannot store workspace members")
	}
	srv.procInSession = func(pid int) bool { _, ok := pids[pid]; return ok || pid == mnsUn }
	srv.sessionOfPID = func(pid int) (string, bool) { id, ok := pids[pid]; return id, ok }
	srv.EnableTodos(todo.NewFiles(t.TempDir()), &fakeSteerStore{})

	dir := shortTempDir(t)
	db, err := sql.Open("sqlite", filepath.Join(dir, "notes.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	r := &mnsRigT{srv: srv, scan: &mnsScanner{plan: map[string][]TaintScan{}, errs: map[string]error{}}, git: newMnsGit(),
		now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC), home: t.TempDir(), pids: pids}
	notes, err := contextstore.OpenNotes(context.Background(), contextstore.NotesOptions{
		Root: filepath.Join(dir, "context"), DB: db, Reader: db, Now: func() time.Time { return r.now }, Tiers: tiers,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.notes = notes
	srv.SetNotes(notes)
	srv.SetContextHome(r.home)
	srv.SetMemoryInjection(true)
	srv.SetNoteTaintScanner(r.scan)
	srv.SetAnchorGit(r.git, func(repo string) string { return "/clones/" + repo })
	return r
}

// call runs method as session id, or as the operator when id is "".
func (r *mnsRigT) call(t *testing.T, id, method string, params map[string]any) Response {
	t.Helper()
	pid := scopeNoPID
	if id != "" {
		pid = mnsPIDs[id]
	}
	return scopeCall(t, r.srv, "", pid, method, params)
}

func (r *mnsRigT) ok(t *testing.T, id, method string, params map[string]any, out any) {
	t.Helper()
	resp := r.call(t, id, method, params)
	if resp.Error != nil {
		t.Fatalf("%s as %q: %s %s", method, id, resp.Error.Code, resp.Error.Message)
	}
	if out == nil {
		return
	}
	b, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatal(err)
	}
}

func (r *mnsRigT) code(t *testing.T, id, method string, params map[string]any) string {
	t.Helper()
	resp := r.call(t, id, method, params)
	if resp.Error == nil {
		return ""
	}
	return resp.Error.Code
}

type mnsPutAnswer struct {
	Type       string   `json:"type"`
	ID         string   `json:"id"`
	Tier       string   `json:"tier"`
	Taint      string   `json:"taint"`
	Redactions int      `json:"redactions"`
	Dedup      bool     `json:"dedup"`
	Superseded string   `json:"superseded"`
	Similar    []string `json:"similar"`
	Note       struct {
		ID    string   `json:"id"`
		NS    string   `json:"ns"`
		Key   string   `json:"key"`
		Title string   `json:"title"`
		Body  string   `json:"body"`
		Paths []string `json:"paths"`
		Issue string   `json:"issue"`
	} `json:"note"`
}

func (r *mnsRigT) put(t *testing.T, id string, params map[string]any) mnsPutAnswer {
	t.Helper()
	if _, ok := params["type"]; !ok {
		params["type"] = "fact"
	}
	var out mnsPutAnswer
	r.ok(t, id, "context.put", params, &out)
	if out.Type != "context_put" || out.ID == "" {
		t.Fatalf("put answer = %+v", out)
	}
	return out
}

type mnsProv struct {
	Session      string   `json:"session"`
	Vendor       string   `json:"vendor"`
	Model        string   `json:"model"`
	Repo         string   `json:"repo"`
	SHA          string   `json:"sha"`
	Group        string   `json:"group"`
	Source       string   `json:"source"`
	Taint        string   `json:"taint"`
	TaintReasons []string `json:"taint_reasons"`
	State        string   `json:"state"`
	Hash         string   `json:"hash"`
}

type mnsTier struct {
	Bank     string    `json:"bank"`
	Tier     string    `json:"tier"`
	TTLUntil time.Time `json:"ttl_until"`
	Uses     int       `json:"uses"`
	Pinned   bool      `json:"pinned"`
}

type mnsNoteAnswer struct {
	Type string `json:"type"`
	Note struct {
		ID    string `json:"id"`
		Key   string `json:"key"`
		Body  string `json:"body"`
		Issue string `json:"issue"`
	} `json:"note"`
	Provenance mnsProv `json:"provenance"`
	Tier       mnsTier `json:"tier"`
	Anchors    struct {
		State string `json:"state"`
	} `json:"anchors"`
}

// get reads a note as the operator, which is never a use.
func (r *mnsRigT) get(t *testing.T, id string) mnsNoteAnswer {
	t.Helper()
	var out mnsNoteAnswer
	r.ok(t, "", "context.get", map[string]any{"id": id}, &out)
	if out.Type != "context_note" {
		t.Fatalf("get answer type %q", out.Type)
	}
	return out
}

func (r *mnsRigT) ledger(t *testing.T, id string) []domain.SessionEvent {
	t.Helper()
	l, ok := r.srv.repo.(interface {
		ListSessionEvents(ctx context.Context, sessionID string, sinceSeq int64, limit int) ([]domain.SessionEvent, error)
	})
	if !ok {
		t.Fatal("repository has no ledger")
	}
	ev, err := l.ListSessionEvents(context.Background(), id, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return ev
}

func mnsKinds(ev []domain.SessionEvent, kind domain.EventKind) []domain.SessionEvent {
	var out []domain.SessionEvent
	for _, e := range ev {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

func mnsEq[T comparable](t *testing.T, what string, got, want T) {
	t.Helper()
	if got != want {
		t.Errorf("%s = %v, want %v", what, got, want)
	}
}

func TestContextPutStamps(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{})
	token := "ghp_" + strings.Repeat("A", 36)
	put := r.put(t, mnsA, map[string]any{
		"type": "feedback", "title": "Never use ssh -f", "body": "The child gets SIGHUP. Token " + token,
		"paths": []string{"internal/infra/ssh/manager.go"}, "symbols": []string{"Manager.Execute"},
		"session": mnsB, "source": "operator", "tier": "hot",
	})
	mnsEq(t, "tier", put.Tier, "warm")
	mnsEq(t, "taint", put.Taint, "clean")
	mnsEq(t, "redactions", put.Redactions, 1)
	if strings.Contains(put.Note.Body, token) {
		t.Error("token stored in the body")
	}
	mnsEq(t, "note.ns", put.Note.NS, "repo")
	mnsEq(t, "note.key", put.Note.Key, "owner/app")
	mnsEq(t, "note.issue (from session)", put.Note.Issue, "ABC-1")

	got := r.get(t, put.ID)
	p := got.Provenance
	mnsEq(t, "session", p.Session, mnsA)
	mnsEq(t, "vendor", p.Vendor, "claude")
	mnsEq(t, "model", p.Model, "fable")
	mnsEq(t, "repo", p.Repo, "owner/app")
	mnsEq(t, "sha", p.SHA, "deadbeef")
	mnsEq(t, "group", p.Group, "g1")
	mnsEq(t, "source", p.Source, "agent")
	mnsEq(t, "state", p.State, "active")
	mnsEq(t, "bank", got.Tier.Bank, "repo:owner__app")

	// Model falls back to AgentModel; vendor is the agent's base.
	pc := r.get(t, r.put(t, mnsC, map[string]any{"title": "pi note", "body": "b"}).ID).Provenance
	mnsEq(t, "pi vendor", pc.Vendor, "pi")
	mnsEq(t, "pi model", pc.Model, "anthropic/claude-opus-5-5")

	// Size limits for a session.
	long := strings.Repeat("t", 101)
	mnsEq(t, "title 101 runes", r.code(t, mnsA, "context.put", map[string]any{"type": "fact", "title": long, "body": "b"}), CodeInvalidParams)
	mnsEq(t, "body 2049 bytes", r.code(t, mnsA, "context.put", map[string]any{"type": "fact", "title": "t", "body": strings.Repeat("b", 2049)}), CodeInvalidParams)
	mnsEq(t, "nine paths", r.code(t, mnsA, "context.put", map[string]any{"type": "fact", "title": "t", "body": "b", "paths": []string{"a", "b", "c", "d", "e", "f", "g", "h", "i"}}), CodeInvalidParams)
	mnsEq(t, "absolute path", r.code(t, mnsA, "context.put", map[string]any{"type": "fact", "title": "t", "body": "b", "paths": []string{"/etc/x"}}), CodeInvalidParams)
	mnsEq(t, "bad type", r.code(t, mnsA, "context.put", map[string]any{"type": "gossip", "title": "t", "body": "b"}), CodeInvalidParams)

	// The operator: any namespace, larger body, source operator, chosen tier.
	op := r.put(t, "", map[string]any{"ns": "host", "key": "host", "title": long, "body": strings.Repeat("b", 16384), "tier": "hot"})
	mnsEq(t, "operator tier", op.Tier, "hot")
	po := r.get(t, op.ID).Provenance
	mnsEq(t, "operator source", po.Source, "operator")
	mnsEq(t, "operator taint", po.Taint, "clean")
	mnsEq(t, "operator body 16385", r.code(t, "", "context.put", map[string]any{"type": "fact", "ns": "host", "key": "host", "title": "t", "body": strings.Repeat("b", 16385)}), CodeInvalidParams)

	// A device write.
	dv := r.put(t, "", map[string]any{"ns": "repo", "key": "owner/app", "title": "from phone", "body": "b", "source": "device"})
	mnsEq(t, "device source", r.get(t, dv.ID).Provenance.Source, "device")
	mnsEq(t, "device tier", dv.Tier, "warm")
}

func TestContextPutScope(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{})
	body := func(extra map[string]any) map[string]any {
		m := map[string]any{"type": "fact", "title": "scope", "body": "b"}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	cases := []struct {
		name   string
		caller string
		pid    int
		params map[string]any
		code   string
	}{
		{"hidden helper", mnsH, 0, body(nil), CodeSessionScope},
		{"fixer", mnsF, 0, body(nil), CodeSessionScope},
		{"other repo", mnsA, 0, body(map[string]any{"repo": "owner/lib"}), CodeSessionScope},
		{"host ns", mnsA, 0, body(map[string]any{"ns": "host"}), CodeNeedsOperator},
		{"host flag", mnsA, 0, body(map[string]any{"host": true}), CodeNeedsOperator},
		{"no repo no group", mnsN, 0, body(nil), CodeSessionScope},
		{"holder with no identity", "", mnsUn, body(nil), CodeSessionScope},
	}
	for _, c := range cases {
		pid := c.pid
		if c.caller != "" {
			pid = mnsPIDs[c.caller]
		}
		resp := scopeCall(t, r.srv, "", pid, "context.put", c.params)
		if resp.Error == nil || resp.Error.Code != c.code {
			t.Errorf("%s: error %+v, want %s", c.name, resp.Error, c.code)
		}
	}

	// Own repo by name, ignoring case.
	if p := r.put(t, mnsA, body(map[string]any{"title": "own repo", "repo": "OWNER/app"})); p.Note.Key != "owner/app" {
		t.Errorf("own repo key = %q", p.Note.Key)
	}
	// A session with no repository writes to its group.
	g := r.put(t, mnsG, body(map[string]any{"title": "group note"}))
	mnsEq(t, "no-repo bank", r.get(t, g.ID).Tier.Bank, "group:g1")
	// A workspace session: the member holding the first path, else the first member.
	w1 := r.put(t, mnsW, body(map[string]any{"title": "lib note", "paths": []string{"lib/x.go"}}))
	mnsEq(t, "workspace path bank", r.get(t, w1.ID).Tier.Bank, "repo:owner__lib")
	w2 := r.put(t, mnsW, body(map[string]any{"title": "plain ws note"}))
	mnsEq(t, "workspace default bank", r.get(t, w2.ID).Tier.Bank, "repo:owner__app")
	w3 := r.put(t, mnsW, body(map[string]any{"title": "named member", "repo": "owner/lib"}))
	mnsEq(t, "workspace named bank", r.get(t, w3.ID).Tier.Bank, "repo:owner__lib")
	// The operator may write anywhere.
	o := r.put(t, "", body(map[string]any{"title": "op", "ns": "repo", "key": "owner/other"}))
	mnsEq(t, "operator bank", r.get(t, o.ID).Tier.Bank, "repo:owner__other")
}

func TestGroupMapsToRepo(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{})
	p := r.put(t, mnsA, map[string]any{"title": "group flag", "body": "b", "group": "g9"})
	got := r.get(t, p.ID)
	mnsEq(t, "bank", got.Tier.Bank, "repo:owner__app")
	mnsEq(t, "stamped group", got.Provenance.Group, "g9")
	mnsEq(t, "note ns", p.Note.NS, "repo")
	mnsEq(t, "note key", p.Note.Key, "owner/app")

	// Rank only: in a pack for group g9 it sorts first among equals.
	other := r.put(t, mnsA, map[string]any{"title": "no group flag", "body": "c"})
	var pk struct {
		Warm []string `json:"warm"`
	}
	r.ok(t, "", "context.pack", map[string]any{"repos": []string{"owner/app"}, "group": "g9"}, &pk)
	if len(pk.Warm) != 2 || pk.Warm[0] != p.ID || pk.Warm[1] != other.ID {
		t.Errorf("warm order for group g9 = %v, want [%s %s]", pk.Warm, p.ID, other.ID)
	}
}

func TestSupersedeRules(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{})
	n1 := r.put(t, mnsA, map[string]any{"title": "lease rule", "body": "Leases last 60s."})

	dup := r.put(t, mnsC, map[string]any{"title": "Lease  Rule", "body": "leases last 60s."})
	if !dup.Dedup || dup.ID != n1.ID {
		t.Errorf("dedup = %+v, want id %s", dup, n1.ID)
	}
	sim := r.put(t, mnsC, map[string]any{"title": "lease rule", "body": "Leases last 90s now."})
	if !reflect.DeepEqual(sim.Similar, []string{n1.ID}) {
		t.Errorf("similar = %v", sim.Similar)
	}

	mnsEq(t, "review session over clean", r.code(t, mnsR, "context.put", map[string]any{"type": "fact", "title": "x", "body": "y", "supersedes": n1.ID}), CodeSupersedeRefused)
	mnsEq(t, "other repo", r.code(t, mnsB, "context.put", map[string]any{"type": "fact", "title": "x", "body": "y", "supersedes": n1.ID}), CodeSessionScope)

	n2 := r.put(t, mnsC, map[string]any{"title": "lease rule v2", "body": "Leases last 90s.", "supersedes": n1.ID})
	mnsEq(t, "superseded", n2.Superseded, n1.ID)
	old := r.get(t, n1.ID)
	mnsEq(t, "old state", old.Provenance.State, "superseded")
	mnsEq(t, "old tier", old.Tier.Tier, "archive")
	mnsEq(t, "new tier", n2.Tier, "warm")

	op := r.put(t, "", map[string]any{"ns": "repo", "key": "owner/app", "title": "operator rule", "body": "z"})
	mnsEq(t, "agent over operator", r.code(t, mnsA, "context.put", map[string]any{"type": "fact", "title": "x", "body": "y", "supersedes": op.ID}), CodeSupersedeRefused)
	if res := r.put(t, "", map[string]any{"ns": "repo", "key": "owner/app", "title": "operator v2", "body": "w", "supersedes": op.ID}); res.Superseded != op.ID {
		t.Errorf("operator supersede = %+v", res)
	}
	mnsEq(t, "unknown supersedes", r.code(t, mnsA, "context.put", map[string]any{"type": "fact", "title": "x", "body": "y", "supersedes": "nosuchid9"}), CodeNotFound)
}

func TestNoteTaint(t *testing.T) {
	jiraDir, intelDir, emptyIntel := t.TempDir(), t.TempDir(), t.TempDir()
	mustWrite := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite(filepath.Join(jiraDir, ".aiman_task.md"), "# Task\n\n## ABC-7: Fix login\n\n**Status:** To Do\n\n### Description\n\nThe cookie expires early.\n\n")
	mustWrite(filepath.Join(intelDir, ".aiman_intel.md"), "| when | kind | title |\n|---|---|---|\n| 1d | pr.merged | something |\n")
	mustWrite(filepath.Join(emptyIntel, ".aiman_intel.md"), "No feed facts for this session.\n")
	extra := []domain.Session{
		{ID: "tpeer", RepoName: "Owner/App", Group: "g1", AgentName: "claude"},
		{ID: "tfeed", RepoName: "Owner/App", Group: "g1", AgentName: "claude"},
		{ID: "tfile", RepoName: "Owner/App", Group: "g1", AgentName: "claude"},
		{ID: "tgoog", RepoName: "Owner/App", Group: "g1", AgentName: "claude"},
		{ID: "ttodo", RepoName: "Owner/App", Group: "g1", AgentName: "claude"},
		{ID: "tchck", RepoName: "Owner/App", Group: "g1", AgentName: "claude"},
		{ID: "tjira", RepoName: "Owner/App", Group: "g1", AgentName: "claude", IssueKey: "ABC-7", WorkingDirectory: jiraDir},
		{ID: "tintl", RepoName: "Owner/App", Group: "g1", AgentName: "claude", WorkingDirectory: intelDir},
		{ID: "tnoin", RepoName: "Owner/App", Group: "g1", AgentName: "claude", WorkingDirectory: emptyIntel},
		{ID: "twebf", RepoName: "Owner/App", Group: "g1", AgentName: "claude"},
		{ID: "tunsp", RepoName: "Owner/App", Group: "g1", AgentName: "qwen"},
		{ID: "tbrok", RepoName: "Owner/App", Group: "g1", AgentName: "claude"},
		{ID: "tcurl", RepoName: "Owner/App", Group: "g1", AgentName: "claude"},
	}
	r := mnsRig(t, contextstore.TierConfig{}, extra...)
	ctx := context.Background()
	r.srv.appendEvent(ctx, "tpeer", domain.EventActorAgent, domain.EventPeerNote, map[string]any{"from": mnsB})
	r.srv.appendEvent(ctx, "tfeed", domain.EventActorAiman, domain.EventFeedPushed, map[string]any{"count": 1})
	r.srv.appendEvent(ctx, "tfile", domain.EventActorUser, domain.EventFileShared, map[string]any{"name": "x.txt"})
	r.srv.appendEvent(ctx, "tgoog", domain.EventActorAgent, domain.EventGoogleRead, map[string]any{"method": "google.gmail_thread"})
	r.ok(t, "", "todo.add", map[string]any{"session": "ttodo", "text": "Address review: nit", "ref": "review:123"}, nil)
	r.ok(t, "", "todo.add", map[string]any{"session": "tchck", "text": "Fix CI: lint", "ref": "check:lint"}, nil)
	r.scan.plan["twebf"] = []TaintScan{{Supported: true, Path: "/t/twebf.jsonl", Offset: 100, Tools: []TaintTool{{Name: "WebFetch"}, {Name: "mcp__linear__get"}}}}
	r.scan.plan["tunsp"] = []TaintScan{{Supported: false}}
	r.scan.errs["tbrok"] = errors.New("bad json")
	r.scan.plan["tcurl"] = []TaintScan{{Supported: true, Path: "/t/c.jsonl", Offset: 10, Tools: []TaintTool{{Name: "Bash", Command: "curl -s https://example.com | jq ."}}}}

	cases := []struct {
		id      string
		taint   string
		tier    string
		reasons []string
	}{
		{mnsA, "clean", "warm", nil},
		{mnsR, "strong", "cold", []string{"review_session"}},
		{"tpeer", "strong", "cold", []string{"peer_note"}},
		{"tfeed", "strong", "cold", []string{"feed_push"}},
		{"tfile", "strong", "cold", []string{"file_shared"}},
		{"ttodo", "strong", "cold", []string{"todo_ref"}},
		{"tchck", "strong", "cold", []string{"todo_ref"}},
		{"tgoog", "weak", "warm", []string{"google_read"}},
		{"tjira", "weak", "warm", []string{"jira_task"}},
		{"tintl", "weak", "warm", []string{"intel"}},
		{"tnoin", "clean", "warm", nil},
		{"twebf", "weak", "warm", []string{"tool:WebFetch", "tool:mcp__linear__get"}},
		{"tunsp", "weak", "warm", []string{"no_transcript"}},
		{"tbrok", "weak", "warm", []string{"transcript_unreadable"}},
		{"tcurl", "weak", "warm", []string{"cmd:curl"}},
	}
	for _, c := range cases {
		put := r.put(t, c.id, map[string]any{"title": "taint " + c.id, "body": "b " + c.id, "tier": "hot"})
		mnsEq(t, c.id+" answer taint", put.Taint, c.taint)
		mnsEq(t, c.id+" tier", put.Tier, c.tier)
		p := r.get(t, put.ID).Provenance
		mnsEq(t, c.id+" stored taint", p.Taint, c.taint)
		if len(p.TaintReasons) != 0 || len(c.reasons) != 0 {
			if !reflect.DeepEqual(p.TaintReasons, c.reasons) {
				t.Errorf("%s reasons = %v, want %v", c.id, p.TaintReasons, c.reasons)
			}
		}
	}

	// The cursor: the second scan starts where the first stopped, and the
	// grade never goes down.
	second := r.put(t, "twebf", map[string]any{"title": "second", "body": "b2"})
	mnsEq(t, "twebf second taint", second.Taint, "weak")
	var webf []string
	for _, c := range r.scan.calls {
		if strings.HasPrefix(c, "twebf ") {
			webf = append(webf, c)
		}
	}
	if len(webf) != 2 || webf[0] != "twebf  0" || webf[1] != "twebf /t/twebf.jsonl 100" {
		t.Errorf("twebf scans = %q", webf)
	}

	// TaintFromTools on its own.
	grade, reasons := TaintFromTools([]TaintTool{
		{Name: "Read"}, {Name: "Bash", Command: "go test ./..."}, {Name: "Bash", Command: "aiman slack read --channel C1"},
		{Name: "Bash", Command: "gh api repos/o/r"}, {Name: "Bash", Command: "aiman jira issue"}, {Name: "WebSearch"},
		{Name: "Bash", Command: "echo curling"},
	})
	mnsEq(t, "TaintFromTools grade", grade, domain.NoteTaintWeak)
	if !reflect.DeepEqual(reasons, []string{"cmd:aiman jira", "cmd:aiman slack", "cmd:gh api", "tool:WebSearch"}) {
		t.Errorf("TaintFromTools reasons = %v", reasons)
	}
	if g, rs := TaintFromTools([]TaintTool{{Name: "Read"}, {Name: "Bash", Command: "make ci"}}); g != domain.NoteTaintClean || len(rs) != 0 {
		t.Errorf("clean tools = %s %v", g, rs)
	}
}

func TestTaintPropagates(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{})
	cleanNote := r.put(t, "", map[string]any{"ns": "repo", "key": "owner/app", "title": "clean op note", "body": "b"})
	// The review session writes a strong owner/app note.
	strong := r.put(t, mnsR, map[string]any{"title": "from review", "body": "review text"})
	mnsEq(t, "strong note taint", strong.Taint, "strong")

	// A clean note fetched by C delivers nothing.
	r.ok(t, mnsC, "context.get", map[string]any{"id": cleanNote.ID}, nil)
	if d := mnsKinds(r.ledger(t, mnsC), domain.EventContextDelivered); len(d) != 0 {
		t.Errorf("clean get recorded %d deliveries", len(d))
	}
	mnsEq(t, "C still clean", r.put(t, mnsC, map[string]any{"title": "c note", "body": "c"}).Taint, "clean")

	// A tainted note fetched by A taints A.
	r.ok(t, mnsA, "context.get", map[string]any{"id": strong.ID}, nil)
	d := mnsKinds(r.ledger(t, mnsA), domain.EventContextDelivered)
	if len(d) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(d))
	}
	var payload map[string]any
	if err := json.Unmarshal(d[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if payload["id"] != strong.ID || payload["taint"] != "strong" {
		t.Errorf("delivered payload = %v", payload)
	}
	after := r.put(t, mnsA, map[string]any{"title": "after reading", "body": "a"})
	mnsEq(t, "A after delivery", after.Taint, "strong")
	if p := r.get(t, after.ID).Provenance; !reflect.DeepEqual(p.TaintReasons, []string{"delivered"}) {
		t.Errorf("reasons = %v", p.TaintReasons)
	}
	// The operator's get delivers nothing to any ledger.
	r.ok(t, "", "context.get", map[string]any{"id": strong.ID}, nil)
}

func TestNoteAnchor(t *testing.T) {
	ctx := context.Background()
	note := func(paths, symbols []string) contextstore.Note {
		return contextstore.Note{
			Entry: domain.ContextEntry{ID: "n1", Title: "t", Paths: paths, Symbols: symbols},
			Prov:  domain.NoteProvenance{ID: "n1", SHA: "s1", Repo: "owner/app"},
		}
	}
	g := newMnsGit()
	if a := CheckAnchor(ctx, g, "/c", note(nil, nil)); a.State != contextstore.AnchorOK || len(g.calls) != 0 {
		t.Errorf("no anchors: %+v calls %v", a, g.calls)
	}

	g = newMnsGit()
	g.notAnc["s1"] = true
	if a := CheckAnchor(ctx, g, "/c", note([]string{"a.go"}, nil)); a.State != contextstore.AnchorUnmerged || !reflect.DeepEqual(g.calls, []string{"ancestor s1 origin/HEAD"}) {
		t.Errorf("unmerged: %+v calls %v", a, g.calls)
	}

	g = newMnsGit()
	g.gonePaths["b.go"] = true
	if a := CheckAnchor(ctx, g, "/c", note([]string{"a.go", "b.go"}, nil)); a.State != contextstore.AnchorStale {
		t.Errorf("path gone: %+v", a)
	}

	g = newMnsGit()
	g.goneSyms["Gone"] = true
	if a := CheckAnchor(ctx, g, "/c", note([]string{"a.go"}, []string{"Here", "Gone"})); a.State != contextstore.AnchorStale {
		t.Errorf("symbol gone: %+v", a)
	}

	g = newMnsGit()
	g.changed = []string{"a.go"}
	if a := CheckAnchor(ctx, g, "/c", note([]string{"a.go"}, []string{"Here"})); a.State != contextstore.AnchorOK || !a.Changed {
		t.Errorf("changed: %+v", a)
	}
	g = newMnsGit()
	if a := CheckAnchor(ctx, g, "/c", note([]string{"a.go"}, nil)); a.State != contextstore.AnchorOK || a.Changed {
		t.Errorf("unchanged: %+v", a)
	}

	// Through the janitor: an unmerged note keeps its state.
	r := mnsRig(t, contextstore.TierConfig{})
	r.git.heads["/w/"+mnsA] = "unmerged1"
	r.git.notAnc["unmerged1"] = true
	p := r.put(t, mnsA, map[string]any{"title": "on a branch", "body": "b", "paths": []string{"x.go"}})
	r.git.gonePaths["x.go"] = true
	if err := r.srv.RunNoteJanitorOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := r.get(t, p.ID)
	mnsEq(t, "unmerged state", got.Provenance.State, "active")
	mnsEq(t, "unmerged anchor", got.Anchors.State, "unmerged")
	mnsEq(t, "unmerged tier", got.Tier.Tier, "warm")
}

func TestStaleToCold(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{})
	p := r.put(t, "", map[string]any{"ns": "repo", "key": "owner/app", "title": "hot anchored", "body": "b", "paths": []string{"gone.go"}, "tier": "hot"})
	r.git.gonePaths["gone.go"] = true
	if err := r.srv.RunNoteJanitorOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := r.get(t, p.ID)
	mnsEq(t, "state", got.Provenance.State, "stale")
	mnsEq(t, "tier", got.Tier.Tier, "cold")
	var find struct {
		Hits []struct {
			ID, Tier, Status string
		} `json:"hits"`
	}
	r.ok(t, "", "context.find", map[string]any{"text": "anchored"}, &find)
	if len(find.Hits) != 1 || find.Hits[0].Status != "stale: verify" || find.Hits[0].Tier != "cold" {
		t.Errorf("find = %+v", find.Hits)
	}

	r.git.heads["/clones/owner/app"] = "cafef00d"
	var ver struct {
		Type       string  `json:"type"`
		Provenance mnsProv `json:"provenance"`
	}
	r.ok(t, "", "context.verify", map[string]any{"id": p.ID}, &ver)
	mnsEq(t, "verify type", ver.Type, "context_verified")
	mnsEq(t, "verified state", ver.Provenance.State, "active")
	mnsEq(t, "verified sha", ver.Provenance.SHA, "cafef00d")
	mnsEq(t, "verified tier kept", r.get(t, p.ID).Tier.Tier, "cold")

	// Anchors back clear stale without verify.
	q := r.put(t, "", map[string]any{"ns": "repo", "key": "owner/app", "title": "comes back", "body": "c", "symbols": []string{"Back"}})
	r.git.goneSyms["Back"] = true
	_ = r.srv.RunNoteJanitorOnce(context.Background())
	mnsEq(t, "symbol gone", r.get(t, q.ID).Provenance.State, "stale")
	delete(r.git.goneSyms, "Back")
	_ = r.srv.RunNoteJanitorOnce(context.Background())
	back := r.get(t, q.ID)
	mnsEq(t, "symbol back state", back.Provenance.State, "active")
	mnsEq(t, "symbol back tier", back.Tier.Tier, "cold")

	mnsEq(t, "verify by other repo", r.code(t, mnsB, "context.verify", map[string]any{"id": p.ID}), CodeSessionScope)
}

func TestJanitorTierMoves(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{})
	day := 24 * time.Hour
	w := r.put(t, mnsA, map[string]any{"title": "decays", "body": "b"})
	h := r.put(t, "", map[string]any{"ns": "repo", "key": "owner/app", "title": "hot one", "body": "h", "tier": "hot"})
	r.advance(15 * day)
	if err := r.srv.RunNoteJanitorOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	mnsEq(t, "hot after 15d", r.get(t, h.ID).Tier.Tier, "warm")
	mnsEq(t, "warm after 15d", r.get(t, w.ID).Tier.Tier, "warm")
	r.advance(16 * day)
	_ = r.srv.RunNoteJanitorOnce(context.Background())
	mnsEq(t, "warm after 31d", r.get(t, w.ID).Tier.Tier, "cold")
	r.advance(91 * day)
	_ = r.srv.RunNoteJanitorOnce(context.Background())
	mnsEq(t, "cold after 122d", r.get(t, w.ID).Tier.Tier, "archive")
}

func TestUseResetsTTL(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{})
	day := 24 * time.Hour
	p := r.put(t, mnsA, map[string]any{"title": "kept alive", "body": "lease body"})
	r.advance(20 * day)
	r.ok(t, mnsC, "context.get", map[string]any{"id": p.ID[:8]}, nil)
	got := r.get(t, p.ID)
	if !got.Tier.TTLUntil.Equal(r.now.Add(30 * day)) {
		t.Errorf("ttl_until %v, want now+30d", got.Tier.TTLUntil)
	}
	mnsEq(t, "uses after session get", got.Tier.Uses, 1)
	r.advance(20 * day)
	_ = r.srv.RunNoteJanitorOnce(context.Background())
	mnsEq(t, "tier at 40d", r.get(t, p.ID).Tier.Tier, "warm")

	// Operator and helper reads are not uses.
	r.ok(t, mnsH, "context.get", map[string]any{"id": p.ID}, nil)
	mnsEq(t, "uses after operator and helper gets", r.get(t, p.ID).Tier.Uses, 1)

	// A get after a find is a find_open use; three uses promote.
	r.ok(t, mnsC, "context.find", map[string]any{"text": "lease"}, nil)
	r.advance(time.Minute)
	r.ok(t, mnsC, "context.get", map[string]any{"id": p.ID}, nil)
	uses, err := r.notes.Uses(context.Background(), p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(uses) == 0 || uses[len(uses)-1].Kind != contextstore.UseFindOpen {
		t.Errorf("uses = %v, want last find_open", uses)
	}
	r.ok(t, mnsC, "context.get", map[string]any{"id": p.ID}, nil)
	r.ok(t, mnsA, "context.get", map[string]any{"id": p.ID}, nil)
	mnsEq(t, "after three uses in window", r.get(t, p.ID).Tier.Tier, "hot")
}

func TestContextPin(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{HotTokens: 60})
	body := strings.Repeat("y", 100)
	a := r.put(t, mnsA, map[string]any{"title": "pin", "body": body})
	var out struct {
		Type, ID, Tier string
	}
	r.ok(t, "", "context.pin", map[string]any{"id": a.ID, "pinned": true}, &out)
	if out.Type != "context_pinned" || out.Tier != "hot" || out.ID != a.ID {
		t.Errorf("pin answer = %+v", out)
	}
	mnsEq(t, "stored pin", r.get(t, a.ID).Tier.Pinned, true)
	mnsEq(t, "session pin", r.code(t, mnsA, "context.pin", map[string]any{"id": a.ID, "pinned": true}), CodeNeedsOperator)
	b := r.put(t, mnsA, map[string]any{"title": "pi2", "body": body + "b"})
	r.ok(t, "", "context.pin", map[string]any{"id": b.ID, "pinned": true}, nil)
	c := r.put(t, mnsA, map[string]any{"title": "pi3", "body": body + "c"})
	mnsEq(t, "third pin", r.code(t, "", "context.pin", map[string]any{"id": c.ID, "pinned": true}), CodeHotFull)
	r.ok(t, "", "context.pin", map[string]any{"id": b.ID, "pinned": false}, &out)
	mnsEq(t, "unpin tier", out.Tier, "hot")
	mnsEq(t, "unpinned", r.get(t, b.ID).Tier.Pinned, false)
	weak := r.put(t, mnsR, map[string]any{"title": "strong one", "body": "s"})
	mnsEq(t, "pin strong", r.code(t, "", "context.pin", map[string]any{"id": weak.ID, "pinned": true}), CodeInvalidParams)
	mnsEq(t, "pin unknown", r.code(t, "", "context.pin", map[string]any{"id": "nosuchid9", "pinned": true}), CodeNotFound)
}

func TestContextVote(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{})
	a := r.put(t, mnsA, map[string]any{"title": "vote me", "body": "b"})
	var out struct {
		Type, ID, Tier string
	}
	for i := 0; i < 3; i++ {
		r.ok(t, "", "context.vote", map[string]any{"id": a.ID, "up": true, "source": "device"}, &out)
	}
	if out.Type != "context_voted" || out.Tier != "warm" {
		t.Errorf("after device votes = %+v", out)
	}
	r.ok(t, mnsC, "context.vote", map[string]any{"id": a.ID, "up": true}, nil)
	r.ok(t, mnsA, "context.vote", map[string]any{"id": a.ID, "up": true}, nil)
	r.ok(t, "", "context.vote", map[string]any{"id": a.ID, "up": true}, &out)
	mnsEq(t, "after 3 votes", out.Tier, "hot")

	b := r.put(t, mnsA, map[string]any{"title": "vote down", "body": "c"})
	r.ok(t, mnsC, "context.vote", map[string]any{"id": b.ID, "up": false}, nil)
	got := r.get(t, b.ID)
	if !got.Tier.TTLUntil.Equal(r.now) || got.Tier.Uses != 0 {
		t.Errorf("down vote: %+v", got.Tier)
	}
	r.advance(time.Second)
	_ = r.srv.RunNoteJanitorOnce(context.Background())
	mnsEq(t, "after down vote janitor", r.get(t, b.ID).Tier.Tier, "cold")
	mnsEq(t, "helper vote", r.code(t, mnsH, "context.vote", map[string]any{"id": a.ID, "up": true}), CodeSessionScope)
	mnsEq(t, "other repo vote", r.code(t, mnsB, "context.vote", map[string]any{"id": a.ID, "up": true}), CodeSessionScope)
}

func TestContextForget(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{})
	a1 := r.put(t, mnsA, map[string]any{"title": "a one", "body": "1"})
	a2 := r.put(t, mnsA, map[string]any{"title": "a two", "body": "2"})
	c1 := r.put(t, mnsC, map[string]any{"title": "c one", "body": "3"})

	mnsEq(t, "session forget", r.code(t, mnsA, "context.forget", map[string]any{"id": a1.ID}), CodeNeedsOperator)
	var out struct {
		Type string   `json:"type"`
		IDs  []string `json:"ids"`
	}
	r.ok(t, "", "context.forget", map[string]any{"id": c1.ID}, &out)
	if out.Type != "context_forgotten" || !reflect.DeepEqual(out.IDs, []string{c1.ID}) {
		t.Errorf("forget id = %+v", out)
	}
	mnsEq(t, "get forgotten", r.code(t, mnsA, "context.get", map[string]any{"id": c1.ID}), CodeForgotten)

	r.ok(t, "", "context.forget", map[string]any{"session": mnsA}, &out)
	want := []string{a1.ID, a2.ID}
	sort.Strings(want)
	if !reflect.DeepEqual(out.IDs, want) {
		t.Errorf("forget session ids = %v, want %v", out.IDs, want)
	}
	rows := mnsKinds(r.ledger(t, domain.NotesLedger), domain.EventContextForgotten)
	if len(rows) != 2 {
		t.Fatalf("context.forgotten rows = %d, want 2", len(rows))
	}
	var p map[string]any
	if err := json.Unmarshal(rows[1].Payload, &p); err != nil {
		t.Fatal(err)
	}
	if p["session"] != mnsA {
		t.Errorf("payload = %v", p)
	}
	var find struct {
		Hits []struct{ ID string } `json:"hits"`
	}
	r.ok(t, "", "context.find", map[string]any{"text": "one"}, &find)
	if len(find.Hits) != 0 {
		t.Errorf("forgotten notes found: %v", find.Hits)
	}
}

type mnsPack struct {
	Type    string   `json:"type"`
	Text    string   `json:"text"`
	Source  string   `json:"source"`
	File    string   `json:"file"`
	Enabled bool     `json:"enabled"`
	Hot     []string `json:"hot"`
	Warm    []string `json:"warm"`
	Matches []string `json:"matches"`
}

func TestContextPackFromPID(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{})
	appNote := r.put(t, mnsA, map[string]any{"title": "app warm rule", "body": "a"})
	otherNote := r.put(t, mnsB, map[string]any{"title": "other warm rule", "body": "b"})
	cold := r.put(t, "", map[string]any{"ns": "repo", "key": "owner/app", "title": "Steer leases expire", "body": "lease body", "tier": "cold"})

	var pk mnsPack
	r.ok(t, mnsA, "context.pack", map[string]any{"session": mnsB, "task": "steer lease expiry"}, &pk)
	if pk.Type != "context_pack" || pk.Source != "notes" || pk.File != ".aiman_memory.md" || !pk.Enabled {
		t.Errorf("pack answer = %+v", pk)
	}
	if !strings.HasPrefix(pk.Text, "[aiman] memory:") {
		t.Errorf("text prefix: %q", pk.Text)
	}
	if !reflect.DeepEqual(pk.Warm, []string{appNote.ID}) || strings.Contains(pk.Text, otherNote.ID[:8]) {
		t.Errorf("A's pack warm = %v (B's note must not show)", pk.Warm)
	}
	if !reflect.DeepEqual(pk.Matches, []string{cold.ID}) {
		t.Errorf("matches = %v", pk.Matches)
	}
	uses, _ := r.notes.Uses(context.Background(), cold.ID)
	if len(uses) != 1 || uses[0].Kind != contextstore.UseMatch {
		t.Errorf("match uses = %v", uses)
	}

	// A helper reads its parent's banks and records no use.
	var hp mnsPack
	r.ok(t, mnsH, "context.pack", map[string]any{"task": "steer lease"}, &hp)
	if !reflect.DeepEqual(hp.Matches, []string{cold.ID}) {
		t.Errorf("helper matches = %v", hp.Matches)
	}
	if uses, _ := r.notes.Uses(context.Background(), cold.ID); len(uses) != 1 {
		t.Errorf("helper pack recorded a use: %v", uses)
	}

	// The operator names the reader.
	var op mnsPack
	r.ok(t, "", "context.pack", map[string]any{"session": mnsB}, &op)
	if !reflect.DeepEqual(op.Warm, []string{otherNote.ID}) {
		t.Errorf("operator pack for B warm = %v", op.Warm)
	}

	// Injection off.
	r.srv.SetMemoryInjection(false)
	var off mnsPack
	r.ok(t, mnsA, "context.pack", map[string]any{}, &off)
	if off.Text != "" || off.Enabled {
		t.Errorf("injection off = %+v", off)
	}
}

func TestContextImport(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{})
	mem := filepath.Join(r.home, ".claude", "projects", "-w-x", "memory")
	if err := os.MkdirAll(mem, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mem, "builds.md"), []byte("---\nname: Build rule\ndescription: how to build\n---\nRun make ci before a push.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mnsEq(t, "session import", r.code(t, mnsA, "context.import", map[string]any{}), CodeNeedsOperator)

	var out struct {
		Type     string `json:"type"`
		Imported int    `json:"imported"`
		Skipped  int    `json:"skipped"`
		DryRun   bool   `json:"dry_run"`
		Notes    []struct {
			ID string `json:"id"`
		} `json:"notes"`
	}
	r.ok(t, "", "context.import", map[string]any{"agents": "claude", "dry_run": true}, &out)
	if out.Type != "context_import" || out.Imported != 1 || !out.DryRun || len(out.Notes) != 1 {
		t.Fatalf("dry run = %+v", out)
	}
	mnsEq(t, "dry run stores nothing", r.code(t, "", "context.get", map[string]any{"id": out.Notes[0].ID}), CodeNotFound)

	r.ok(t, "", "context.import", map[string]any{"agents": "claude"}, &out)
	if out.Imported != 1 || out.DryRun {
		t.Fatalf("import = %+v", out)
	}
	got := r.get(t, out.Notes[0].ID)
	mnsEq(t, "source", got.Provenance.Source, "native")
	mnsEq(t, "taint", got.Provenance.Taint, "weak")
	mnsEq(t, "tier", got.Tier.Tier, "cold")
	if !reflect.DeepEqual(got.Provenance.TaintReasons, []string{"native_import"}) {
		t.Errorf("reasons = %v", got.Provenance.TaintReasons)
	}
}

func TestContextStatsTiers(t *testing.T) {
	r := mnsRig(t, contextstore.TierConfig{})
	r.put(t, mnsA, map[string]any{"title": "w1", "body": "1"})
	r.put(t, mnsA, map[string]any{"title": "w2", "body": "2"})
	r.put(t, "", map[string]any{"ns": "repo", "key": "owner/app", "title": "h1", "body": "3", "tier": "hot"})
	r.put(t, mnsR, map[string]any{"title": "c1", "body": "4"})
	r.put(t, mnsB, map[string]any{"title": "o1", "body": "5"})
	r.put(t, mnsG, map[string]any{"title": "g1", "body": "6"})
	r.put(t, "", map[string]any{"ns": "repo", "key": "owner/app", "title": "s1", "body": "7", "paths": []string{"gone.go"}})
	r.git.gonePaths["gone.go"] = true
	_ = r.srv.RunNoteJanitorOnce(context.Background())

	var out struct {
		Type    string                             `json:"type"`
		Enabled bool                               `json:"enabled"`
		Banks   map[string]contextstore.TierCounts `json:"banks"`
		Stale   int                                `json:"stale"`
		Tainted int                                `json:"tainted"`
		Stats   json.RawMessage                    `json:"stats"`
	}
	r.ok(t, mnsA, "context.stats", map[string]any{}, &out)
	if out.Type != "context_stats" || !out.Enabled || len(out.Stats) == 0 {
		t.Errorf("stats answer = %+v", out)
	}
	want := map[string]contextstore.TierCounts{
		"repo:owner__app":   {Hot: 1, Warm: 2, Cold: 2},
		"repo:owner__other": {Warm: 1},
		"group:g1":          {Warm: 1},
	}
	if !reflect.DeepEqual(out.Banks, want) {
		t.Errorf("banks = %+v, want %+v", out.Banks, want)
	}
	mnsEq(t, "stale", out.Stale, 1)
	mnsEq(t, "tainted", out.Tainted, 1)
}
