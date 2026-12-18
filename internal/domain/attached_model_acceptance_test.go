//go:build acceptance_ra1

// Acceptance tests for repo-attach P1 (docs/specs/repo-attach.md §1). Do not edit: the piece's child must make them pass.

package domain

import (
	"slices"
	"testing"
)

func attachedPlain() Session {
	return Session{
		ID: "s1", RepoName: "o/a", Branch: "host-tab",
		WorktreePath: "/r/a@host-tab", WorkingDirectory: "/r/a@host-tab",
		Members: []SessionRepo{
			{Repo: "o/c", Branch: "host-tab", WorktreePath: "/r/c@host-tab", Ord: 1},
			{Repo: "o/b", Branch: "host-tab", WorktreePath: "/r/b@host-tab", Ord: 0},
		},
	}
}

func TestAttachedModelIsWorkspaceNarrowed(t *testing.T) {
	s := attachedPlain()
	if s.IsWorkspace() {
		t.Fatal("a plain session with attached repos is not a workspace: its directory is A's checkout")
	}
	if !s.HasMembers() {
		t.Fatal("HasMembers is false for a session with members")
	}
	ws := Session{ID: "ws", Branch: "host-tab", WorktreePath: "/r/host-tab@ws",
		Members: []SessionRepo{{Repo: "o/a", WorktreePath: "/r/host-tab@ws/a"}, {Repo: "o/b", WorktreePath: "/r/host-tab@ws/b", Ord: 1}}}
	if !ws.IsWorkspace() || !ws.HasMembers() {
		t.Fatal("a create-time workspace session stays a workspace with members")
	}
	plain := Session{ID: "p", RepoName: "o/a"}
	if plain.IsWorkspace() || plain.HasMembers() {
		t.Fatal("a plain session with no members has neither")
	}
}

func TestAttachedModelRepos(t *testing.T) {
	if got := attachedPlain().Repos(); !slices.Equal(got, []string{"o/a", "o/b", "o/c"}) {
		t.Fatalf("Repos() = %v, want A first, then members in Ord order", got)
	}
	ws := Session{Members: []SessionRepo{{Repo: "o/y", Ord: 1}, {Repo: "o/x", Ord: 0}}}
	if got := ws.Repos(); !slices.Equal(got, []string{"o/x", "o/y"}) {
		t.Fatalf("workspace Repos() = %v", got)
	}
	if got := (Session{RepoName: "o/a"}).Repos(); !slices.Equal(got, []string{"o/a"}) {
		t.Fatalf("plain Repos() = %v", got)
	}
	if got := (Session{}).Repos(); len(got) != 0 {
		t.Fatalf("no repo: Repos() = %v, want empty", got)
	}
	dup := Session{RepoName: "o/a", Members: []SessionRepo{{Repo: "O/A"}, {Repo: "o/b", Ord: 1}}}
	if got := dup.Repos(); !slices.Equal(got, []string{"o/a", "o/b"}) {
		t.Fatalf("Repos() = %v, want no duplicate ignoring case", got)
	}
}
