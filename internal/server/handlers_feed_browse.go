package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feeddb"
	"github.com/bouwerp/aiman/internal/usecase"
)

// feedRelatedMax is the most related events feed.event answers.
const feedRelatedMax = 10

// feedSearchHit is one feed.search row: the event with its snippet beside
// its fields.
type feedSearchHit struct {
	domain.FeedEvent
	Snippet string `json:"snippet,omitempty"`
}

// feedReadErr maps a reader error: no feed.db is unavailable, an FTS syntax
// error is invalid_params.
func feedReadErr(req Request, err error) Response {
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "fts5") || strings.Contains(msg, "syntax error") {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	return feedErr(req, err)
}

func handleFeedSearch(ctx context.Context, req Request, d *FeedDeps) Response {
	var p struct {
		Q        string    `json:"q"`
		Kinds    []string  `json:"kinds"`
		Subs     []string  `json:"subs"`
		Accounts []string  `json:"accounts"`
		Entity   string    `json:"entity"`
		Since    time.Time `json:"since"`
		Until    time.Time `json:"until"`
		BeforeID int64     `json:"before_id"`
		Limit    int       `json:"limit"`
	}
	if r := feedParams(req, &p); r != nil {
		return *r
	}
	if d.Events == nil {
		return feedErr(req, feeddb.ErrNoDatabase)
	}
	q := feeddb.SearchQuery{Text: p.Q, Subs: p.Subs, Accounts: p.Accounts, Since: p.Since, Until: p.Until,
		BeforeID: p.BeforeID, Limit: clampLimit(p.Limit, 50, 200)}
	for _, k := range p.Kinds {
		q.Kinds = append(q.Kinds, domain.FeedSource(k))
	}
	if p.Entity != "" {
		e, err := domain.ParseFeedTopic(p.Entity)
		if err != nil {
			return errResp(req.ID, CodeInvalidParams, err.Error())
		}
		q.Entity = &e
	}
	hits, more, err := d.Events.Search(ctx, q)
	if err != nil {
		return feedReadErr(req, err)
	}
	out := make([]feedSearchHit, 0, len(hits))
	for _, h := range hits {
		out = append(out, feedSearchHit{FeedEvent: h.Event, Snippet: h.Snippet})
	}
	var next int64
	if more && len(out) > 0 {
		next = out[len(out)-1].ID
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "feed_search", "events": out, "more": more, "next_before_id": next}}
}

func handleFeedEvent(ctx context.Context, req Request, d *FeedDeps) Response {
	var p struct {
		ID        int64 `json:"id"`
		DocOffset int   `json:"doc_offset"`
	}
	if r := feedParams(req, &p); r != nil {
		return *r
	}
	if p.ID <= 0 {
		return errResp(req.ID, CodeInvalidParams, "feed.event needs id")
	}
	if d.Events == nil {
		return feedErr(req, feeddb.ErrNoDatabase)
	}
	ev, err := d.Events.Event(ctx, p.ID)
	if errors.Is(err, sql.ErrNoRows) {
		return errResp(req.ID, CodeNotFound, fmt.Sprintf("no feed event %d", p.ID))
	}
	if err != nil {
		return feedErr(req, err)
	}
	// document is null, not absent, for an event with no document, so a
	// client that reuses its answer struct does not keep the last page.
	out := map[string]any{"type": "feed_event", "event": ev, "document": nil}
	doc, err := d.Events.Document(ctx, p.ID, p.DocOffset, feeddb.DocumentPage)
	switch {
	case err == nil:
		out["document"] = doc
	case !errors.Is(err, sql.ErrNoRows):
		return feedErr(req, err)
	}
	insights := []domain.FeedInsight{}
	if len(ev.Entities) > 0 {
		var topics []string
		for _, e := range ev.Entities {
			topics = append(topics, e.Topic())
		}
		got, err := d.Events.Insights(ctx, feeddb.InsightQuery{Topics: topics})
		if err != nil {
			return feedErr(req, err)
		}
		insights = append(insights, got...)
	}
	out["insights"] = insights
	related, err := feedRelated(ctx, d, ev)
	if err != nil {
		return feedErr(req, err)
	}
	out["related"] = related
	return Response{ID: req.ID, Result: out}
}

// feedRelated is at most feedRelatedMax other events that share an entity
// with ev, the nearest ids first, then ordered newest first.
func feedRelated(ctx context.Context, d *FeedDeps, ev domain.FeedEvent) ([]domain.FeedEvent, error) {
	seen := map[int64]bool{ev.ID: true}
	var pool []domain.FeedEvent
	for _, e := range ev.Entities {
		older, err := d.Events.ByEntity(ctx, e, ev.ID, feedRelatedMax)
		if err != nil {
			return nil, err
		}
		newer, err := d.Events.ByEntity(ctx, e, 0, 2*feedRelatedMax)
		if err != nil {
			return nil, err
		}
		for _, x := range append(older, newer...) {
			if !seen[x.ID] {
				seen[x.ID] = true
				pool = append(pool, x)
			}
		}
	}
	dist := func(id int64) int64 {
		if id > ev.ID {
			return id - ev.ID
		}
		return ev.ID - id
	}
	sort.SliceStable(pool, func(i, j int) bool { return dist(pool[i].ID) < dist(pool[j].ID) })
	if len(pool) > feedRelatedMax {
		pool = pool[:feedRelatedMax]
	}
	sort.SliceStable(pool, func(i, j int) bool { return pool[i].ID > pool[j].ID })
	if pool == nil {
		pool = []domain.FeedEvent{}
	}
	return pool, nil
}

func handleFeedInsights(ctx context.Context, req Request, d *FeedDeps) Response {
	var p struct {
		Topic    string   `json:"topic"`
		Topics   []string `json:"topics"`
		Kind     string   `json:"kind"`
		Group    string   `json:"group"`
		Day      string   `json:"day"`
		Q        string   `json:"q"`
		Versions bool     `json:"versions"`
		Limit    int      `json:"limit"`
	}
	if r := feedParams(req, &p); r != nil {
		return *r
	}
	switch domain.FeedInsightKind(p.Kind) {
	case "", domain.FeedInsightTopic, domain.FeedInsightDaily:
	default:
		return errResp(req.ID, CodeInvalidParams, "kind must be topic or daily")
	}
	if p.Day != "" {
		if _, err := time.Parse("2006-01-02", p.Day); err != nil {
			return errResp(req.ID, CodeInvalidParams, "day must be YYYY-MM-DD")
		}
	}
	if d.Events == nil {
		return feedErr(req, feeddb.ErrNoDatabase)
	}
	got, err := d.Events.Insights(ctx, feeddb.InsightQuery{Topic: p.Topic, Topics: p.Topics, Kind: domain.FeedInsightKind(p.Kind),
		Group: p.Group, Day: p.Day, Text: p.Q, Versions: p.Versions, Limit: clampLimit(p.Limit, 50, 200)})
	if err != nil {
		return feedReadErr(req, err)
	}
	if got == nil {
		got = []domain.FeedInsight{}
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "feed_insights", "insights": got}}
}

// feedIntelRead is how many events per entity feed.intel reads before the
// intel rules select.
const feedIntelRead = 200

// handleFeedIntel renders the session's .aiman_intel.md: the events of the
// last 14 days on its issue, PR and repositories, at most 20.
func (s *Server) handleFeedIntel(ctx context.Context, req Request, d *FeedDeps) Response {
	sess, fail, ok := s.resolveScopedReq(ctx, req)
	if !ok {
		return fail
	}
	if d.Events == nil {
		return feedErr(req, feeddb.ErrNoDatabase)
	}
	q := s.intelQuery(ctx, sess)
	var ents []domain.FeedEntity
	if q.IssueKey != "" {
		ents = append(ents, domain.FeedEntity{Kind: domain.FeedEntityIssue, Value: q.IssueKey})
	}
	if q.PR != "" {
		ents = append(ents, domain.FeedEntity{Kind: domain.FeedEntityPR, Value: q.PR})
	}
	for _, r := range q.Repos {
		ents = append(ents, domain.FeedEntity{Kind: domain.FeedEntityRepo, Value: r})
	}
	seen := map[int64]bool{}
	var pool []domain.FeedEvent
	for _, e := range ents {
		evs, err := d.Events.ByEntity(ctx, e, 0, feedIntelRead)
		if err != nil {
			return feedErr(req, err)
		}
		for _, ev := range evs {
			if !seen[ev.ID] {
				seen[ev.ID] = true
				pool = append(pool, ev)
			}
		}
	}
	now := d.Now()
	sel := q.Select(pool, now)
	return Response{ID: req.ID, Result: map[string]any{"type": "feed_intel", "markdown": usecase.RenderIntel(sel, now), "count": len(sel)}}
}

// intelQuery is the session's issue, first watched PR and repositories, as
// the push loop reads them.
func (s *Server) intelQuery(ctx context.Context, sess domain.Session) usecase.IntelQuery {
	q := usecase.IntelQuery{IssueKey: strings.TrimSpace(sess.IssueKey)}
	if sess.IsWorkspace() {
		for _, m := range sess.Members {
			if m.Repo != "" {
				q.Repos = append(q.Repos, strings.ToLower(m.Repo))
			}
		}
	} else if sess.RepoName != "" {
		q.Repos = []string{strings.ToLower(sess.RepoName)}
	}
	if loader, ok := s.repo.(prWatchLoader); ok {
		q.PR = s.feedPushPR(ctx, loader, sess)
	}
	return q
}
