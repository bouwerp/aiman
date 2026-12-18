//go:build acceptance_ra5

// Acceptance tests for repo-attach P5 (docs/specs/repo-attach.md §8). Do not edit: the piece's child must make them pass.

package usecase

import (
	"slices"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

// The memory pack and the kit read every repository the session works in.
func TestAttachedKitRepoSlugs(t *testing.T) {
	plain := domain.Session{RepoName: "o/a", Members: []domain.SessionRepo{{Repo: "o/b"}}}
	if got := SessionRepoSlugs(plain); !slices.Equal(got, []string{"o/a", "o/b"}) {
		t.Fatalf("plain with members = %v", got)
	}
	ws := domain.Session{Members: []domain.SessionRepo{{Repo: "o/x"}, {Repo: "o/y", Ord: 1}}}
	if got := SessionRepoSlugs(ws); !slices.Equal(got, []string{"o/x", "o/y"}) {
		t.Fatalf("workspace = %v", got)
	}
	if got := SessionRepoSlugs(domain.Session{RepoName: "o/a"}); !slices.Equal(got, []string{"o/a"}) {
		t.Fatalf("plain = %v", got)
	}
}
