//go:build acceptance_ra3

// Acceptance tests for repo-attach P3 (docs/specs/repo-attach.md §7). Do not edit: the piece's child must make them pass.

package usecase

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

// raRemote answers EXISTS for a path test of existsPath and fails any command
// writing the workspace marker when failMarker is set.
type raRemote struct {
	wsRemote
	existsPath string
	failMarker bool
}

func (r *raRemote) Execute(ctx context.Context, cmd string) (string, error) {
	r.commands = append(r.commands, cmd)
	if r.existsPath != "" && strings.Contains(cmd, "-e") && strings.Contains(cmd, r.existsPath) {
		return "EXISTS", nil
	}
	if r.failMarker && strings.Contains(cmd, domain.WorkspaceMarkerFile) {
		return "", errors.New("write marker: permission denied")
	}
	return "", nil
}

func raPlain() domain.Session {
	return domain.Session{
		ID: "s1", RepoName: "bouwerp/aiman", Branch: "feat/host-tab", BaseBranch: "main",
		WorktreePath: "/w/aiman@feat-host-tab", WorkingDirectory: "/w/aiman@feat-host-tab",
	}
}

func TestRepoAttachPlainSession(t *testing.T) {
	remote := &raRemote{}
	git := &wsGit{}
	m := &FlowManager{gitManager: git}
	got, err := m.AttachRepo(context.Background(), remote, raPlain(), domain.RepoSpec{Repo: "bouwerp/aiman-phone", Base: "develop"})
	if err != nil {
		t.Fatalf("AttachRepo: %v", err)
	}
	want := domain.SessionRepo{Repo: "bouwerp/aiman-phone", Branch: "feat/host-tab", BaseBranch: "develop", WorktreePath: "/w/aiman-phone@feat-host-tab", Ord: 0}
	if got != want {
		t.Fatalf("member = %+v, want %+v", got, want)
	}
	if len(git.order) != 2 || git.order[0] != "probe:bouwerp/aiman-phone" || git.order[1] != "setup:bouwerp/aiman-phone:develop:/w/aiman-phone@feat-host-tab" {
		t.Fatalf("git calls = %v, want the probe then the setup at the sibling path", git.order)
	}
	var marker, safe bool
	for _, c := range remote.commands {
		if strings.Contains(c, domain.WorkspaceMarkerFile) && strings.Contains(c, "/w/aiman-phone@feat-host-tab") {
			marker = true
		}
		if strings.Contains(c, "safe.directory") && strings.Contains(c, "/w/aiman-phone@feat-host-tab") {
			safe = true
		}
		if strings.Contains(c, "/aiman-id") && strings.Contains(c, "aiman-phone@") {
			t.Errorf("the attached worktree got aiman-id: %q", c)
		}
	}
	if !marker || !safe {
		t.Fatalf("marker %v safe.directory %v; commands %v", marker, safe, remote.commands)
	}
	task := string(remote.written["/w/aiman@feat-host-tab/"+domain.AimanTaskFileName])
	if !strings.Contains(task, "## Repositories") || !strings.Contains(task, "/w/aiman-phone@feat-host-tab") ||
		!strings.Contains(task, "bouwerp/aiman") || !strings.Contains(task, "git -C") || !strings.Contains(task, "gh -R") {
		t.Fatalf("task file = %q, want a Repositories section naming A and the attached repo", task)
	}
}

func TestRepoAttachMemberDir(t *testing.T) {
	s := raPlain()
	for _, c := range []struct {
		slug, want string
	}{
		{"bouwerp/aiman-phone", "aiman-phone@feat-host-tab"},
		{"other/aiman", "other-aiman@feat-host-tab"},
	} {
		got, err := AttachedMemberDir(s, c.slug)
		if err != nil || got != c.want {
			t.Errorf("AttachedMemberDir(%s) = %q, %v; want %q", c.slug, got, err, c.want)
		}
	}
	s.Members = []domain.SessionRepo{{Repo: "acme/app", WorktreePath: "/w/app@feat-host-tab"}}
	if got, _ := AttachedMemberDir(s, "other/app"); got != "other-app@feat-host-tab" {
		t.Errorf("clash with a member: %q", got)
	}
	ws := domain.Session{ID: "ws", Branch: "host-tab", WorktreePath: "/w/host-tab@ws", WorkingDirectory: "/w/host-tab@ws",
		Members: []domain.SessionRepo{{Repo: "bouwerp/aiman", WorktreePath: "/w/host-tab@ws/aiman"}, {Repo: "bouwerp/aiman-phone", WorktreePath: "/w/host-tab@ws/aiman-phone", Ord: 1}}}
	if got, _ := AttachedMemberDir(ws, "bouwerp/docs"); got != "docs" {
		t.Errorf("workspace: %q, want docs", got)
	}
}

// A workspace session's attached repo goes under its @ws directory.
func TestRepoAttachWorkspaceSession(t *testing.T) {
	git := &wsGit{}
	m := &FlowManager{gitManager: git}
	ws := domain.Session{ID: "ws", Branch: "host-tab", WorktreePath: "/w/host-tab@ws", WorkingDirectory: "/w/host-tab@ws",
		Members: []domain.SessionRepo{{Repo: "bouwerp/aiman", WorktreePath: "/w/host-tab@ws/aiman"}, {Repo: "bouwerp/aiman-phone", WorktreePath: "/w/host-tab@ws/aiman-phone", Ord: 1}}}
	got, err := m.AttachRepo(context.Background(), &raRemote{}, ws, domain.RepoSpec{Repo: "bouwerp/docs"})
	if err != nil {
		t.Fatal(err)
	}
	if got.WorktreePath != "/w/host-tab@ws/docs" || got.Ord != 2 {
		t.Fatalf("member = %+v", got)
	}
}

func TestRepoAttachWorktreeExists(t *testing.T) {
	git := &wsGit{busy: map[string]bool{"bouwerp/aiman-phone": true}}
	m := &FlowManager{gitManager: git}
	if _, err := m.AttachRepo(context.Background(), &raRemote{}, raPlain(), domain.RepoSpec{Repo: "bouwerp/aiman-phone"}); err == nil || !strings.Contains(err.Error(), "WORKTREE_EXISTS") {
		t.Fatalf("branch busy: %v, want WORKTREE_EXISTS", err)
	}
	git = &wsGit{}
	m = &FlowManager{gitManager: git}
	remote := &raRemote{existsPath: "/w/aiman-phone@feat-host-tab"}
	if _, err := m.AttachRepo(context.Background(), remote, raPlain(), domain.RepoSpec{Repo: "bouwerp/aiman-phone"}); err == nil || !strings.Contains(err.Error(), "WORKTREE_EXISTS") {
		t.Fatalf("path exists: %v, want WORKTREE_EXISTS", err)
	}
	for _, c := range git.order {
		if strings.HasPrefix(c, "setup:") {
			t.Fatalf("a worktree was made: %v", git.order)
		}
	}
}

// A failure after the worktree was made removes it.
func TestRepoAttachRollback(t *testing.T) {
	git := &wsGit{}
	m := &FlowManager{gitManager: git}
	_, err := m.AttachRepo(context.Background(), &raRemote{failMarker: true}, raPlain(), domain.RepoSpec{Repo: "bouwerp/aiman-phone"})
	if err == nil {
		t.Fatal("want the marker failure")
	}
	if last := git.order[len(git.order)-1]; last != "remove:bouwerp/aiman-phone:/w/aiman-phone@feat-host-tab" {
		t.Fatalf("git calls = %v, want the worktree removed last", git.order)
	}
}

func TestRepoAttachRemove(t *testing.T) {
	git := &wsGit{}
	m := &FlowManager{gitManager: git}
	err := m.RemoveAttachedRepo(context.Background(), &raRemote{}, domain.SessionRepo{Repo: "bouwerp/aiman-phone", WorktreePath: "/w/aiman-phone@x"})
	if err != nil || len(git.order) != 1 || git.order[0] != "remove:bouwerp/aiman-phone:/w/aiman-phone@x" {
		t.Fatalf("remove: %v %v", err, git.order)
	}
}
