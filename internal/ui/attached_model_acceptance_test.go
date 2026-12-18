//go:build acceptance_ra1

// Acceptance tests for repo-attach P1 (docs/specs/repo-attach.md §1, §2). Do not edit: the piece's child must make them pass.

package ui

import (
	"context"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/server"
)

func ra1Attached() domain.Session {
	return domain.Session{
		ID: "s1", RemoteHost: "regent0", RepoName: "bouwerp/aiman", Branch: "host-tab",
		WorktreePath: "/w/aiman@host-tab", WorkingDirectory: "/w/aiman@host-tab",
		Status: domain.SessionStatusActive,
		Members: []domain.SessionRepo{
			{Repo: "bouwerp/aiman-phone", Branch: "host-tab", BaseBranch: "main", WorktreePath: "/w/aiman-phone@host-tab"},
		},
	}
}

type ra1MemberRepo struct {
	mockSessionRepo
	set map[string][]domain.SessionRepo
}

func (r *ra1MemberRepo) SetSessionRepos(_ context.Context, id string, members []domain.SessionRepo) error {
	if r.set == nil {
		r.set = map[string][]domain.SessionRepo{}
	}
	r.set[id] = append([]domain.SessionRepo(nil), members...)
	return nil
}

// A plain session with attached repos is torn down by serve, which removes
// the member worktrees too.
func TestAttachedModelTerminateViaServe(t *testing.T) {
	if !terminateViaServe(ra1Attached()) {
		t.Fatal("a session with attached repos must be terminated through serve's session.terminate")
	}
	plain := ra1Attached()
	plain.Members = nil
	if terminateViaServe(plain) {
		t.Fatal("a plain session without members keeps the TUI's own teardown")
	}
}

// The laptop database keeps a plain session's attached members.
func TestAttachedModelSaveMembers(t *testing.T) {
	repo := &ra1MemberRepo{}
	m := &Model{db: repo}
	m.saveMembers(ra1Attached())
	got := repo.set["s1"]
	if len(got) != 1 || got[0].Repo != "bouwerp/aiman-phone" {
		t.Fatalf("stored members = %+v, want the attached repo", got)
	}
}

// serve's repos list carries only attached members, so A never becomes a
// member on the laptop.
func TestAttachedModelMembersFromInfo(t *testing.T) {
	info := server.SessionInfo{ID: "s1", RepoName: "bouwerp/aiman", Repos: []server.SessionRepoInfo{
		{Repo: "bouwerp/aiman-phone", Branch: "host-tab", WorktreePath: "/w/aiman-phone@host-tab"},
	}}
	members := membersFromInfo(info.Repos)
	if len(members) != 1 || members[0].Repo != "bouwerp/aiman-phone" {
		t.Fatalf("members = %+v", members)
	}
}

// A create that names the attached repo on the same branch sees it in use.
func TestAttachedModelBranchInUse(t *testing.T) {
	m := &Model{allSessions: []domain.Session{ra1Attached()}}
	remote := config.Remote{Host: "regent0"}
	member := &creatingSession{cfg: domain.SessionConfig{Repo: domain.Repo{Name: "bouwerp/aiman-phone"}}, remote: remote}
	if !m.branchInUse(member, "host-tab", "pending-x") {
		t.Fatal("the attached repo's branch is held by s1")
	}
	primary := &creatingSession{cfg: domain.SessionConfig{Repo: domain.Repo{Name: "bouwerp/aiman"}}, remote: remote}
	if !m.branchInUse(primary, "host-tab", "pending-x") {
		t.Fatal("A's branch is held by s1")
	}
	other := &creatingSession{cfg: domain.SessionConfig{Repo: domain.Repo{Name: "bouwerp/other"}}, remote: remote}
	if m.branchInUse(other, "host-tab", "pending-x") {
		t.Fatal("a repo the session does not have is free")
	}
}
