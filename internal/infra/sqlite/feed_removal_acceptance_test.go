//go:build acceptance_p8

// Acceptance tests for intel-feed P8 (docs/specs/intel-feed.md §8). Do not edit: the piece's child must make them pass.

package sqlite

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

func feedTables(t *testing.T, r *Repository) map[string]bool {
	t.Helper()
	rows, err := r.DB().Query(`SELECT name FROM sqlite_master WHERE type = 'table'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out[n] = true
	}
	return out
}

// An older database with feed_actions and feed_holds loses both tables on
// open; feed_batches, feed_state and feed_digests and their rows stay.
func TestFeedActionTablesDropped(t *testing.T) {
	path := filepath.Join(t.TempDir(), "aiman.db")
	r, err := NewRepository(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS feed_actions(id INTEGER PRIMARY KEY AUTOINCREMENT, batch_id INTEGER, kind TEXT)`,
		`CREATE TABLE IF NOT EXISTS feed_holds(thread_key TEXT PRIMARY KEY, until_event_id INTEGER)`,
	} {
		if _, err := r.DB().ExecContext(ctx, q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	b, err := r.CutFeedBatch(ctx, domain.FeedBatch{EventIDs: []int64{1, 2}, UpToEventID: 2, State: "running", StartedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}

	r, err = NewRepository(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	tables := feedTables(t, r)
	for _, gone := range []string{"feed_actions", "feed_holds"} {
		if tables[gone] {
			t.Errorf("table %s still exists", gone)
		}
	}
	for _, kept := range []string{"feed_batches", "feed_state", "feed_digests"} {
		if !tables[kept] {
			t.Errorf("table %s is missing", kept)
		}
	}
	got, err := r.GetFeedBatch(ctx, b.ID)
	if err != nil || got.UpToEventID != 2 {
		t.Errorf("batch after reopen %+v, %v; want it kept", got, err)
	}
	if hw, err := r.FeedHighWater(ctx); err != nil || hw != 2 {
		t.Errorf("high water %d, %v; want 2", hw, err)
	}
}

func TestFeedActionMethodsRemoved(t *testing.T) {
	typ := reflect.TypeOf(&Repository{})
	for _, m := range []string{
		"InsertFeedAction", "UpdateFeedAction", "GetFeedAction", "ListFeedActions",
		"OpenFeedActionEventFloor", "HoldFeedThread", "FeedThreadHeld",
	} {
		if _, ok := typ.MethodByName(m); ok {
			t.Errorf("Repository still has %s", m)
		}
	}
}
