package server

import (
	"context"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedpush"
)

// FeedStats is what the feed cost and how much of it sessions acted on over
// a period (docs/specs/feed-stats.md §6.1).
type FeedStats struct {
	CostUSD float64 `json:"cost_usd"`
	Batches int     `json:"batches"`
	// CostUnpriced counts batches that ran an agent but report no tokens or
	// cost (an unparsed or unpriced reply): their cost is unknown, not zero.
	CostUnpriced int      `json:"cost_unpriced_batches,omitempty"`
	Pushes       int      `json:"pushes"`
	Opened       int      `json:"opened"`
	Referenced   int      `json:"referenced"`
	Ignored      int      `json:"ignored"`
	Pending      int      `json:"pending"`
	Excluded     int      `json:"excluded"`
	ActedRate    *float64 `json:"acted_rate"`
	Quiet        []string `json:"quiet,omitempty"`
}

// feedStatsTotal is the totals with the two figures only they carry.
type feedStatsTotal struct {
	FeedStats
	IntelReads   int      `json:"intel_reads"`
	CostPerActed *float64 `json:"cost_per_acted"`
}

// feedStatsSub is one subscription's stats.
type feedStatsSub struct {
	ID string `json:"id"`
	FeedStats
}

type feedPushNoteLister interface {
	ListFeedPushNotes(ctx context.Context, since time.Time) ([]domain.FeedPushNote, error)
}

type feedDigestReader interface {
	FeedDigests(ctx context.Context, ids []int64) ([]domain.FeedEvent, error)
}

type eventKindCounter interface {
	CountSessionEventsByKind(ctx context.Context, kind domain.EventKind, since time.Time) (int, error)
}

func (st *FeedStats) finish() {
	if rated := st.Opened + st.Referenced + st.Ignored; rated > 0 {
		r := float64(st.Opened) / float64(rated)
		st.ActedRate = &r
	}
}

// computeFeedStats reads batches and push notes since since and returns the
// totals and one entry per subscription id seen.
func (s *Server) computeFeedStats(ctx context.Context, d *FeedDeps, since time.Time) (feedStatsTotal, map[string]*FeedStats) {
	total := feedStatsTotal{}
	subs := map[string]*FeedStats{}
	get := func(id string) *FeedStats {
		if subs[id] == nil {
			subs[id] = &FeedStats{}
		}
		return subs[id]
	}
	if bs, err := d.Store.ListFeedBatches(ctx, 5000); err == nil {
		for _, b := range bs {
			if b.StartedAt.Before(since) {
				continue
			}
			s.addBatchStats(ctx, d, b, &total.FeedStats, get)
		}
	}
	if l, ok := s.repo.(feedPushNoteLister); ok {
		if notes, err := l.ListFeedPushNotes(ctx, since); err == nil {
			for _, n := range notes {
				addNote(&total.FeedStats, n.Outcome)
				for _, sub := range n.Subs {
					addNote(get(sub), n.Outcome)
				}
			}
		}
	}
	if p := s.feedPusher.Load(); p != nil {
		for _, k := range p.Quiet() {
			if sub, rule, ok := strings.Cut(k, "|"); ok {
				st := get(sub)
				st.Quiet = append(st.Quiet, rule)
			}
		}
	}
	total.finish()
	for _, st := range subs {
		st.finish()
	}
	if c, ok := s.repo.(eventKindCounter); ok {
		total.IntelReads, _ = c.CountSessionEventsByKind(ctx, domain.EventFeedIntelRead, since)
	}
	if total.Opened > 0 {
		v := total.CostUSD / float64(total.Opened)
		total.CostPerActed = &v
	}
	return total, subs
}

func addNote(st *FeedStats, outcome string) {
	st.Pushes++
	switch outcome {
	case feedpush.OutcomeOpened:
		st.Opened++
	case feedpush.OutcomeReferenced:
		st.Referenced++
	case feedpush.OutcomeIgnored:
		st.Ignored++
	case feedpush.OutcomeUndelivered, feedpush.OutcomeUnknown:
		st.Excluded++
	default:
		st.Pending++
	}
}

// addBatchStats adds a batch to the totals and splits its cost evenly over
// its events' subscriptions.
func (s *Server) addBatchStats(ctx context.Context, d *FeedDeps, b domain.FeedBatch, total *FeedStats, get func(string) *FeedStats) {
	unpriced := b.Calls > 0 && b.CostUSD == 0 && b.TokensIn == 0 && b.TokensOut == 0 && b.TokensCache == 0
	total.CostUSD += b.CostUSD
	total.Batches++
	if unpriced {
		total.CostUnpriced++
	}
	if len(b.EventIDs) == 0 {
		return
	}
	var pos, neg []int64
	for _, id := range b.EventIDs {
		if id < 0 {
			neg = append(neg, id)
		} else {
			pos = append(pos, id)
		}
	}
	subOf := map[int64]string{}
	if d.Events != nil && len(pos) > 0 {
		if evs, err := d.Events.ByIDs(ctx, pos); err == nil {
			for _, e := range evs {
				subOf[e.ID] = e.Sub
			}
		}
	}
	if r, ok := d.Store.(feedDigestReader); ok && len(neg) > 0 {
		if evs, err := r.FeedDigests(ctx, neg); err == nil {
			for _, e := range evs {
				subOf[e.ID] = e.Sub
			}
		}
	}
	share := b.CostUSD / float64(len(b.EventIDs))
	seen := map[string]bool{}
	for _, id := range b.EventIDs {
		sub := subOf[id]
		if sub == "" {
			continue
		}
		st := get(sub)
		st.CostUSD += share
		if !seen[sub] {
			seen[sub] = true
			st.Batches++
			if unpriced {
				st.CostUnpriced++
			}
		}
	}
}

// handleFeedStats answers feed.stats {days?}.
func (s *Server) handleFeedStats(ctx context.Context, req Request, d *FeedDeps) Response {
	var p struct {
		Days *int `json:"days"`
	}
	if r := feedParams(req, &p); r != nil {
		return *r
	}
	days := 7
	if p.Days != nil {
		days = *p.Days
	}
	if days < 1 || days > 90 {
		return errResp(req.ID, CodeInvalidParams, "days must be 1-90")
	}
	since := d.Now().Add(-time.Duration(days) * 24 * time.Hour)
	total, per := s.computeFeedStats(ctx, d, since)
	rows := []feedStatsSub{}
	ids := map[string]bool{}
	if file, err := d.Sources.Load(); err == nil {
		for _, sub := range file.Subscriptions {
			ids[sub.ID] = true
			st := per[sub.ID]
			if st == nil {
				st = &FeedStats{}
			}
			rows = append(rows, feedStatsSub{ID: sub.ID, FeedStats: *st})
		}
	}
	for id, st := range per {
		if !ids[id] {
			rows = append(rows, feedStatsSub{ID: id, FeedStats: *st})
		}
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "feed_stats", "days": days, "since": since, "total": total, "subs": rows}}
}
