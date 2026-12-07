package sqlite

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

var feedRepoT0 = time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)

func feedRepo(t *testing.T) *Repository {
	t.Helper()
	r, err := NewRepository(filepath.Join(t.TempDir(), "aiman.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	return r
}

func TestFeedCutBatchSetsHighWater(t *testing.T) {
	r := feedRepo(t)
	ctx := context.Background()
	hw, err := r.FeedHighWater(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if hw != 0 {
		t.Fatalf("high water before any batch = %d, want 0", hw)
	}

	b, err := r.CutFeedBatch(ctx, domain.FeedBatch{EventIDs: []int64{3, 5, 9}, UpToEventID: 9, State: "running", StartedAt: feedRepoT0})
	if err != nil {
		t.Fatal(err)
	}
	if b.ID == 0 {
		t.Fatal("cut batch has no id")
	}
	if hw, _ = r.FeedHighWater(ctx); hw != 9 {
		t.Fatalf("high water = %d, want 9", hw)
	}
	got, err := r.GetFeedBatch(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.EventIDs, []int64{3, 5, 9}) || got.UpToEventID != 9 || got.State != "running" || !got.StartedAt.Equal(feedRepoT0) {
		t.Fatalf("batch = %+v", got)
	}

	b2, err := r.CutFeedBatch(ctx, domain.FeedBatch{EventIDs: []int64{12}, UpToEventID: 12, State: "running", StartedAt: feedRepoT0.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if hw, _ = r.FeedHighWater(ctx); hw != 12 {
		t.Fatalf("high water = %d, want 12", hw)
	}

	running, err := r.RunningFeedBatches(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(running) != 2 {
		t.Fatalf("running = %+v", running)
	}
	b.State, b.Summary, b.Attempts, b.EndedAt = "done", "two drafts", 1, feedRepoT0.Add(30*time.Second)
	if err := r.UpdateFeedBatch(ctx, b); err != nil {
		t.Fatal(err)
	}
	if running, _ = r.RunningFeedBatches(ctx); len(running) != 1 || running[0].ID != b2.ID {
		t.Fatalf("running after done = %+v", running)
	}
	list, err := r.ListFeedBatches(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != b2.ID || list[1].Summary != "two drafts" || list[1].Attempts != 1 {
		t.Fatalf("batches newest first = %+v", list)
	}
	if n, err := r.DailyFeedBatches(ctx, feedRepoT0.Add(-time.Hour)); err != nil || n != 2 {
		t.Fatalf("daily batches = %d, %v; want 2", n, err)
	}
}
