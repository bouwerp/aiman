//go:build acceptance_ra2

// Acceptance tests for repo-attach P2 (docs/specs/repo-attach.md §3, §5). Do not edit: the piece's child must make them pass.

package server

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/cigate"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/sqlite"
	"github.com/bouwerp/aiman/internal/verify"
)

// ra2Rig is a plain session s1 on o/a whose worktree is <root>/a@host-tab,
// with o/b attached at <root>/b@host-tab. Both are git repos committed on
// host-tab with a gate list.
type ra2Rig struct {
	srv    *Server
	lookup *p3Lookup
	a, b   string
	root   string
}

func newRA2Rig(t *testing.T, others ...domain.Session) ra2Rig {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := ra2Rig{root: root}
	r.a = p3MemberRepo(t, filepath.Join(root, "a@"+p3Branch), okGate)
	r.b = p3MemberRepo(t, filepath.Join(root, "b@"+p3Branch), okGate)
	r.lookup = &p3Lookup{prs: map[string]*cigate.PR{
		r.a: {Number: 1, State: "OPEN"},
		r.b: {Number: 2, State: "OPEN"},
	}}
	s1 := todoSession("s1")
	s1.RepoName, s1.Branch, s1.AgentName = "o/a", p3Branch, "claude"
	s1.WorktreePath, s1.WorkingDirectory = r.a, r.a
	srv, _, _ := todoServer(t, append([]domain.Session{s1}, others...)...)
	p3SetMembers(t, srv, "s1", []domain.SessionRepo{{Repo: "o/b", Branch: p3Branch, BaseBranch: "main", WorktreePath: r.b, Ord: 0}})
	srv.SetCILocal(CILocalDeps{
		Runner:    &cigate.Runner{Dir: filepath.Join(t.TempDir(), "ci-local"), MaxParallel: 2},
		Repos:     map[string]config.RepoBootstrap{},
		LookupPR:  r.lookup.lookup,
		MarkReady: func(context.Context, string, int) error { return nil },
	})
	r.srv = srv
	return r
}

// gate asks ci.gate as the hook does: the command, plus repo (gh -R) and cwd
// when set.
func (r ra2Rig) gate(t *testing.T, session, kind, command, repo, cwd string) ciGateResult {
	t.Helper()
	params := map[string]any{"session": session, "kind": kind, "command": command}
	if repo != "" {
		params["repo"] = repo
	}
	if cwd != "" {
		params["cwd"] = cwd
	}
	var gate ciGateResult
	rpcOK(t, r.srv, "", "ci.gate", params, &gate)
	return gate
}

func ra2NamesBoth(reason string) bool {
	return strings.Contains(reason, "git -C") && strings.Contains(reason, "gh -R") && strings.Contains(reason, "o/b")
}

// git -C <attached dir> push is judged with the member's record and PR, never
// as a checkout no session owns.
func TestAttachedGateDirPush(t *testing.T) {
	r := newRA2Rig(t)
	push := "git -C " + r.b + " push origin " + p3Branch
	gate := r.gate(t, "s1", "push", push, "", "")
	if gate.Allow || gate.PR == nil || gate.PR.Number != 2 {
		t.Fatalf("push of b before b ran: %+v, want refused with b's PR #2", gate)
	}
	if strings.Contains(gate.Reason, "no session owns") {
		t.Fatalf("b was judged as unowned: %q", gate.Reason)
	}
	p3Pass(t, r.srv, "s1", "o/b")
	if gate := r.gate(t, "s1", "push", push, "", ""); !gate.Allow {
		t.Fatalf("push of b after b passed: %+v, want allowed", gate)
	}
	if gate := r.gate(t, "s1", "push", "git -C "+r.a+" push origin "+p3Branch, "", ""); gate.Allow || gate.PR == nil || gate.PR.Number != 1 {
		t.Fatalf("b's pass let a push: %+v", gate)
	}
}

// gh -R <slug> (the hook passes it as repo) is judged as that repository: a
// member, or A itself.
func TestAttachedGateGHRepo(t *testing.T) {
	r := newRA2Rig(t)
	p3Pass(t, r.srv, "s1", "o/a")
	if gate := r.gate(t, "s1", "create", "gh -R o/b pr create", "o/b", ""); gate.Allow {
		t.Fatalf("create for b after only a passed: %+v, want refused", gate)
	}
	if gate := r.gate(t, "s1", "create", "gh -R o/a pr create", "o/a", ""); !gate.Allow {
		t.Fatalf("create for a after a passed: %+v, want allowed", gate)
	}
	p3Pass(t, r.srv, "s1", "o/b")
	for _, c := range []struct{ kind, cmd, repo string }{
		{"create", "gh -R o/b pr create", "o/b"},
		{"ready", "gh --repo O/B pr ready", "O/B"},
	} {
		if gate := r.gate(t, "s1", c.kind, c.cmd, c.repo, ""); !gate.Allow {
			t.Fatalf("%q after b passed: %+v, want allowed", c.cmd, gate)
		}
	}
	resp := rpc(t, r.srv, "", "ci.gate", map[string]any{"session": "s1", "kind": "create", "command": "gh -R o/zz pr create", "repo": "o/zz"})
	if resp.Error == nil || resp.Error.Code != CodeInvalidParams {
		t.Fatalf("a repo the session does not have: %+v, want invalid_params", resp)
	}
}

// A bare push or PR is judged by the hook's cwd; with no cwd, or one outside
// the session's repositories, it is refused and the reason names git -C and
// gh -R.
func TestAttachedGateBareCommand(t *testing.T) {
	r := newRA2Rig(t)
	p3Pass(t, r.srv, "s1", "o/a")
	for _, c := range []struct{ kind, cmd string }{{"push", "git push"}, {"create", "gh pr create"}, {"ready", "gh pr ready"}} {
		gate := r.gate(t, "s1", c.kind, c.cmd, "", "")
		if gate.Allow || !ra2NamesBoth(gate.Reason) {
			t.Fatalf("bare %q with no cwd: %+v, want refused naming git -C, gh -R and o/b", c.cmd, gate)
		}
	}
	if gate := r.gate(t, "s1", "push", "git push", "", t.TempDir()); gate.Allow || !ra2NamesBoth(gate.Reason) {
		t.Fatalf("bare push from outside the session's repos: %+v, want refused", gate)
	}
	if gate := r.gate(t, "s1", "push", "git push", "", r.a); !gate.Allow {
		t.Fatalf("bare push with cwd in a after a passed: %+v, want allowed", gate)
	}
	gate := r.gate(t, "s1", "push", "git push", "", r.b)
	if gate.Allow || gate.PR == nil || gate.PR.Number != 2 {
		t.Fatalf("bare push with cwd in b before b ran: %+v, want judged as b (PR #2) and refused", gate)
	}
	p3Pass(t, r.srv, "s1", "o/b")
	if gate := r.gate(t, "s1", "push", "git push", "", r.b); !gate.Allow {
		t.Fatalf("bare push with cwd in b after b passed: %+v, want allowed", gate)
	}
}

// Another session's git -C push of the attached checkout is judged as s1's
// member.
func TestAttachedGateOwnerOfMember(t *testing.T) {
	root := t.TempDir()
	c := p3MemberRepo(t, filepath.Join(root, "c@"+p3Branch), okGate)
	s2 := todoSession("s2")
	s2.RepoName, s2.Branch, s2.WorktreePath, s2.WorkingDirectory = "o/c", p3Branch, c, c
	r := newRA2Rig(t, s2)
	push := "git -C " + r.b + " push origin " + p3Branch
	gate := r.gate(t, "s2", "push", push, "", "")
	if gate.Allow || strings.Contains(gate.Reason, "no session owns") || gate.PR == nil || gate.PR.Number != 2 {
		t.Fatalf("s2 pushes s1's member before it ran: %+v, want judged as s1's o/b", gate)
	}
	p3Pass(t, r.srv, "s1", "o/b")
	if gate := r.gate(t, "s2", "push", push, "", ""); !gate.Allow {
		t.Fatalf("s2 pushes s1's member after it passed: %+v, want allowed", gate)
	}
}

// ci.local and ci.status pick the member by repo or by a cwd inside it; with
// neither they are A's.
func TestAttachedGateLocalAndStatus(t *testing.T) {
	r := newRA2Rig(t)
	p3Pass(t, r.srv, "s1", "o/b")
	type status struct {
		Status CIStatus `json:"status"`
	}
	var st status
	rpcOK(t, r.srv, "", "ci.status", map[string]any{"session": "s1", "repo": "o/b"}, &st)
	if st.Status.Record == nil || st.Status.Record.Status != cigate.StatusPass {
		t.Fatalf("status of b by repo = %+v, want b's pass", st.Status.Record)
	}
	st = status{}
	rpcOK(t, r.srv, "", "ci.status", map[string]any{"session": "s1", "cwd": r.b}, &st)
	if st.Status.Record == nil || st.Status.Record.Status != cigate.StatusPass {
		t.Fatalf("status of b by cwd = %+v, want b's pass", st.Status.Record)
	}
	st = status{}
	rpcOK(t, r.srv, "", "ci.status", map[string]any{"session": "s1"}, &st)
	if st.Status.Record != nil {
		t.Fatalf("status with no repo or cwd = %+v, want a's (no run yet)", st.Status.Record)
	}
}

// verify covers A only: a member's HEAD never needs a review, A's still does.
func TestAttachedGateVerifySkipsMember(t *testing.T) {
	r := newRA2Rig(t)
	store := verify.NewStore(filepath.Join(shortTempDir(t), "reviews"))
	m := verify.NewManager(verify.Config{BeforePR: true}, r.srv.VerifyDeps(store, func(string) bool { return true }))
	t.Cleanup(m.Close)
	r.srv.SetVerifier(m)
	ctx := context.Background()
	sess, err := r.srv.repo.Get(ctx, "s1")
	if err != nil || len(sess.Members) != 1 {
		t.Fatalf("stored session: %+v %v", sess, err)
	}
	mt, err := r.srv.ciTargetForMember(ctx, *sess, sess.Members[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := r.srv.verifiedHead(ctx, mt); err != nil {
		t.Fatalf("member target: %v, want verify skipped", err)
	}
	at, err := r.srv.ciTargetFor(ctx, *sess)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.srv.verifiedHead(ctx, at); err == nil {
		t.Fatal("A's target passed verify with no review")
	}
}

// ra2Fixture is a plain session's worktree <base>/aiman@host-tab and an
// attached <base>/aiman-phone@host-tab, each a linked worktree of its own
// main clone with an origin, pushed.
type ra2Fixture struct {
	base, a, b string
	mains      map[string]string
}

func newRA2Fixture(t *testing.T) ra2Fixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := ra2Fixture{base: base, mains: map[string]string{}}
	for _, name := range []string{"aiman", "aiman-phone"} {
		main := filepath.Join(base, "clones", name)
		if err := os.MkdirAll(main, 0o755); err != nil {
			t.Fatal(err)
		}
		origin := filepath.Join(base, name+".git")
		gitRun(t, base, "init", "--bare", "-q", origin)
		gitRun(t, main, "init", "-q", "-b", "main")
		putFile(t, filepath.Join(main, "a.txt"), "a\n")
		gitRun(t, main, "add", ".")
		gitRun(t, main, "commit", "-qm", "init")
		gitRun(t, main, "remote", "add", "origin", origin)
		gitRun(t, main, "push", "-q", "origin", "main")
		wt := filepath.Join(base, name+"@host-tab")
		gitRun(t, main, "worktree", "add", "-q", "-b", "host-tab", wt)
		gitRun(t, wt, "push", "-q", "-u", "origin", "host-tab")
		f.mains[name] = main
	}
	f.a = filepath.Join(base, "aiman@host-tab")
	f.b = filepath.Join(base, "aiman-phone@host-tab")
	return f
}

func (r *lifecycleRig) ra2AttachedSession(f ra2Fixture) domain.Session {
	r.t.Helper()
	s := r.session(domain.Session{ID: "s1", Name: "host-tab", RepoName: "bouwerp/aiman", WorktreePath: f.a, WorkingDirectory: f.a, Branch: "host-tab", AgentName: "claude"})
	store, ok := r.repo.(*sqlite.Repository)
	if !ok {
		r.t.Fatalf("repo %T is not sqlite", r.repo)
	}
	if err := store.SetSessionRepos(context.Background(), s.ID, []domain.SessionRepo{
		{Repo: "bouwerp/aiman-phone", Branch: "host-tab", BaseBranch: "main", WorktreePath: f.b, Ord: 0},
	}); err != nil {
		r.t.Fatal(err)
	}
	got, err := r.repo.Get(context.Background(), s.ID)
	if err != nil || len(got.Members) != 1 || got.RepoName != "bouwerp/aiman" {
		r.t.Fatalf("stored session: %+v %v", got, err)
	}
	return *got
}

// Terminate removes A's worktree and the attached one, and lists the member
// in repos.
func TestAttachedTerminateRemovesMember(t *testing.T) {
	r := newLifecycleRig(t)
	f := newRA2Fixture(t)
	s := r.ra2AttachedSession(f)

	got := lifecycleResult(t, r.terminate(s.ID, false))
	if removed, _ := got["worktree_removed"].(bool); !removed {
		t.Fatalf("A's worktree not removed: %v", got)
	}
	repos := wsRepos(t, got)
	if len(repos) != 1 || !repos["bouwerp/aiman-phone"].WorktreeRemoved {
		t.Fatalf("repos = %v, want only the attached member, removed", repos)
	}
	if pathExists(f.a) || pathExists(f.b) {
		t.Fatalf("a worktree is still there: a %v b %v", pathExists(f.a), pathExists(f.b))
	}
	if strings.Contains(gitRun(t, f.mains["aiman-phone"], "worktree", "list", "--porcelain"), f.b) {
		t.Fatal("the member was not removed with git worktree remove")
	}
	if r.rowExists("s1") {
		t.Fatal("row survived")
	}
}

// A dirty attached member refuses the whole call before anything stops; its
// paths carry the member directory name.
func TestAttachedTerminateRefusesDirtyMember(t *testing.T) {
	r := newLifecycleRig(t)
	f := newRA2Fixture(t)
	s := r.ra2AttachedSession(f)
	putFile(t, filepath.Join(f.b, "x.txt"), "x\n")

	resp := r.terminate(s.ID, false)
	wantCode(t, resp, CodeWorktreeDirty)
	data, ok := resp.Error.Data.(WorktreeDirtyData)
	if !ok {
		t.Fatalf("data %T", resp.Error.Data)
	}
	if !slices.Contains(data.Paths, "aiman-phone@host-tab/x.txt") {
		t.Fatalf("paths %v, want aiman-phone@host-tab/x.txt", data.Paths)
	}
	if len(r.pty.Kills()) != 0 || !r.rowExists("s1") || !pathExists(f.a) || !pathExists(f.b) {
		t.Fatal("the refusal changed something")
	}
}
