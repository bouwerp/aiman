//go:build acceptance_ra3

// Acceptance tests for repo-attach P3 (docs/specs/repo-attach.md §6). Do not edit: the piece's child must make them pass.

package server

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/notify"
	"github.com/bouwerp/aiman/internal/todo"
)

// raAttacher is a RepoAttacher with no git: it records calls and can hold an
// attach until release is closed.
type raAttacher struct {
	mu          sync.Mutex
	unreachable map[string]bool
	fail        error
	hold        chan struct{}
	started     chan struct{}
	attached    []string
	removed     []string
}

func (a *raAttacher) Reachable(_ context.Context, slug string) error {
	if a.unreachable[slug] {
		return errors.New("gh: could not resolve to a Repository")
	}
	return nil
}

func (a *raAttacher) Attach(_ context.Context, sess domain.Session, spec domain.RepoSpec) (domain.SessionRepo, error) {
	if a.started != nil {
		close(a.started)
	}
	if a.hold != nil {
		<-a.hold
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.attached = append(a.attached, spec.Repo)
	if a.fail != nil {
		return domain.SessionRepo{}, a.fail
	}
	name := spec.Repo[strings.LastIndex(spec.Repo, "/")+1:]
	return domain.SessionRepo{Repo: spec.Repo, Branch: sess.Branch, BaseBranch: "main", WorktreePath: "/r/" + name + "@" + sess.Branch, Ord: len(sess.Members)}, nil
}

func (a *raAttacher) Remove(_ context.Context, _ domain.Session, m domain.SessionRepo) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.removed = append(a.removed, m.Repo)
	return nil
}

func (a *raAttacher) calls() (attached, removed []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.attached...), append([]string(nil), a.removed...)
}

type raRig struct {
	srv   *Server
	att   *raAttacher
	notes *fakeSteerStore
	store *notifyStore
}

func newRARig(t *testing.T, sessions ...domain.Session) raRig {
	t.Helper()
	s1 := todoSession("s1")
	s1.RepoName, s1.Branch, s1.AgentName = "o/a", "host-tab", "claude"
	s1.WorktreePath, s1.WorkingDirectory = "/r/a@host-tab", "/r/a@host-tab"
	srv, _, notes := todoServer(t, append([]domain.Session{s1}, sessions...)...)
	att := &raAttacher{unreachable: map[string]bool{}}
	srv.SetRepoAttacher(att)
	store := &notifyStore{}
	srv.EnableNotifications(notify.NewRecorder(store, notify.Settings{
		Events: map[domain.NotifyKind]bool{domain.NotifyRepoAttach: true}, Host: "h",
	}, nil), nil)
	t.Cleanup(srv.WaitRepoAttach)
	return raRig{srv: srv, att: att, notes: notes, store: store}
}

type raAnswer struct {
	Type   string          `json:"type"`
	State  string          `json:"state"`
	Repo   string          `json:"repo"`
	Todo   string          `json:"todo"`
	Member SessionRepoInfo `json:"member"`
}

func raGate(t *testing.T, srv *Server, slug string) (domain.TodoItem, bool) {
	t.Helper()
	for _, it := range listOf(t, srv, "s1").Items {
		if it.Ref == todo.RepoGateRef(slug) {
			return it, true
		}
	}
	return domain.TodoItem{}, false
}

func raMembers(t *testing.T, srv *Server) []domain.SessionRepo {
	t.Helper()
	s, err := srv.repo.Get(context.Background(), "s1")
	if err != nil {
		t.Fatal(err)
	}
	return s.Members
}

// The session's request opens one gate and notifies; asking again changes
// nothing; the session cannot close the gate; the operator ticking it
// attaches in the background.
func TestRepoAttachSessionRequestAndApproval(t *testing.T) {
	r := newRARig(t)
	var first raAnswer
	rpcOK(t, r.srv, "s1", "repo.attach", map[string]any{"repo": "o/b"}, &first)
	if first.Type != "repo_attach" || first.State != "pending" || first.Todo == "" {
		t.Fatalf("answer = %+v, want pending with a to-do", first)
	}
	gate, ok := raGate(t, r.srv, "o/b")
	if !ok || gate.ID != first.Todo || gate.Text != "Repo approved: o/b" || gate.State != domain.TodoPending {
		t.Fatalf("gate = %+v %v", gate, ok)
	}
	var again raAnswer
	rpcOK(t, r.srv, "s1", "repo.attach", map[string]any{"session": "s1", "repo": "O/B"}, &again)
	if again.State != "pending" || again.Todo != first.Todo {
		t.Fatalf("second request = %+v, want the same pending item", again)
	}
	n := 0
	for _, it := range listOf(t, r.srv, "s1").Items {
		if strings.HasPrefix(it.Ref, todo.RepoGatePrefix) {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d repo gates, want one", n)
	}
	if attached, _ := r.att.calls(); len(attached) != 0 {
		t.Fatalf("attached before approval: %v", attached)
	}
	if rows := ledgerRows(t, r.srv, domain.EventRepoAttachRequested); len(rows) == 0 || rows[0]["repo"] != "o/b" {
		t.Fatalf("requested rows = %v", rows)
	}
	r.store.mu.Lock()
	var notified bool
	for _, row := range r.store.rows {
		if row.Kind == domain.NotifyRepoAttach && row.SessionID == "s1" && strings.Contains(row.Text, "o/b") {
			notified = true
		}
	}
	r.store.mu.Unlock()
	if !notified {
		t.Fatalf("notifications %+v, want repo_attach naming o/b", r.store.rows)
	}

	wantCode(t, rpc(t, r.srv, "s1", "todo.update", map[string]any{"session": "s1", "id": gate.ID, "state": "done"}), CodeGateNeedsOperator)
	if resp := rpc(t, r.srv, "s1", "todo.gate", map[string]any{"session": "s1", "ref": todo.RepoGateRef("o/c")}); resp.Error == nil {
		t.Fatal("todo.gate opened a repo gate")
	}

	rpcOK(t, r.srv, "", "todo.update", map[string]any{"session": "s1", "id": gate.ID, "state": "done"}, nil)
	r.srv.WaitRepoAttach()
	members := raMembers(t, r.srv)
	if len(members) != 1 || members[0].Repo != "o/b" || members[0].WorktreePath != "/r/b@host-tab" {
		t.Fatalf("members = %+v, want o/b attached", members)
	}
	if rows := ledgerRows(t, r.srv, domain.EventRepoAttached); len(rows) != 1 || rows[0]["repo"] != "o/b" {
		t.Fatalf("attached rows = %v", rows)
	}
	steer := steerTexts(t, r.srv, r.notes, "s1")
	if !strings.Contains(steer, "git -C /r/b@host-tab push") || !strings.Contains(steer, "gh -R o/b") {
		t.Fatalf("steer = %q, want the git -C and gh -R rules", steer)
	}
	var info struct {
		Session SessionInfo `json:"session"`
	}
	rpcOK(t, r.srv, "", "session.get", map[string]any{"id": "s1"}, &info)
	if info.Session.RepoName != "o/a" || len(info.Session.Repos) != 1 || info.Session.Repos[0].Repo != "o/b" {
		t.Fatalf("session.get = %+v", info.Session)
	}
}

// The operator attaches directly; repo.approve and repo.refuse are the
// operator's.
func TestRepoAttachOperator(t *testing.T) {
	r := newRARig(t)
	var res raAnswer
	rpcOK(t, r.srv, "", "repo.attach", map[string]any{"session": "s1", "repo": "o/b"}, &res)
	if res.State != "attached" || res.Member.Repo != "o/b" || res.Member.WorktreePath != "/r/b@host-tab" {
		t.Fatalf("operator attach = %+v", res)
	}
	if _, ok := raGate(t, r.srv, "o/b"); ok {
		t.Fatal("the operator's attach opened a gate")
	}
	if m := raMembers(t, r.srv); len(m) != 1 {
		t.Fatalf("members = %+v", m)
	}

	rpcOK(t, r.srv, "s1", "repo.attach", map[string]any{"repo": "o/c"}, nil)
	wantCode(t, rpc(t, r.srv, "s1", "repo.approve", map[string]any{"session": "s1", "repo": "o/c"}), CodeNeedsOperator)
	wantCode(t, rpc(t, r.srv, "s1", "repo.refuse", map[string]any{"session": "s1", "repo": "o/c"}), CodeNeedsOperator)
	rpcOK(t, r.srv, "", "repo.approve", map[string]any{"session": "s1", "repo": "o/c"}, &res)
	if res.State != "attached" || res.Member.Repo != "o/c" {
		t.Fatalf("approve = %+v", res)
	}
	if g, ok := raGate(t, r.srv, "o/c"); !ok || g.State != domain.TodoDone {
		t.Fatalf("gate after approve = %+v %v, want done", g, ok)
	}
	if m := raMembers(t, r.srv); len(m) != 2 || m[1].Repo != "o/c" || m[1].Ord != 1 {
		t.Fatalf("members = %+v", m)
	}
}

// A refusal drops the gate; asking again reopens the same item.
func TestRepoAttachRefuseThenAskAgain(t *testing.T) {
	r := newRARig(t)
	var res raAnswer
	rpcOK(t, r.srv, "s1", "repo.attach", map[string]any{"repo": "o/b"}, &res)
	rpcOK(t, r.srv, "", "repo.refuse", map[string]any{"session": "s1", "repo": "o/b"}, nil)
	g, _ := raGate(t, r.srv, "o/b")
	if g.State != domain.TodoDropped {
		t.Fatalf("gate after refuse = %+v", g)
	}
	if rows := ledgerRows(t, r.srv, domain.EventRepoAttachRefused); len(rows) != 1 {
		t.Fatalf("refused rows = %v", rows)
	}
	wantCode(t, rpc(t, r.srv, "", "repo.refuse", map[string]any{"session": "s1", "repo": "o/b"}), CodeInvalidParams)
	var again raAnswer
	rpcOK(t, r.srv, "s1", "repo.attach", map[string]any{"repo": "o/b"}, &again)
	g, _ = raGate(t, r.srv, "o/b")
	if again.State != "pending" || again.Todo != res.Todo || g.State != domain.TodoPending {
		t.Fatalf("ask again = %+v gate %+v, want the same item reopened", again, g)
	}
}

func TestRepoAttachRefusals(t *testing.T) {
	ended := todoSession("ended")
	ended.RepoName, ended.Branch, ended.AgentEnded = "o/a", "x", true
	helper := todoSession("helper")
	helper.RepoName, helper.Branch, helper.Role = "o/a", "y", domain.SessionRoleConsult
	legacy := todoSession("legacy")
	legacy.RepoName, legacy.Branch, legacy.Backend = "o/a", "z", domain.BackendLegacyTmux
	nobranch := todoSession("nobranch")
	r := newRARig(t, ended, helper, legacy, nobranch, todoSession("other"))
	r.att.unreachable["o/gone"] = true

	for _, c := range []struct {
		what   string
		caller string
		params map[string]any
		code   string
	}{
		{"bad slug", "s1", map[string]any{"repo": "not a slug"}, CodeInvalidParams},
		{"bad base", "s1", map[string]any{"repo": "o/b", "base": "bad..base"}, CodeInvalidParams},
		{"unknown session", "", map[string]any{"session": "nope", "repo": "o/b"}, CodeNotFound},
		{"own repo", "s1", map[string]any{"repo": "O/A"}, CodeInvalidParams},
		{"ended agent", "", map[string]any{"session": "ended", "repo": "o/b"}, CodeInvalidParams},
		{"hidden helper", "", map[string]any{"session": "helper", "repo": "o/b"}, CodeInvalidParams},
		{"legacy tmux", "", map[string]any{"session": "legacy", "repo": "o/b"}, CodeLegacyTerminal},
		{"no branch", "", map[string]any{"session": "nobranch", "repo": "o/b"}, CodeInvalidParams},
		{"another session", "s1", map[string]any{"session": "other", "repo": "o/b"}, CodeSessionScope},
		{"unreachable", "s1", map[string]any{"repo": "o/gone"}, CodeRepoUnreachable},
	} {
		resp := rpc(t, r.srv, c.caller, "repo.attach", c.params)
		if resp.Error == nil || resp.Error.Code != c.code {
			t.Errorf("%s: %+v, want %s", c.what, resp.Error, c.code)
		}
	}
	if _, ok := raGate(t, r.srv, "o/gone"); ok {
		t.Fatal("an unreachable repo opened a gate")
	}

	// The cap of 8 counts A.
	members := make([]domain.SessionRepo, 7)
	for i := range members {
		members[i] = domain.SessionRepo{Repo: "o/m" + string(rune('0'+i)), Branch: "host-tab", WorktreePath: "/r/m" + string(rune('0'+i)), Ord: i}
	}
	p3SetMembers(t, r.srv, "s1", members)
	wantCode(t, rpc(t, r.srv, "", "repo.attach", map[string]any{"session": "s1", "repo": "o/ninth"}), CodeInvalidParams)
	wantCode(t, rpc(t, r.srv, "s1", "repo.attach", map[string]any{"repo": "o/m3"}), CodeInvalidParams)
}

// A session that goes away while its approved attach runs gets the new
// worktree removed and no member.
func TestRepoAttachAbortsForGoneSession(t *testing.T) {
	r := newRARig(t)
	r.att.hold, r.att.started = make(chan struct{}), make(chan struct{})
	rpcOK(t, r.srv, "s1", "repo.attach", map[string]any{"repo": "o/b"}, nil)
	g, _ := raGate(t, r.srv, "o/b")
	rpcOK(t, r.srv, "", "todo.update", map[string]any{"session": "s1", "id": g.ID, "state": "done"}, nil)
	<-r.att.started
	if err := r.srv.repo.Delete(context.Background(), "s1"); err != nil {
		t.Fatal(err)
	}
	close(r.att.hold)
	r.srv.WaitRepoAttach()
	if _, removed := r.att.calls(); len(removed) != 1 || removed[0] != "o/b" {
		t.Fatalf("removed = %v, want the new worktree removed", removed)
	}
}

// A failed attach leaves no member, records the failure and tells the
// session; a new request reopens the gate.
func TestRepoAttachFailure(t *testing.T) {
	r := newRARig(t)
	r.att.fail = errors.New("WORKTREE_EXISTS: branch host-tab is checked out in o/b")
	wantCode(t, rpc(t, r.srv, "", "repo.attach", map[string]any{"session": "s1", "repo": "o/b"}), CodeWorktreeExists)
	if m := raMembers(t, r.srv); len(m) != 0 {
		t.Fatalf("members = %+v", m)
	}
	if rows := ledgerRows(t, r.srv, domain.EventRepoAttachFailed); len(rows) != 1 || rows[0]["repo"] != "o/b" {
		t.Fatalf("failed rows = %v", rows)
	}

	rpcOK(t, r.srv, "s1", "repo.attach", map[string]any{"repo": "o/c"}, nil)
	g, _ := raGate(t, r.srv, "o/c")
	rpcOK(t, r.srv, "", "todo.update", map[string]any{"session": "s1", "id": g.ID, "state": "done"}, nil)
	r.srv.WaitRepoAttach()
	if steer := steerTexts(t, r.srv, r.notes, "s1"); !strings.Contains(steer, "attaching o/c failed") {
		t.Fatalf("steer = %q", steer)
	}
	r.att.fail = nil
	var again raAnswer
	rpcOK(t, r.srv, "s1", "repo.attach", map[string]any{"repo": "o/c"}, &again)
	if g2, _ := raGate(t, r.srv, "o/c"); again.State != "pending" || g2.ID != g.ID || g2.State != domain.TodoPending {
		t.Fatalf("ask after failure = %+v gate %+v", again, g2)
	}
}

// Without an attacher the methods answer unavailable.
func TestRepoAttachUnavailable(t *testing.T) {
	s1 := todoSession("s1")
	s1.RepoName, s1.Branch = "o/a", "host-tab"
	srv, _, _ := todoServer(t, s1)
	wantCode(t, rpc(t, srv, "", "repo.attach", map[string]any{"session": "s1", "repo": "o/b"}), CodeUnavailable)
}

func TestRepoGateNotifyKind(t *testing.T) {
	if !domain.NotifyRepoAttach.NeedsYou() {
		t.Fatal("repo_attach needs the operator")
	}
	var listed bool
	for _, k := range domain.AllNotifyKinds() {
		if k == domain.NotifyRepoAttach {
			listed = true
		}
	}
	if !listed || string(domain.NotifyRepoAttach) != "repo_attach" {
		t.Fatal("repo_attach is not a known notification kind")
	}
	for k, want := range map[domain.EventKind]string{
		domain.EventRepoAttachRequested: "repo.attach_requested",
		domain.EventRepoAttached:        "repo.attached",
		domain.EventRepoAttachRefused:   "repo.attach_refused",
		domain.EventRepoAttachFailed:    "repo.attach_failed",
	} {
		if string(k) != want {
			t.Errorf("event %q, want %q", k, want)
		}
	}
}
