//go:build acceptance_fs1

// Acceptance tests for feed-stats P1 (docs/specs/feed-stats.md §2.3). Do not edit: the piece's child must make them pass.

package sqlite

import (
	"context"
	"database/sql"
	"math"
	"path/filepath"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

func TestBatchCostColumnsRoundTrip(t *testing.T) {
	r := feedRepo(t)
	ctx := context.Background()
	b, err := r.CutFeedBatch(ctx, domain.FeedBatch{EventIDs: []int64{1, 2}, UpToEventID: 2, State: "running", StartedAt: feedRepoT0})
	if err != nil {
		t.Fatal(err)
	}
	b.State, b.Calls, b.TokensIn, b.TokensOut, b.TokensCache, b.CostUSD, b.DurationMS = "done", 2, 1200, 340, 9000, 0.0425, 61500
	if err := r.UpdateFeedBatch(ctx, b); err != nil {
		t.Fatal(err)
	}
	check := func(where string, got domain.FeedBatch) {
		t.Helper()
		if got.Calls != 2 || got.TokensIn != 1200 || got.TokensOut != 340 || got.TokensCache != 9000 || math.Abs(got.CostUSD-0.0425) > 1e-12 || got.DurationMS != 61500 {
			t.Errorf("%s: batch = %+v", where, got)
		}
	}
	got, err := r.GetFeedBatch(ctx, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	check("get", got)
	list, err := r.ListFeedBatches(ctx, 5)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	check("list", list[0])
}

// An older database gains the columns with zero values.
func TestBatchCostColumnsMigrate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aiman.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{
		`CREATE TABLE feed_batches(
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			event_ids TEXT NOT NULL,
			up_to_event_id INTEGER NOT NULL,
			state TEXT NOT NULL,
			attempts INTEGER NOT NULL DEFAULT 0,
			agent TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL DEFAULT '',
			error TEXT NOT NULL DEFAULT '',
			started_at INTEGER NOT NULL,
			ended_at INTEGER NOT NULL DEFAULT 0
		);`,
		`INSERT INTO feed_batches(event_ids, up_to_event_id, state, started_at) VALUES ('[7]', 7, 'done', 1);`,
	} {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	r, err := NewRepository(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	got, err := r.GetFeedBatch(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.Calls != 0 || got.CostUSD != 0 || got.UpToEventID != 7 {
		t.Errorf("migrated batch = %+v", got)
	}
}
