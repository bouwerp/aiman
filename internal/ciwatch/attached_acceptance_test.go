//go:build acceptance_ra2

// Acceptance tests for repo-attach P2 (docs/specs/repo-attach.md §4). Do not edit: the piece's child must make them pass.

package ciwatch

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

const (
	raDirA = "/r/a@host-tab"
	raDirB = "/r/b@host-tab"
)

// raAttached is a plain session on o/a with o/b attached.
func raAttached() domain.Session {
	return domain.Session{
		ID: "s1", Name: "host-tab", RepoName: "o/a", Branch: "host-tab",
		WorktreePath: raDirA, WorkingDirectory: raDirA,
		Mode: domain.SessionModeAutonomous, Status: domain.SessionStatusActive,
		CreatedAt: time.Date(2026, 11, 27, 11, 0, 0, 0, time.UTC),
		Members:   []domain.SessionRepo{{Repo: "o/b", Branch: "host-tab", BaseBranch: "main", WorktreePath: raDirB, Ord: 0}},
	}
}

// A keeps its repo-less rows; the attached member is polled in its own
// worktree under its slug.
func TestAttachedWatchPollsPrimaryAndMember(t *testing.T) {
	r := newWSRig(t)
	r.gh.prs[raDirA] = PRView{Number: 11, HeadSHA: "aaaaaaa1", State: "OPEN"}
	r.gh.prs[raDirB] = PRView{Number: 22, HeadSHA: "bbbbbbb1", State: "OPEN"}
	r.poll(t, raAttached())

	viewed, _ := r.gh.dirs()
	sort.Strings(viewed)
	if strings.Join(viewed, ",") != raDirA+","+raDirB {
		t.Fatalf("gh ran in %v, want once in A's worktree and once in the member's", viewed)
	}
	ctx := context.Background()
	a, err := r.store.LoadPRWatch(ctx, "s1")
	if err != nil || a.PRNumber != 11 || a.HeadSHA != "aaaaaaa1" {
		t.Fatalf("A's repo-less row = %+v, %v", a, err)
	}
	b, err := r.store.LoadPRWatchRepo(ctx, "s1", "o/b")
	if err != nil || b.PRNumber != 22 || b.HeadSHA != "bbbbbbb1" {
		t.Fatalf("o/b row = %+v, %v", b, err)
	}
	if a2, _ := r.store.LoadPRWatchRepo(ctx, "s1", "o/a"); a2.PRNumber != 0 {
		t.Fatalf("A was written under its slug: %+v", a2)
	}
}

// A's failed check keeps its plain ref; the member's carries the slug.
func TestAttachedWatchRefs(t *testing.T) {
	r := newWSRig(t)
	r.gh.prs[raDirA] = failing(11, "aaaaaaa1", "build")
	r.gh.prs[raDirB] = failing(22, "bbbbbbb1", "build")
	r.poll(t, raAttached())

	items := r.items("s1")
	a, okA := itemByRef(items, "check:build")
	b, okB := itemByRef(items, "check:o/b:build")
	if len(items) != 2 || !okA || !okB || a.ID == b.ID {
		t.Fatalf("todos %+v, want check:build for A and check:o/b:build for the member", items)
	}
	var named bool
	for _, n := range r.steers.all() {
		if strings.Contains(n, "o/b") && strings.Contains(n, "PR #22") {
			named = true
		}
	}
	if !named {
		t.Fatalf("notes %q, want one naming o/b PR #22", r.steers.all())
	}
}
