package server

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feed"
	"github.com/bouwerp/aiman/internal/feeddb"
	"github.com/bouwerp/aiman/internal/infra/sqlite"
)

type feedFakeEvents struct {
	events []domain.FeedEvent
	health []feeddb.Health
	noDB   bool
}

func (f *feedFakeEvents) err() error {
	if f.noDB {
		return feeddb.ErrNoDatabase
	}
	return nil
}

func (f *feedFakeEvents) After(_ context.Context, after int64, limit int) ([]domain.FeedEvent, error) {
	var out []domain.FeedEvent
	for _, e := range f.events {
		if e.ID > after {
			out = append(out, e)
		}
	}
	return out, f.err()
}

func (f *feedFakeEvents) ByIDs(_ context.Context, ids []int64) ([]domain.FeedEvent, error) {
	var out []domain.FeedEvent
	for _, e := range f.events {
		for _, id := range ids {
			if e.ID == id {
				out = append(out, e)
			}
		}
	}
	return out, f.err()
}

func (f *feedFakeEvents) Thread(context.Context, string, int64, int) ([]domain.FeedEvent, error) {
	return nil, f.err()
}

func (f *feedFakeEvents) Health(context.Context) ([]feeddb.Health, error) { return f.health, f.err() }

func (f *feedFakeEvents) Search(context.Context, feeddb.SearchQuery) ([]feeddb.SearchHit, bool, error) {
	return nil, false, f.err()
}

func (f *feedFakeEvents) Event(context.Context, int64) (domain.FeedEvent, error) {
	return domain.FeedEvent{}, f.err()
}

func (f *feedFakeEvents) Document(context.Context, int64, int, int) (feeddb.Document, error) {
	return feeddb.Document{}, f.err()
}

func (f *feedFakeEvents) ByEntity(context.Context, domain.FeedEntity, int64, int) ([]domain.FeedEvent, error) {
	return nil, f.err()
}

func (f *feedFakeEvents) Counts(context.Context, time.Time) (map[string]feeddb.SubCount, error) {
	return nil, f.err()
}

func (f *feedFakeEvents) Requests(context.Context, string) ([]feeddb.Request, error) {
	return nil, f.err()
}

func (f *feedFakeEvents) Insights(context.Context, feeddb.InsightQuery) ([]domain.FeedInsight, error) {
	return nil, f.err()
}

type feedRig struct {
	srv    *Server
	repo   *sqlite.Repository
	events *feedFakeEvents
	dir    string
}

func newFeedRig(t *testing.T) *feedRig {
	t.Helper()
	repo, err := sqlite.NewRepository(filepath.Join(shortTempDir(t), "aiman.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	dir := t.TempDir()
	r := &feedRig{
		srv: New(nil, repo, nil, nil, nil, nil, "test"), repo: repo, dir: dir,
		events: &feedFakeEvents{},
	}
	r.srv.SetFeed(FeedDeps{Enabled: true, Store: repo, Events: r.events, Dir: dir,
		Settings: map[string]any{"interval": "5m"}})
	return r
}

func feedEv(id int64) domain.FeedEvent {
	return domain.FeedEvent{ID: id, Source: "slack", ExternalID: "C1/1", Actor: "U1", Kind: "message", Body: "b", ThreadKey: "slack:C1/1", Class: "direct"}
}

func TestFeedOffAnswersStatusOnly(t *testing.T) {
	srv := New(nil, testRepo(t), nil, nil, nil, nil, "test")
	var st map[string]any
	rpcOK(t, srv, "", "feed.status", nil, &st)
	if st["type"] != "feed_status" || st["enabled"] != false {
		t.Errorf("status = %v", st)
	}
	if resp := rpc(t, srv, "", "feed.batches", nil); resp.Error == nil || resp.Error.Code != CodeUnavailable {
		t.Errorf("feed.batches with the feed off = %+v, want unavailable", resp.Error)
	}
}

func TestFeedStatusCounts(t *testing.T) {
	r := newFeedRig(t)
	ctx := context.Background()
	r.events.events = []domain.FeedEvent{feedEv(1), feedEv(2), feedEv(3)}
	r.events.health = []feeddb.Health{{Source: "slack", LastPoll: time.Now(), LastOK: time.Now()}}
	b, err := r.repo.CutFeedBatch(ctx, domain.FeedBatch{EventIDs: []int64{1}, UpToEventID: 1, State: "done", Attempts: 1, StartedAt: time.Now(), EndedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		Enabled      bool             `json:"enabled"`
		Collector    map[string]any   `json:"collector"`
		HighWater    int64            `json:"high_water"`
		Pending      int              `json:"pending"`
		LastBatch    domain.FeedBatch `json:"last_batch"`
		BatchesToday int              `json:"batches_today"`
		Settings     map[string]any   `json:"settings"`
	}
	rpcOK(t, r.srv, "", "feed.status", nil, &st)
	if !st.Enabled || st.HighWater != 1 || st.Pending != 2 || st.LastBatch.ID != b.ID {
		t.Errorf("status = %+v", st)
	}
	if st.Collector["state"] != "ok" || st.Settings["interval"] != "5m" {
		t.Errorf("collector %v settings %v", st.Collector, st.Settings)
	}
	r.events.noDB = true
	rpcOK(t, r.srv, "", "feed.status", nil, &st)
	if st.Collector["state"] != "not_started" {
		t.Errorf("collector without feed.db = %v, want not_started", st.Collector)
	}
}

func TestFeedEvents(t *testing.T) {
	r := newFeedRig(t)
	ctx := context.Background()
	r.events.events = []domain.FeedEvent{feedEv(1), feedEv(2)}
	b, _ := r.repo.CutFeedBatch(ctx, domain.FeedBatch{EventIDs: []int64{1, 2}, UpToEventID: 2, State: "done", Attempts: 1, StartedAt: time.Now()})
	var evs struct {
		Events []domain.FeedEvent `json:"events"`
	}
	rpcOK(t, r.srv, "", "feed.events", map[string]any{"batch": b.ID}, &evs)
	if len(evs.Events) != 2 {
		t.Errorf("batch events = %+v", evs)
	}
	rpcOK(t, r.srv, "", "feed.events", map[string]any{"digest": true}, &evs)
	if len(evs.Events) != 2 {
		t.Errorf("digest = %+v, want both events", evs)
	}
}

func TestFeedDigestIDsResolve(t *testing.T) {
	r := newFeedRig(t)
	ctx := context.Background()
	d1, err := r.repo.SaveFeedDigest(ctx, []int64{5, 6}, domain.FeedEvent{ID: 6, Kind: feed.DigestKind, Channel: "C1", Body: "x"})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := r.repo.SaveFeedDigest(ctx, []int64{7}, domain.FeedEvent{ID: 7, Kind: feed.DigestKind, Channel: "C2"})
	if err != nil {
		t.Fatal(err)
	}
	if d1.ID != -1 || d2.ID != -2 {
		t.Fatalf("digest ids %d, %d; want -1, -2", d1.ID, d2.ID)
	}
	rd := feed.DigestReader{EventReader: &feedFakeEvents{events: []domain.FeedEvent{feedEv(3)}}, Digests: r.repo}
	evs, err := rd.ByIDs(ctx, []int64{3, -2, -1})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 3 || evs[0].ID != 3 || evs[1].ID != -2 || evs[2].ID != -1 || evs[2].Channel != "C1" {
		t.Errorf("ByIDs = %+v", evs)
	}
}
