package server

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/cigate"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// crossRepoServer serves a child in o/r under parent, with a passing gate
// list so only the child rule decides a create.
func crossRepoServer(t *testing.T, parent domain.Session) *Server {
	t.Helper()
	child := todoSession("c1")
	child.ParentID = parent.ID
	child.RepoName = "o/r"
	child.WorktreePath = ciRepo(t, "commands:\n  - name: ok\n    run: \"true\"\n")
	members := parent.Members
	srv, _, _ := todoServer(t, child, parent)
	if len(members) > 0 {
		// SetSessionRepos is no identity change, so the stored list cache
		// would keep the parent without its members.
		old := sessionListTTL
		sessionListTTL = 0
		t.Cleanup(func() { sessionListTTL = old })
		store, ok := srv.repo.(interface {
			SetSessionRepos(ctx context.Context, sessionID string, members []domain.SessionRepo) error
		})
		if !ok {
			t.Fatal("repository cannot store workspace members")
		}
		if err := store.SetSessionRepos(context.Background(), parent.ID, members); err != nil {
			t.Fatal(err)
		}
	}
	srv.SetCILocal(CILocalDeps{
		Runner:   &cigate.Runner{Dir: filepath.Join(t.TempDir(), "ci-local"), MaxParallel: 2},
		Repos:    map[string]config.RepoBootstrap{},
		LookupPR: (&fakePRLookup{}).lookup,
	})
	rpcOK(t, srv, "", "ci.local", map[string]any{"session": "c1", "wait": true}, nil)
	return srv
}

func TestCIGateCreateForAChildInAnotherRepo(t *testing.T) {
	cases := map[string]domain.Session{
		"other repo": {ID: "p1", RepoName: "o/money"},
		"no repo":    {ID: "p1"},
		// The child's repository is a member, but land refuses a workspace
		// parent.
		"workspace": {ID: "p1", Members: []domain.SessionRepo{
			{Repo: "o/r", Branch: "b", Ord: 0}, {Repo: "o/b", Branch: "b", Ord: 1},
		}},
		// The child works in a repository the parent attached: land would
		// merge onto the parent's own checkout, another repository.
		"attached repo": {ID: "p1", RepoName: "o/money", Members: []domain.SessionRepo{
			{Repo: "o/r", Branch: "b", Ord: 0},
		}},
	}
	for name, parent := range cases {
		t.Run(name, func(t *testing.T) {
			parent.TerminalName, parent.Backend = parent.ID, domain.BackendPTY
			srv := crossRepoServer(t, parent)
			var gate ciGateResult
			rpcOK(t, srv, "", "ci.gate", map[string]any{"session": "c1", "kind": "create"}, &gate)
			if !gate.Allow {
				t.Fatalf("create from a child aiman land cannot serve: %+v", gate)
			}
		})
	}
}

func TestCIGateCreateForAChildInTheParentsRepo(t *testing.T) {
	parent := domain.Session{ID: "p1", RepoName: "O/R", TerminalName: "p1", Backend: domain.BackendPTY}
	srv := crossRepoServer(t, parent)
	var gate ciGateResult
	rpcOK(t, srv, "", "ci.gate", map[string]any{"session": "c1", "kind": "create"}, &gate)
	if gate.Allow || !strings.Contains(gate.Reason, "aiman land") {
		t.Fatalf("same-repo child create: %+v, want the land refusal", gate)
	}
}
