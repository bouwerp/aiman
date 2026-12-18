//go:build acceptance_ra1

// Acceptance tests for repo-attach P1 (docs/specs/repo-attach.md §1, §2). Do not edit: the piece's child must make them pass.

package server

import (
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

// raPlainSession is a plain session on repo o/a with o/b attached.
func raPlainSession(id, aDir string) domain.Session {
	s := todoSession(id)
	s.RepoName, s.Branch, s.AgentName = "o/a", "host-tab", "claude"
	s.WorktreePath, s.WorkingDirectory = aDir, aDir
	return s
}

func raMember(bDir string) domain.SessionRepo {
	return domain.SessionRepo{Repo: "o/b", Branch: "host-tab", BaseBranch: "main", WorktreePath: bDir, Ord: 0}
}

// session.get answers A in repo_name and only the attached members in repos.
func TestAttachedModelSessionInfo(t *testing.T) {
	srv, _, _ := todoServer(t, raPlainSession("s1", "/r/a@host-tab"))
	p3SetMembers(t, srv, "s1", []domain.SessionRepo{raMember("/r/b@host-tab")})

	var res struct {
		Session SessionInfo `json:"session"`
	}
	rpcOK(t, srv, "", "session.get", map[string]any{"id": "s1"}, &res)
	if res.Session.RepoName != "o/a" {
		t.Fatalf("repo_name = %q, want o/a", res.Session.RepoName)
	}
	if len(res.Session.Repos) != 1 || res.Session.Repos[0].Repo != "o/b" || res.Session.Repos[0].WorktreePath != "/r/b@host-tab" {
		t.Fatalf("repos = %+v, want only the attached o/b", res.Session.Repos)
	}

	info := sessionInfo(domain.Session{ID: "x", RepoName: "o/a", Members: []domain.SessionRepo{raMember("/r/b")}}, "")
	for _, r := range info.Repos {
		if r.Repo == "o/a" {
			t.Fatal("A must never be in repos")
		}
	}
}
