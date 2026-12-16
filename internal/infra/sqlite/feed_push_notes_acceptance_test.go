//go:build acceptance_fs2

// Acceptance tests for feed-stats P2 (docs/specs/feed-stats.md §3.1, §3.4). Do not edit: the piece's child must make them pass.

package sqlite

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

// A feed note keeps its kind across a restart; other notes have none.
func TestPushNoteIDStoreKind(t *testing.T) {
	r := feedRepo(t)
	ctx := context.Background()
	feedNote := domain.SteerRecord{SessionID: "s1", Author: domain.AuthorAiman, Kind: domain.SteerKindFeed, Text: "[aiman] feed: x", CreatedAt: feedRepoT0}
	plain := domain.SteerRecord{SessionID: "s1", Author: domain.AuthorUser, Text: "hello", CreatedAt: feedRepoT0}
	if err := r.AddSteerNote(ctx, &feedNote); err != nil {
		t.Fatal(err)
	}
	if err := r.AddSteerNote(ctx, &plain); err != nil {
		t.Fatal(err)
	}
	if feedNote.ID == 0 || plain.ID == 0 || feedNote.ID == plain.ID {
		t.Fatalf("ids = %d, %d", feedNote.ID, plain.ID)
	}
	recs, err := r.ListUndeliveredSteerNotes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[int64]string{}
	for _, rec := range recs {
		kinds[rec.ID] = rec.Kind
	}
	if kinds[feedNote.ID] != domain.SteerKindFeed || kinds[plain.ID] != "" {
		t.Errorf("kinds = %v", kinds)
	}
}

func TestPushOutcomeNotesTable(t *testing.T) {
	r := feedRepo(t)
	ctx := context.Background()
	steer := domain.SteerRecord{SessionID: "s1", Author: domain.AuthorAiman, Kind: domain.SteerKindFeed, Text: "[aiman] feed: x", CreatedAt: feedRepoT0}
	if err := r.AddSteerNote(ctx, &steer); err != nil {
		t.Fatal(err)
	}
	n := domain.FeedPushNote{Note: steer.ID, SessionID: "s1", PushedAt: feedRepoT0, Events: []int64{912, 913},
		Subs: []string{"jira/wave"}, Rules: []string{"issue.status"}, Topics: []string{"issue:PROJ-12"}, Facts: []string{"912", "913", "Blocked"}}
	if err := r.AddFeedPushNote(ctx, n); err != nil {
		t.Fatal(err)
	}
	old := domain.FeedPushNote{Note: steer.ID + 100, SessionID: "s2", PushedAt: feedRepoT0.Add(-40 * 24 * time.Hour), Events: []int64{1}, Subs: []string{"github/notifications"}, Rules: []string{"pr.merged"}}
	if err := r.AddFeedPushNote(ctx, old); err != nil {
		t.Fatal(err)
	}

	pend, err := r.PendingFeedPushNotes(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(pend) != 2 || pend[0].Note != old.Note || pend[1].Note != steer.ID {
		t.Fatalf("pending = %+v, want both, oldest first", pend)
	}
	got := pend[1]
	if got.SessionID != "s1" || !got.PushedAt.Equal(feedRepoT0) || !got.DeliveredAt.IsZero() || !slices.Equal(got.Events, []int64{912, 913}) ||
		!slices.Equal(got.Subs, []string{"jira/wave"}) || !slices.Equal(got.Rules, []string{"issue.status"}) ||
		!slices.Equal(got.Topics, []string{"issue:PROJ-12"}) || !slices.Equal(got.Facts, []string{"912", "913", "Blocked"}) {
		t.Errorf("stored note = %+v", got)
	}

	delivered := feedRepoT0.Add(2 * time.Minute)
	if err := r.MarkSteerNotesDelivered(ctx, []int64{steer.ID}, delivered); err != nil {
		t.Fatal(err)
	}
	pend, _ = r.PendingFeedPushNotes(ctx)
	if len(pend) != 2 || !pend[1].DeliveredAt.Equal(delivered) {
		t.Fatalf("pending after delivery = %+v, want DeliveredAt from steer_notes", pend)
	}

	decided := feedRepoT0.Add(5 * time.Minute)
	if err := r.SetFeedPushOutcome(ctx, steer.ID, "opened", "Bash", decided); err != nil {
		t.Fatal(err)
	}
	pend, _ = r.PendingFeedPushNotes(ctx)
	if len(pend) != 1 || pend[0].Note != old.Note {
		t.Errorf("pending after outcome = %+v, want only the undecided note", pend)
	}
	list, err := r.ListFeedPushNotes(ctx, feedRepoT0.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Outcome != "opened" || list[0].Evidence != "Bash" || !list[0].DecidedAt.Equal(decided) {
		t.Errorf("list since a day ago = %+v", list)
	}

	if err := r.PruneFeedPushNotes(ctx, feedRepoT0.Add(-30*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	all, _ := r.ListFeedPushNotes(ctx, time.Time{})
	if len(all) != 1 || all[0].Note != steer.ID {
		t.Errorf("after prune = %+v, want the old note gone", all)
	}
}
