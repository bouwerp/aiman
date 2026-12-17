package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feed"
	"github.com/bouwerp/aiman/internal/feeddb"
	"github.com/bouwerp/aiman/internal/feedsources"
	"github.com/bouwerp/aiman/internal/infra/sqlite"
)

// FeedEvents is feed.db as the feed RPCs read it: the manager's reader plus
// the browser's reads (*feeddb.Reader has every method). Every method
// answers feeddb.ErrNoDatabase while the collector has not created the file.
type FeedEvents interface {
	feed.EventReader
	Health(ctx context.Context) ([]feeddb.Health, error)
	Search(ctx context.Context, q feeddb.SearchQuery) ([]feeddb.SearchHit, bool, error)
	Event(ctx context.Context, id int64) (domain.FeedEvent, error)
	Document(ctx context.Context, eventID int64, offset, limit int) (feeddb.Document, error)
	ByEntity(ctx context.Context, e domain.FeedEntity, beforeID int64, limit int) ([]domain.FeedEvent, error)
	Counts(ctx context.Context, since time.Time) (map[string]feeddb.SubCount, error)
	Requests(ctx context.Context, sub string) ([]feeddb.Request, error)
	Insights(ctx context.Context, q feeddb.InsightQuery) ([]domain.FeedInsight, error)
}

// FeedAccount is one account a subscription may name: a host AWS profile
// (kind aws), the JIRA sites, the gh host, and so on. Detail is shown, never
// a credential.
type FeedAccount struct {
	Kind   domain.FeedSource `json:"kind"`
	Name   string            `json:"name"`
	Detail string            `json:"detail,omitempty"`
}

// FeedDeps is what the feed.* RPCs need. With Enabled false they answer
// feed_status with enabled false and unavailable for the rest.
type FeedDeps struct {
	Enabled bool
	Store   feed.Store
	Events  FeedEvents
	// Sources is the subscription store (feed.sources and feed.source_*).
	Sources feedsources.Store
	// Accounts lists the accounts feed.sources shows and feed.source_add
	// checks; nil skips the check.
	Accounts func(ctx context.Context) ([]FeedAccount, error)
	// Dir is the manager's directory (digest lines live under it).
	Dir string
	// Settings is the feed config block as serve read it.
	Settings any
	Now      func() time.Time
}

// SetFeed wires the feed RPCs.
func (s *Server) SetFeed(d FeedDeps) {
	if d.Now == nil {
		d.Now = time.Now
	}
	s.feed.Store(&d)
}

// FeedBatchChanged publishes the hub event for a batch change.
func (s *Server) FeedBatchChanged(b domain.FeedBatch) {
	s.hub.Publish(SessionEvent{Type: "feed", Batch: b.ID, State: string(b.State)})
}

// FeedContext is context.md's session facts: the visible root sessions,
// narrowed to groups when any are given, with their open to-do texts.
func (s *Server) FeedContext(ctx context.Context, groups []string) ([]feed.SessionFacts, error) {
	sessions, err := s.loadSessions(ctx)
	if err != nil {
		return nil, err
	}
	var keep []domain.Session
	todos := map[string][]string{}
	for _, sess := range sessions {
		if len(groups) > 0 && !slices.Contains(groups, sess.Group) {
			continue
		}
		if sess.AgentEnded {
			continue
		}
		keep = append(keep, sess)
		if s.todos == nil {
			continue
		}
		list, err := s.todos.Get(sess.ID)
		if err != nil {
			continue
		}
		for _, it := range list.Items {
			if it.State == domain.TodoPending || it.State == domain.TodoActive {
				todos[sess.ID] = append(todos[sess.ID], it.Text)
			}
		}
	}
	return feed.SessionFactsFrom(keep, todos), nil
}

// dispatchFeed routes the feed.* methods.
func (s *Server) dispatchFeed(ctx context.Context, req Request) Response {
	d := s.feed.Load()
	if req.Method == "feed.status" {
		return s.handleFeedStatus(ctx, req, d)
	}
	if d == nil || !d.Enabled || d.Store == nil {
		return errResp(req.ID, CodeUnavailable, "the feed is off on this host (feed.enabled)")
	}
	if strings.HasPrefix(req.Method, "feed.source_") {
		return s.dispatchFeedSources(ctx, req, d)
	}
	switch req.Method {
	case "feed.batches":
		return handleFeedBatches(ctx, req, d)
	case "feed.events":
		return handleFeedEvents(ctx, req, d)
	case "feed.search":
		return handleFeedSearch(ctx, req, d)
	case "feed.event":
		return handleFeedEvent(ctx, req, d)
	case "feed.insights":
		return handleFeedInsights(ctx, req, d)
	case "feed.intel":
		return s.handleFeedIntel(ctx, req, d)
	case "feed.sources":
		return s.handleFeedSources(ctx, req, d)
	case "feed.stats":
		return s.handleFeedStats(ctx, req, d)
	default:
		return errResp(req.ID, CodeInvalidParams, "unknown method "+req.Method)
	}
}

func feedParams(req Request, p any) *Response {
	if len(req.Params) == 0 {
		return nil
	}
	if err := json.Unmarshal(req.Params, p); err != nil {
		r := errResp(req.ID, CodeInvalidParams, err.Error())
		return &r
	}
	return nil
}

func feedErr(req Request, err error) Response {
	if errors.Is(err, feeddb.ErrNoDatabase) {
		return errResp(req.ID, CodeUnavailable, "the feed collector has not started (no feed.db yet)")
	}
	return errResp(req.ID, CodeUnavailable, err.Error())
}

func (s *Server) handleFeedStatus(ctx context.Context, req Request, d *FeedDeps) Response {
	out := map[string]any{"type": "feed_status", "enabled": d != nil && d.Enabled}
	if d == nil || !d.Enabled || d.Store == nil {
		out["collector"] = map[string]any{"state": "off", "health": []feeddb.Health{}}
		if d != nil {
			out["settings"] = d.Settings
		}
		return Response{ID: req.ID, Result: out}
	}
	out["settings"] = d.Settings
	now := d.Now()
	collector := map[string]any{"state": "not_started", "health": []feeddb.Health{}}
	if d.Events != nil {
		health, err := d.Events.Health(ctx)
		switch {
		case errors.Is(err, feeddb.ErrNoDatabase):
		case err != nil:
			collector["state"], collector["error"] = "error", err.Error()
		default:
			collector["health"] = nonNilHealth(health)
			collector["state"] = collectorState(health, now)
		}
	}
	out["collector"] = collector
	hw, err := d.Store.FeedHighWater(ctx)
	if err != nil {
		return feedErr(req, err)
	}
	out["high_water"] = hw
	pending := 0
	if d.Events != nil {
		if evs, err := d.Events.After(ctx, hw, 1000); err == nil {
			pending = len(evs)
		}
	}
	out["pending"] = pending
	if bs, err := d.Store.ListFeedBatches(ctx, 1); err == nil && len(bs) == 1 {
		out["last_batch"] = bs[0]
	}
	y, mo, dd := now.Date()
	if n, err := d.Store.DailyFeedBatches(ctx, time.Date(y, mo, dd, 0, 0, 0, 0, now.Location())); err == nil {
		out["batches_today"] = n
	}
	total, _ := s.computeFeedStats(ctx, d, now.Add(-7*24*time.Hour))
	out["stats_7d"] = total
	return Response{ID: req.ID, Result: out}
}

func nonNilHealth(h []feeddb.Health) []feeddb.Health {
	if h == nil {
		return []feeddb.Health{}
	}
	return h
}

// collectorState is "error" when a source's last poll failed, "stale" when
// no source polled in the last 10 minutes, else "ok".
func collectorState(health []feeddb.Health, now time.Time) string {
	if len(health) == 0 {
		return "starting"
	}
	latest := time.Time{}
	for _, h := range health {
		if h.Error != "" {
			return "error"
		}
		if h.LastPoll.After(latest) {
			latest = h.LastPoll
		}
	}
	if now.Sub(latest) > 10*time.Minute {
		return "stale"
	}
	return "ok"
}

// feedBatchPager is the store's batch history page; the repository has it.
type feedBatchPager interface {
	FeedBatchesPage(ctx context.Context, limit int, before int64) ([]sqlite.FeedBatchPage, error)
}

func handleFeedBatches(ctx context.Context, req Request, d *FeedDeps) Response {
	var p struct {
		Limit  int   `json:"limit"`
		Before int64 `json:"before"`
	}
	if r := feedParams(req, &p); r != nil {
		return *r
	}
	pager, ok := d.Store.(feedBatchPager)
	if !ok {
		return errResp(req.ID, CodeUnavailable, "the feed store has no batch history")
	}
	limit := clampLimit(p.Limit, 20, 200)
	bs, err := pager.FeedBatchesPage(ctx, limit, p.Before)
	if err != nil {
		return feedErr(req, err)
	}
	if bs == nil {
		bs = []sqlite.FeedBatchPage{}
	}
	var next int64
	if len(bs) == limit {
		next = bs[len(bs)-1].ID
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "feed_batches", "batches": bs, "next_before": next}}
}

func clampLimit(n, def, max int) int {
	if n <= 0 {
		return def
	}
	return min(n, max)
}

// handleFeedEvents answers events by ids, by batch, or with digest true the
// events of the newest batches, plus every event of a batch that failed twice
// (unprocessed). A digest line the agent wrote replaces the
// event's title.
func handleFeedEvents(ctx context.Context, req Request, d *FeedDeps) Response {
	var p struct {
		Batch  int64   `json:"batch"`
		IDs    []int64 `json:"ids"`
		Digest bool    `json:"digest"`
		Limit  int     `json:"limit"`
	}
	if r := feedParams(req, &p); r != nil {
		return *r
	}
	if d.Events == nil {
		return feedErr(req, feeddb.ErrNoDatabase)
	}
	limit := clampLimit(p.Limit, 200, 1000)
	var evs []domain.FeedEvent
	var err error
	switch {
	case len(p.IDs) > 0:
		evs, err = d.Events.ByIDs(ctx, p.IDs)
	case p.Batch != 0:
		var b domain.FeedBatch
		if b, err = d.Store.GetFeedBatch(ctx, p.Batch); err != nil {
			return errResp(req.ID, CodeNotFound, fmt.Sprintf("no feed batch %d", p.Batch))
		}
		evs, err = d.Events.ByIDs(ctx, b.EventIDs)
	case p.Digest:
		evs, err = feedDigest(ctx, d, limit)
	default:
		return errResp(req.ID, CodeInvalidParams, "feed.events needs ids, batch or digest")
	}
	if err != nil {
		return feedErr(req, err)
	}
	if len(evs) > limit {
		evs = evs[:limit]
	}
	if evs == nil {
		evs = []domain.FeedEvent{}
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "feed_events", "events": evs}}
}

func feedDigest(ctx context.Context, d *FeedDeps, limit int) ([]domain.FeedEvent, error) {
	batches, err := d.Store.ListFeedBatches(ctx, 10)
	if err != nil {
		return nil, err
	}
	var out []domain.FeedEvent
	for _, b := range batches {
		if b.State == feed.BatchRunning || (b.State == feed.BatchFailed && b.Attempts < 2) {
			continue
		}
		evs, err := d.Events.ByIDs(ctx, b.EventIDs)
		if err != nil {
			return nil, err
		}
		lines := feed.ReadDigestLines(d.Dir, b.ID)
		for _, e := range evs {
			if l, ok := lines[e.ID]; ok {
				e.Title = l
			}
			out = append(out, e)
		}
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}
