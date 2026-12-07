//go:build acceptance_p8

// Acceptance tests for intel-feed P8 (docs/specs/intel-feed.md §8). Do not edit: the piece's child must make them pass.

package feed_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/agentjob"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feed"
)

var p8T0 = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func TestFeedActionFilesRemoved(t *testing.T) {
	for _, f := range []string{"act.go", "dismiss.go", "trace.go", "memory.go"} {
		if _, err := os.Stat(f); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still exists (%v)", f, err)
		}
	}
}

func TestFeedTypesWithoutActions(t *testing.T) {
	fields := []struct {
		typ   reflect.Type
		names []string
	}{
		{reflect.TypeOf(feed.ManagerOptions{}), []string{"ActionTTL", "OnAction", "SetFloor"}},
		{reflect.TypeOf(feed.BatchInput{}), []string{"Memory", "Decisions"}},
		{reflect.TypeOf(feed.Reply{}), []string{"Actions", "MemoryOps"}},
	}
	for _, f := range fields {
		for _, n := range f.names {
			if _, ok := f.typ.FieldByName(n); ok {
				t.Errorf("%s still has field %s", f.typ, n)
			}
		}
	}
	methods := []struct {
		typ   reflect.Type
		names []string
	}{
		{reflect.TypeOf((*feed.EventReader)(nil)).Elem(), []string{"Mutes"}},
		{reflect.TypeOf((*feed.Store)(nil)).Elem(), []string{
			"InsertFeedAction", "UpdateFeedAction", "GetFeedAction", "ListFeedActions",
			"OpenFeedActionEventFloor", "HoldFeedThread", "FeedThreadHeld",
		}},
		{reflect.TypeOf(&feed.Manager{}), []string{"Memory", "Decisions", "WakeSnoozed", "Act", "Dismiss", "Trace"}},
	}
	for _, m := range methods {
		for _, n := range m.names {
			if _, ok := m.typ.MethodByName(n); ok {
				t.Errorf("%s still has method %s", m.typ, n)
			}
		}
	}
}

// A reply that still carries actions parses; the actions are ignored.
func TestFeedReplyIgnoresActions(t *testing.T) {
	r, err := feed.ParseReply(`thinking…
{"actions":[{"kind":"slack_draft","priority":"high","answers":[1],"options":[{"label":"x","params":{}}]}],
 "digest":[],"memory_ops":[{"op":"add","text":"y"}],"summary":"two PRs merged"}`)
	if err != nil {
		t.Fatal(err)
	}
	if r.Summary != "two PRs merged" {
		t.Errorf("summary %q", r.Summary)
	}
}

// p8Events is feed.db as serve reads it, without mutes.
type p8Events struct{ events []domain.FeedEvent }

func (f *p8Events) After(_ context.Context, afterID int64, limit int) ([]domain.FeedEvent, error) {
	var out []domain.FeedEvent
	for _, e := range f.events {
		if e.ID > afterID && (limit <= 0 || len(out) < limit) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *p8Events) ByIDs(_ context.Context, ids []int64) ([]domain.FeedEvent, error) {
	var out []domain.FeedEvent
	for _, e := range f.events {
		if slices.Contains(ids, e.ID) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (f *p8Events) Thread(context.Context, string, int64, int) ([]domain.FeedEvent, error) {
	return nil, nil
}

// p8Store holds the batch methods only: after P8 feed.Store has no action,
// hold or floor method.
type p8Store struct {
	mu      sync.Mutex
	batches []domain.FeedBatch
	high    int64
}

func (s *p8Store) CutFeedBatch(_ context.Context, b domain.FeedBatch) (domain.FeedBatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b.ID = int64(len(s.batches) + 1)
	s.batches = append(s.batches, b)
	s.high = b.UpToEventID
	return b, nil
}

func (s *p8Store) FeedHighWater(context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.high, nil
}

func (s *p8Store) UpdateFeedBatch(_ context.Context, b domain.FeedBatch) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.batches {
		if s.batches[i].ID == b.ID {
			s.batches[i] = b
			return nil
		}
	}
	return errors.New("no such batch")
}

func (s *p8Store) GetFeedBatch(_ context.Context, id int64) (domain.FeedBatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.batches {
		if b.ID == id {
			return b, nil
		}
	}
	return domain.FeedBatch{}, errors.New("no such batch")
}

func (s *p8Store) ListFeedBatches(_ context.Context, limit int) ([]domain.FeedBatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.batches)
	slices.Reverse(out)
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

func (s *p8Store) RunningFeedBatches(context.Context) ([]domain.FeedBatch, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.FeedBatch
	for _, b := range s.batches {
		if b.State == "running" {
			out = append(out, b)
		}
	}
	return out, nil
}

func (s *p8Store) DailyFeedBatches(_ context.Context, since time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, b := range s.batches {
		if !b.StartedAt.Before(since) {
			n++
		}
	}
	return n, nil
}

// The batch loop keeps running after P8: a reply with actions stores its
// summary, and the run's directory holds no decisions.md or memory.md.
func TestFeedBatchKeepsSummaryWithoutActions(t *testing.T) {
	events := &p8Events{}
	for i := int64(1); i <= 3; i++ {
		events.events = append(events.events, domain.FeedEvent{
			ID: i, Source: domain.FeedKindSlack, Sub: "slack/main", Account: "main", ExternalID: fmt.Sprintf("C1/%d", i),
			At: p8T0.Add(time.Duration(i) * time.Second), Actor: "U1", Kind: "message",
			Title: fmt.Sprintf("title-%d", i), Body: fmt.Sprintf("body-%d", i), ThreadKey: fmt.Sprintf("slack:C1/%d", i),
			Class: "direct", Channel: "C1",
		})
	}
	store := &p8Store{}
	var files []string
	run := func(_ context.Context, j agentjob.Job) (agentjob.JobResult, error) {
		entries, _ := os.ReadDir(j.Dir)
		for _, e := range entries {
			files = append(files, e.Name())
		}
		out := `{"actions":[{"kind":"read","priority":"high","answers":[1],"options":[{"label":"x","params":{"url":"https://x","why":"y"}}]}],"digest":[],"memory_ops":[],"summary":"three messages"}`
		return agentjob.JobResult{Stdout: out, Agent: j.Agent}, nil
	}
	dir := t.TempDir()
	m, err := feed.NewManager(feed.ManagerOptions{
		Events: events, Store: store, RunJob: run, Now: func() time.Time { return p8T0.Add(time.Hour) },
		Dir: dir, Agent: "claude", Interval: 5 * time.Minute, UrgentGap: time.Minute, DailyBatches: 150,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = m.Tick(context.Background())
	if len(store.batches) != 1 {
		t.Fatalf("%d batches, want 1", len(store.batches))
	}
	b := store.batches[0]
	if b.State != "done" || b.Summary != "three messages" {
		t.Errorf("batch %+v, want done with the summary", b)
	}
	for _, gone := range []string{"decisions.md", "memory.md"} {
		if slices.Contains(files, gone) {
			t.Errorf("run directory holds %s (files %v)", gone, files)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "memory.md")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("feed directory holds memory.md (%v)", err)
	}
}
