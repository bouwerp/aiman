package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feeddb"
	"github.com/bouwerp/aiman/internal/feedsources"
)

// CodeFeedSourceExists refuses feed.source_add for an id the store holds.
const CodeFeedSourceExists = "feed_source_exists"

// feedRequestWait is how long wait:true holds a request call.
const feedRequestWait = 20 * time.Second

// feedRequestPoll is how often a waiting call reads the request row.
var feedRequestPoll = 100 * time.Millisecond

// feedAWSKinds are the kinds feed.source_add with kind "aws" adds.
var feedAWSKinds = []domain.FeedSource{domain.FeedKindAWSStacks, domain.FeedKindAWSAlarms, domain.FeedKindAWSLogs, domain.FeedKindAWSTrail}

// feedFailure is an error the store callback returns with its RPC code.
type feedFailure struct {
	code string
	msg  string
}

func (f *feedFailure) Error() string { return f.msg }

func feedFail(code, format string, args ...any) error {
	return &feedFailure{code: code, msg: fmt.Sprintf(format, args...)}
}

// feedUpdateErr maps an Update error: a feedFailure keeps its code, a
// validation error of the file is invalid_params.
func feedUpdateErr(req Request, err error) Response {
	var f *feedFailure
	if errors.As(err, &f) {
		return errResp(req.ID, f.code, f.msg)
	}
	if strings.Contains(err.Error(), "subscription ") || strings.Contains(err.Error(), "request ") {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	return errResp(req.ID, CodeUnavailable, err.Error())
}

// feedRequestView is a request as the RPCs answer it.
type feedRequestView struct {
	ID        string          `json:"id"`
	Sub       string          `json:"sub"`
	Op        string          `json:"op"`
	State     string          `json:"state"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     string          `json:"error,omitempty"`
	StartedAt *time.Time      `json:"started_at,omitempty"`
	EndedAt   *time.Time      `json:"ended_at,omitempty"`
}

func requestView(r feeddb.Request) feedRequestView {
	v := feedRequestView{ID: r.ID, Sub: r.Sub, Op: r.Op, State: r.State, Error: r.Error}
	if r.Result != "" && json.Valid([]byte(r.Result)) {
		v.Result = json.RawMessage(r.Result)
	}
	if !r.StartedAt.IsZero() {
		t := r.StartedAt
		v.StartedAt = &t
	}
	if !r.EndedAt.IsZero() {
		t := r.EndedAt
		v.EndedAt = &t
	}
	return v
}

func queuedView(q feedsources.Request) feedRequestView {
	return feedRequestView{ID: q.ID, Sub: q.Sub, Op: string(q.Op), State: "queued"}
}

// feedHealthView is a subscription's poll health.
type feedHealthView struct {
	LastPoll *time.Time `json:"last_poll,omitempty"`
	LastOK   *time.Time `json:"last_ok,omitempty"`
	Error    string     `json:"error,omitempty"`
	Calls    int        `json:"calls"`
	Fails    int        `json:"fails"`
}

// feedSubView is one feed.sources row.
type feedSubView struct {
	ID          string            `json:"id"`
	Kind        domain.FeedSource `json:"kind"`
	Name        string            `json:"name"`
	Account     string            `json:"account"`
	Enabled     bool              `json:"enabled"`
	PausedUntil *time.Time        `json:"paused_until,omitempty"`
	Interval    string            `json:"interval"`
	Retention   string            `json:"retention,omitempty"`
	Condense    bool              `json:"condense"`
	Push        bool              `json:"push"`
	Scope       feedsources.Scope `json:"scope"`
	State       string            `json:"state"`
	Detail      string            `json:"detail,omitempty"`
	Health      feedHealthView    `json:"health"`
	Events7d    int               `json:"events_7d"`
	LastEvent   *time.Time        `json:"last_event,omitempty"`
	Requests    []feedRequestView `json:"requests"`
	Stats7d     *FeedStats        `json:"stats_7d,omitempty"`
}

func fmtInterval(d time.Duration) string {
	s := d.String()
	s = strings.TrimSuffix(s, "0s")
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// subView is the subscription with its health, counts and requests; any of
// them may be absent.
func subView(s feedsources.Subscription, h *feeddb.Health, c feeddb.SubCount, reqs []feedRequestView, now time.Time) feedSubView {
	v := feedSubView{ID: s.ID, Kind: s.Kind, Name: s.Name, Account: s.Account, Enabled: s.Enabled,
		Interval: fmtInterval(s.IntervalOrDefault()), Retention: s.Retention, Condense: s.CondenseOn(), Push: s.PushOn(),
		Scope: s.Scope, Events7d: c.Events, Requests: reqs}
	if v.Requests == nil {
		v.Requests = []feedRequestView{}
	}
	if !s.PausedUntil.IsZero() {
		t := s.PausedUntil
		v.PausedUntil = &t
	}
	if !c.Last.IsZero() {
		t := c.Last
		v.LastEvent = &t
	}
	switch {
	case !s.Enabled:
		v.State = "off"
	case s.Paused(now):
		v.State = "paused"
	case h != nil && h.State != "":
		v.State, v.Detail = h.State, h.Detail
	default:
		v.State = "waiting"
	}
	if h != nil {
		v.Health = feedHealthView{Error: h.Error, Calls: h.Calls, Fails: h.Fails}
		if !h.LastPoll.IsZero() {
			t := h.LastPoll
			v.Health.LastPoll = &t
		}
		if !h.LastOK.IsZero() {
			t := h.LastOK
			v.Health.LastOK = &t
		}
		if v.State == "off" || v.State == "paused" {
			v.Detail = ""
		}
	}
	return v
}

// feedAccountFamily is the account family of a kind: every aws_* kind uses
// an aws account.
func feedAccountFamily(k domain.FeedSource) domain.FeedSource {
	if strings.HasPrefix(string(k), "aws_") {
		return "aws"
	}
	return k
}

func (s *Server) handleFeedSources(ctx context.Context, req Request, d *FeedDeps) Response {
	file, err := d.Sources.Load()
	if err != nil {
		return errResp(req.ID, CodeUnavailable, err.Error())
	}
	now := d.Now()
	health := map[string]feeddb.Health{}
	counts := map[string]feeddb.SubCount{}
	dbReqs := map[string][]feedRequestView{}
	ran := map[string]bool{}
	if d.Events != nil {
		if hs, err := d.Events.Health(ctx); err == nil {
			for _, h := range hs {
				health[string(h.Source)] = h
			}
		} else if !errors.Is(err, feeddb.ErrNoDatabase) {
			return feedErr(req, err)
		}
		if c, err := d.Events.Counts(ctx, now.Add(-7*24*time.Hour)); err == nil {
			counts = c
		}
		if rs, err := d.Events.Requests(ctx, ""); err == nil {
			for _, r := range rs {
				ran[r.ID] = true
				dbReqs[r.Sub] = append(dbReqs[r.Sub], requestView(r))
			}
		}
	}
	for _, q := range file.Requests {
		if !ran[q.ID] {
			dbReqs[q.Sub] = append([]feedRequestView{queuedView(q)}, dbReqs[q.Sub]...)
		}
	}
	_, stats := s.computeFeedStats(ctx, d, now.Add(-7*24*time.Hour))
	subs := make([]feedSubView, 0, len(file.Subscriptions))
	for _, sub := range file.Subscriptions {
		var hp *feeddb.Health
		if h, ok := health[sub.ID]; ok {
			hp = &h
		}
		v := subView(sub, hp, counts[sub.ID], dbReqs[sub.ID], now)
		st := stats[sub.ID]
		if st == nil {
			st = &FeedStats{}
		}
		v.Stats7d = st
		subs = append(subs, v)
	}
	type accountView struct {
		Kind       domain.FeedSource `json:"kind"`
		Name       string            `json:"name"`
		Subscribed bool              `json:"subscribed"`
		Detail     string            `json:"detail,omitempty"`
	}
	accounts := []accountView{}
	if d.Accounts != nil {
		list, err := d.Accounts(ctx)
		if err != nil {
			return errResp(req.ID, CodeUnavailable, err.Error())
		}
		for _, a := range list {
			v := accountView{Kind: a.Kind, Name: a.Name, Detail: a.Detail}
			for _, s := range file.Subscriptions {
				if feedAccountFamily(s.Kind) == a.Kind && s.Account == a.Name {
					v.Subscribed = true
				}
			}
			accounts = append(accounts, v)
		}
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "feed_sources", "subscriptions": subs, "accounts": accounts}}
}

// dispatchFeedSources routes feed.source_*: the operator's.
func (s *Server) dispatchFeedSources(ctx context.Context, req Request, d *FeedDeps) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, req.Method+" is the operator's")
	}
	switch req.Method {
	case "feed.source_add":
		return s.handleFeedSourceAdd(ctx, req, d)
	case "feed.source_set":
		return s.handleFeedSourceSet(ctx, req, d)
	case "feed.source_remove":
		return s.handleFeedSourceRemove(ctx, req, d)
	case "feed.source_test", "feed.source_backfill", "feed.source_purge", "feed.source_dryrun":
		return s.handleFeedSourceRequest(ctx, req, d)
	default:
		return errResp(req.ID, CodeInvalidParams, "unknown method "+req.Method)
	}
}

// updateSources runs fn in the store's Update after dropping the requests
// feed.db shows done or failed.
func updateSources(ctx context.Context, d *FeedDeps, fn func(*feedsources.File) error) error {
	finished := map[string]bool{}
	if d.Events != nil {
		if rs, err := d.Events.Requests(ctx, ""); err == nil {
			for _, r := range rs {
				if r.State == "done" || r.State == "failed" {
					finished[r.ID] = true
				}
			}
		}
	}
	return d.Sources.Update(func(f *feedsources.File) error {
		f.Requests = slices.DeleteFunc(f.Requests, func(q feedsources.Request) bool { return finished[q.ID] })
		return fn(f)
	})
}

func newFeedRequestID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (s *Server) recordFeedSources(ctx context.Context, op string, ids []string) {
	s.appendEvent(ctx, domain.FeedLedger, domain.EventActorUser, domain.EventFeedSourceChanged, map[string]any{"op": op, "ids": ids})
	s.hub.Publish(SessionEvent{Type: "feed", State: "sources"})
}

// feedScopeFor is the part of sc that kind k takes, so one aws add can name
// stacks, alarms and log groups together.
func feedScopeFor(k domain.FeedSource, sc feedsources.Scope) feedsources.Scope {
	if feedAccountFamily(k) != "aws" {
		return sc
	}
	out := feedsources.Scope{Regions: sc.Regions}
	switch k {
	case domain.FeedKindAWSStacks:
		out.Stacks = sc.Stacks
	case domain.FeedKindAWSAlarms:
		out.Alarms = sc.Alarms
	case domain.FeedKindAWSLogs:
		out.LogGroups = sc.LogGroups
	case domain.FeedKindAWSTrail:
		out.Trail = sc.Trail
	}
	return out
}

// feedScopeParam is Scope as JSON params name it (the yaml names).
type feedScopeParam struct {
	Groups   []string `json:"groups"`
	Exclude  []string `json:"exclude"`
	Bots     []string `json:"bots"`
	DMs      *bool    `json:"dms"`
	Repos    []string `json:"repos"`
	Projects []string `json:"projects"`
	JQL      string   `json:"jql"`
	Regions  []string `json:"regions"`
	Stacks   []struct {
		Glob string `json:"glob"`
		Repo string `json:"repo"`
	} `json:"stacks"`
	Alarms []struct {
		Prefix string `json:"prefix"`
		Repo   string `json:"repo"`
	} `json:"alarms"`
	LogGroups []struct {
		Name string `json:"name"`
		Repo string `json:"repo"`
	} `json:"log_groups"`
	Trail struct {
		Sources []string `json:"sources"`
		Names   []string `json:"names"`
	} `json:"trail"`
	Folder string `json:"folder"`
}

func (p feedScopeParam) scope() feedsources.Scope {
	sc := feedsources.Scope{Groups: p.Groups, Exclude: p.Exclude, Bots: p.Bots, DMs: p.DMs, Repos: p.Repos, Projects: p.Projects,
		JQL: p.JQL, Regions: p.Regions, Folder: p.Folder,
		Trail: feedsources.TrailScope{Sources: p.Trail.Sources, Names: p.Trail.Names}}
	for _, x := range p.Stacks {
		sc.Stacks = append(sc.Stacks, feedsources.StackMap{Glob: x.Glob, Repo: x.Repo})
	}
	for _, x := range p.Alarms {
		sc.Alarms = append(sc.Alarms, feedsources.AlarmMap{Prefix: x.Prefix, Repo: x.Repo})
	}
	for _, x := range p.LogGroups {
		sc.LogGroups = append(sc.LogGroups, feedsources.LogGroupMap{Name: x.Name, Repo: x.Repo})
	}
	return sc
}

// checkFeedAccount refuses an account the host does not list for kind's
// family. With no Accounts lister every account passes.
func checkFeedAccount(ctx context.Context, d *FeedDeps, family domain.FeedSource, account string) error {
	if d.Accounts == nil {
		return nil
	}
	list, err := d.Accounts(ctx)
	if err != nil {
		return feedFail(CodeUnavailable, "list feed accounts: %v", err)
	}
	for _, a := range list {
		if a.Kind == family && a.Name == account {
			return nil
		}
	}
	return feedFail(CodeInvalidParams, "no %s account %q on this host", family, account)
}

func (s *Server) handleFeedSourceAdd(ctx context.Context, req Request, d *FeedDeps) Response {
	var p struct {
		Kind    string         `json:"kind"`
		Name    string         `json:"name"`
		Account string         `json:"account"`
		Scope   feedScopeParam `json:"scope"`
	}
	if r := feedParams(req, &p); r != nil {
		return *r
	}
	account := strings.TrimSpace(p.Account)
	if account == "" {
		return errResp(req.ID, CodeInvalidParams, "feed.source_add needs account")
	}
	var kinds []domain.FeedSource
	family := domain.FeedSource(p.Kind)
	switch {
	case p.Kind == "aws":
		kinds = feedAWSKinds
	case slices.Contains(domain.FeedKinds(), domain.FeedSource(p.Kind)):
		kinds = []domain.FeedSource{domain.FeedSource(p.Kind)}
		family = feedAccountFamily(family)
	default:
		return errResp(req.ID, CodeInvalidParams, fmt.Sprintf("unknown feed kind %q", p.Kind))
	}
	name := strings.TrimSpace(p.Name)
	if name == "" {
		name = account
	}
	if err := checkFeedAccount(ctx, d, family, account); err != nil {
		return feedUpdateErr(req, err)
	}
	scope := p.Scope.scope()
	var subs []feedsources.Subscription
	for _, k := range kinds {
		sub := feedsources.Subscription{ID: string(k) + "/" + name, Kind: k, Name: name, Account: account,
			Enabled: feedsources.KindDefaults(k).Enabled, Scope: feedScopeFor(k, scope)}
		if err := sub.Validate(); err != nil {
			return errResp(req.ID, CodeInvalidParams, err.Error())
		}
		subs = append(subs, sub)
	}
	now := d.Now()
	var ids, reqIDs []string
	err := updateSources(ctx, d, func(f *feedsources.File) error {
		for _, sub := range subs {
			if slices.ContainsFunc(f.Subscriptions, func(x feedsources.Subscription) bool { return x.ID == sub.ID }) {
				return feedFail(CodeFeedSourceExists, "subscription %s exists", sub.ID)
			}
		}
		for _, sub := range subs {
			f.Subscriptions = append(f.Subscriptions, sub)
			q := feedsources.Request{ID: newFeedRequestID(), Sub: sub.ID, Op: feedsources.RequestTest, At: now}
			f.Requests = append(f.Requests, q)
			ids, reqIDs = append(ids, sub.ID), append(reqIDs, q.ID)
		}
		return nil
	})
	if err != nil {
		return feedUpdateErr(req, err)
	}
	s.recordFeedSources(ctx, "add", ids)
	return Response{ID: req.ID, Result: map[string]any{"type": "feed_sources_changed", "ids": ids, "requests": reqIDs}}
}

func (s *Server) handleFeedSourceSet(ctx context.Context, req Request, d *FeedDeps) Response {
	var p struct {
		ID          string          `json:"id"`
		Enabled     *bool           `json:"enabled"`
		PausedUntil *time.Time      `json:"paused_until"`
		Interval    *string         `json:"interval"`
		Retention   *string         `json:"retention"`
		Condense    *bool           `json:"condense"`
		Push        *bool           `json:"push"`
		Scope       *feedScopeParam `json:"scope"`
	}
	if r := feedParams(req, &p); r != nil {
		return *r
	}
	var out feedsources.Subscription
	err := updateSources(ctx, d, func(f *feedsources.File) error {
		i := slices.IndexFunc(f.Subscriptions, func(x feedsources.Subscription) bool { return x.ID == p.ID })
		if i < 0 {
			return feedFail(CodeNotFound, "no feed subscription %q", p.ID)
		}
		sub := f.Subscriptions[i]
		if p.Enabled != nil {
			sub.Enabled = *p.Enabled
		}
		if p.PausedUntil != nil {
			sub.PausedUntil = p.PausedUntil.UTC()
			if p.PausedUntil.IsZero() {
				sub.PausedUntil = time.Time{}
			}
		}
		if p.Interval != nil {
			sub.Interval = *p.Interval
		}
		if p.Retention != nil {
			sub.Retention = *p.Retention
		}
		if p.Condense != nil {
			v := *p.Condense
			sub.Condense = &v
		}
		if p.Push != nil {
			v := *p.Push
			sub.Push = &v
		}
		if p.Scope != nil {
			sub.Scope = p.Scope.scope()
		}
		if err := sub.Validate(); err != nil {
			return feedFail(CodeInvalidParams, "%v", err)
		}
		f.Subscriptions[i], out = sub, sub
		return nil
	})
	if err != nil {
		return feedUpdateErr(req, err)
	}
	if p.Push != nil && *p.Push {
		if pu := s.feedPusher.Load(); pu != nil {
			if err := pu.Unquiet(p.ID); err != nil {
				log.Printf("feed push: unquiet %s: %v", p.ID, err)
			}
		}
	}
	s.recordFeedSources(ctx, "set", []string{p.ID})
	return Response{ID: req.ID, Result: map[string]any{"type": "feed_source",
		"subscription": subView(out, nil, feeddb.SubCount{}, nil, d.Now())}}
}

func (s *Server) handleFeedSourceRemove(ctx context.Context, req Request, d *FeedDeps) Response {
	var p struct {
		ID string `json:"id"`
	}
	if r := feedParams(req, &p); r != nil {
		return *r
	}
	var reqID string
	err := updateSources(ctx, d, func(f *feedsources.File) error {
		i := slices.IndexFunc(f.Subscriptions, func(x feedsources.Subscription) bool { return x.ID == p.ID })
		if i < 0 {
			return feedFail(CodeNotFound, "no feed subscription %q", p.ID)
		}
		f.Subscriptions = slices.Delete(f.Subscriptions, i, i+1)
		f.Requests = slices.DeleteFunc(f.Requests, func(q feedsources.Request) bool { return q.Sub == p.ID })
		q := feedsources.Request{ID: newFeedRequestID(), Sub: p.ID, Op: feedsources.RequestPurge, At: d.Now()}
		f.Requests = append(f.Requests, q)
		reqID = q.ID
		return nil
	})
	if err != nil {
		return feedUpdateErr(req, err)
	}
	s.recordFeedSources(ctx, "remove", []string{p.ID})
	return Response{ID: req.ID, Result: map[string]any{"type": "feed_sources_changed", "ids": []string{p.ID}, "requests": []string{reqID}}}
}

// handleFeedSourceRequest queues test, backfill, purge or dryrun for one
// subscription; wait holds the call until the collector ends it.
func (s *Server) handleFeedSourceRequest(ctx context.Context, req Request, d *FeedDeps) Response {
	var p struct {
		ID     string `json:"id"`
		Days   int    `json:"days"`
		Hours  int    `json:"hours"`
		Before string `json:"before"`
		Wait   bool   `json:"wait"`
	}
	if r := feedParams(req, &p); r != nil {
		return *r
	}
	op := feedsources.RequestOp(strings.TrimPrefix(req.Method, "feed.source_"))
	q := feedsources.Request{ID: newFeedRequestID(), Sub: p.ID, Op: op, At: d.Now()}
	switch op {
	case feedsources.RequestBackfill:
		q.Days = p.Days
	case feedsources.RequestDryRun:
		q.Hours = p.Hours
		if q.Hours == 0 {
			q.Hours = 24
		}
	case feedsources.RequestPurge:
		if p.Before != "" {
			t, err := time.Parse(time.RFC3339, p.Before)
			if err != nil {
				return errResp(req.ID, CodeInvalidParams, "before must be RFC 3339")
			}
			q.Before = t.UTC()
		}
	}
	if err := q.Validate(); err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	err := updateSources(ctx, d, func(f *feedsources.File) error {
		if !slices.ContainsFunc(f.Subscriptions, func(x feedsources.Subscription) bool { return x.ID == p.ID }) {
			return feedFail(CodeNotFound, "no feed subscription %q", p.ID)
		}
		f.Requests = append(f.Requests, q)
		return nil
	})
	if err != nil {
		return feedUpdateErr(req, err)
	}
	s.recordFeedSources(ctx, string(op), []string{p.ID})
	view := queuedView(q)
	if p.Wait {
		view = waitFeedRequest(ctx, d, q)
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "feed_request", "request": view}}
}

// waitFeedRequest polls feed.db for the request until it ends, the call's
// context ends or feedRequestWait passes; it answers the last state seen.
func waitFeedRequest(ctx context.Context, d *FeedDeps, q feedsources.Request) feedRequestView {
	view := queuedView(q)
	if d.Events == nil {
		return view
	}
	ctx, cancel := context.WithTimeout(ctx, feedRequestWait)
	defer cancel()
	t := time.NewTicker(feedRequestPoll)
	defer t.Stop()
	for {
		if rs, err := d.Events.Requests(ctx, q.Sub); err == nil {
			for _, r := range rs {
				if r.ID == q.ID {
					view = requestView(r)
				}
			}
		}
		if view.State == "done" || view.State == "failed" {
			return view
		}
		select {
		case <-ctx.Done():
			return view
		case <-t.C:
		}
	}
}
