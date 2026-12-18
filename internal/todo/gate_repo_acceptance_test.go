//go:build acceptance_ra3

// Acceptance tests for repo-attach P3 (docs/specs/repo-attach.md §6.1). Do not edit: the piece's child must make them pass.

package todo

import (
	"errors"
	"slices"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

func TestRepoGateRefAndText(t *testing.T) {
	if got := RepoGateRef("Bouwerp/Aiman-Phone"); got != "gate:repo:bouwerp/aiman-phone" {
		t.Fatalf("ref = %q", got)
	}
	if RepoGatePrefix != "gate:repo:" {
		t.Fatalf("prefix = %q", RepoGatePrefix)
	}
	if slug, ok := RepoGateSlug("gate:repo:o/b"); !ok || slug != "o/b" {
		t.Fatalf("slug = %q %v", slug, ok)
	}
	if _, ok := RepoGateSlug("gate:repo:"); ok {
		t.Fatal("an empty slug is not a repo gate")
	}
	if _, ok := RepoGateSlug("gate:image:sha256:x"); ok {
		t.Fatal("an image gate is not a repo gate")
	}
	if RepoGateText("o/b") != "Repo approved: o/b" {
		t.Fatalf("text = %q", RepoGateText("o/b"))
	}
	if !ServeOnlyGate(RepoGateRef("o/b")) {
		t.Fatal("the repo gate must be serve-only")
	}
}

func TestRepoGateAddIdempotentBeforeDoneWhen(t *testing.T) {
	l := domain.TodoList{Items: []domain.TodoItem{
		{ID: "t1", Text: "work", State: domain.TodoPending},
		{ID: "t2", Text: "Done-when met", State: domain.TodoPending, Ref: DoneRef},
	}}
	if !AddRepoGate(&l, "o/b") {
		t.Fatal("first add changed nothing")
	}
	i := slices.IndexFunc(l.Items, func(it domain.TodoItem) bool { return it.Ref == RepoGateRef("o/b") })
	if i != 1 || l.Items[i].Text != "Repo approved: o/b" || l.Items[i].State != domain.TodoPending {
		t.Fatalf("items = %+v, want the open gate before Done-when", l.Items)
	}
	if AddRepoGate(&l, "O/B") {
		t.Fatal("a second add for the same repo must change nothing")
	}
	if len(l.Items) != 3 {
		t.Fatalf("items = %+v", l.Items)
	}
}

// A dropped or done gate is reopened, never duplicated.
func TestRepoGateAddReopens(t *testing.T) {
	for _, st := range []domain.TodoState{domain.TodoDropped, domain.TodoDone} {
		l := domain.TodoList{Items: []domain.TodoItem{{ID: "g", Text: "edited", State: st, Ref: RepoGateRef("o/b")}}}
		if !AddRepoGate(&l, "o/b") {
			t.Fatalf("%s gate: add changed nothing", st)
		}
		if len(l.Items) != 1 || l.Items[0].ID != "g" || l.Items[0].State != domain.TodoPending || l.Items[0].Text != "Repo approved: o/b" {
			t.Fatalf("%s gate: items = %+v, want the same item reopened", st, l.Items)
		}
	}
}

func TestRepoGateClosedAndDropped(t *testing.T) {
	prev := domain.TodoList{Items: []domain.TodoItem{
		{ID: "g1", Text: RepoGateText("o/b"), State: domain.TodoPending, Ref: RepoGateRef("o/b")},
		{ID: "g2", Text: RepoGateText("o/c"), State: domain.TodoPending, Ref: RepoGateRef("o/c")},
		{ID: "g3", Text: RepoGateText("o/d"), State: domain.TodoPending, Ref: RepoGateRef("o/d")},
	}}
	next := domain.TodoList{Items: []domain.TodoItem{
		{ID: "g1", Text: RepoGateText("o/b"), State: domain.TodoDone, Ref: RepoGateRef("o/b")},
		{ID: "g2", Text: RepoGateText("o/c"), State: domain.TodoDropped, Ref: RepoGateRef("o/c")},
		{ID: "g3", Text: RepoGateText("o/d"), State: domain.TodoPending, Ref: RepoGateRef("o/d")},
	}}
	if got := ClosedRepoGates(prev, next); !slices.Equal(got, []string{"o/b"}) {
		t.Fatalf("closed = %v", got)
	}
	if got := DroppedRepoGates(prev, next); !slices.Equal(got, []string{"o/c"}) {
		t.Fatalf("dropped = %v", got)
	}
}

// A session cannot close, drop or rename the repo gate; a merge keeps it.
func TestRepoGateLocked(t *testing.T) {
	prev := domain.TodoList{Items: []domain.TodoItem{{ID: "g", Text: RepoGateText("o/b"), State: domain.TodoPending, Ref: RepoGateRef("o/b")}}}
	for _, st := range []domain.TodoState{domain.TodoDone, domain.TodoDropped} {
		next := domain.TodoList{Items: []domain.TodoItem{{ID: "g", Text: RepoGateText("o/b"), State: st, Ref: RepoGateRef("o/b")}}}
		if err := GuardGate(prev, next); !errors.Is(err, ErrGateLocked) {
			t.Fatalf("session sets the gate %s: %v, want ErrGateLocked", st, err)
		}
	}
	next := domain.TodoList{Items: []domain.TodoItem{{ID: "g", Text: "x", State: domain.TodoDone, Ref: RepoGateRef("o/b")}}}
	if err := ClampGate(prev, &next); err != nil || next.Items[0].State != domain.TodoPending || next.Items[0].Text != RepoGateText("o/b") {
		t.Fatalf("clamp: %v %+v", err, next.Items)
	}
}
