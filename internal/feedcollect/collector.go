// Package feedcollect is the event feed's collector: the sources that read
// each subscription in ~/.aiman/feed-sources.yaml, and the loop that stores
// what they return in ~/.aiman/feed.db. It is the only writer of events,
// cursors, health and request rows there.
package feedcollect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feeddb"
	"github.com/bouwerp/aiman/internal/feedsources"
)

const (
	// DefaultRetention is how long events are kept when neither the
	// subscription nor Options.DefaultRetention says.
	DefaultRetention = 30 * 24 * time.Hour
	// DefaultReloadEvery is how often Run checks the store for a change.
	DefaultReloadEvery = 5 * time.Second
	// pruneEvery is how often Run prunes old and orphaned events.
	pruneEvery = time.Hour
	// failingAfter is the count of failed polls in a row that shows failing.
	failingAfter = 3
	// requestFinishTimeout bounds the last write of a request cut short.
	requestFinishTimeout = 10 * time.Second
)

// Health states (docs/specs/intel-feed.md §3.4).
const (
	StateOff             = "off"
	StatePaused          = "paused"
	StateNeedsAuth       = "needs_auth"
	StateNeedsPermission = "needs_permission"
	StateTesting         = "testing"
	StateBackfilling     = "backfilling"
	StateFailing         = "failing"
	StateActive          = "active"
)

// Options configure a Collector.
type Options struct {
	DB               *feeddb.Writer
	Store            feedsources.Store
	Deps             Deps
	Now              func() time.Time
	DefaultRetention time.Duration // feed.retention; 0 is DefaultRetention
	ReloadEvery      time.Duration // 0 is DefaultReloadEvery
	Log              func(format string, args ...any)
}

// Collector runs one poll loop per enabled, unpaused subscription in the
// store, runs the store's requests once each, and prunes.
type Collector struct {
	db          *feeddb.Writer
	store       feedsources.Store
	deps        Deps
	now         func() time.Time
	retention   time.Duration
	reloadEvery time.Duration
	log         func(format string, args ...any)

	// Owned by Run's goroutine.
	loops  map[string]*subLoop
	failed map[string]feedsources.Subscription // subscriptions whose build failed, by value

	mu     sync.Mutex // guards health and every health write
	health map[string]*subHealth

	reqMu  sync.Mutex // serialises request passes
	qMu    sync.Mutex
	queued map[string]bool // request ids taken by a pass
}

type subLoop struct {
	sub    feedsources.Subscription
	cancel context.CancelFunc
	done   chan struct{}
}

// subHealth is what the collector knows of one subscription between writes.
type subHealth struct {
	lastPoll, lastOK time.Time
	calls, fails     int
	err              string
	static           string // off or paused
	busy             string // testing or backfilling
	cond             string // needs_auth, needs_permission, or failing for a build error
	detail           string
	written          bool
}

// New builds a collector. It refuses a nil database.
func New(o Options) (*Collector, error) {
	if o.DB == nil {
		return nil, errors.New("feedcollect: no feed database")
	}
	c := &Collector{
		db: o.DB, store: o.Store, deps: o.Deps, now: o.Now, retention: o.DefaultRetention,
		reloadEvery: o.ReloadEvery, log: o.Log,
		loops: map[string]*subLoop{}, failed: map[string]feedsources.Subscription{},
		health: map[string]*subHealth{}, queued: map[string]bool{},
	}
	if c.now == nil {
		c.now = time.Now
	}
	if c.retention <= 0 {
		c.retention = DefaultRetention
	}
	if c.reloadEvery <= 0 {
		c.reloadEvery = DefaultReloadEvery
	}
	if c.log == nil {
		c.log = func(string, ...any) {}
	}
	if c.deps.Now == nil {
		c.deps.Now = c.now
	}
	if c.deps.Log == nil {
		c.deps.Log = c.log
	}
	return c, nil
}

// Run reads the store, starts a loop per runnable subscription, runs pending
// requests and prunes, then checks the store every ReloadEvery and prunes
// every hour until ctx ends. It returns ctx's error.
func (c *Collector) Run(ctx context.Context) error {
	var bg sync.WaitGroup
	defer func() {
		c.stopAll()
		bg.Wait()
	}()

	file, loaded := c.load()
	mtime, _ := c.store.ModTime()
	c.reconcile(ctx, file)
	c.startRequests(ctx, &bg, file)
	c.prune(ctx, file, loaded)

	reload := time.NewTicker(c.reloadEvery)
	defer reload.Stop()
	prune := time.NewTicker(pruneEvery)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-reload.C:
			if mt, err := c.store.ModTime(); err == nil && !mt.Equal(mtime) {
				mtime = mt
				if next, ok := c.load(); ok {
					c.forgetRemoved(ctx, file, next)
					file, loaded = next, true
					clear(c.failed)
					c.startRequests(ctx, &bg, file)
				}
			}
			c.reconcile(ctx, file)
		case <-prune.C:
			c.prune(ctx, file, loaded)
		}
	}
}

// load reads the store, logging a failure; ok is false when it failed.
func (c *Collector) load() (feedsources.File, bool) {
	f, err := c.store.Load()
	if err != nil {
		c.log("feed: read subscriptions: %v", err)
		return f, false
	}
	return f, true
}

// runnable reports whether a subscription should have a poll loop now.
func (c *Collector) runnable(s feedsources.Subscription, now time.Time) bool {
	return s.Enabled && !s.Paused(now)
}

// reconcile stops the loops the file no longer wants (removed, disabled,
// paused or changed), writes off and paused states, and starts the loops
// that are missing.
func (c *Collector) reconcile(ctx context.Context, file feedsources.File) {
	now := c.now()
	want := make(map[string]feedsources.Subscription, len(file.Subscriptions))
	for _, s := range file.Subscriptions {
		want[s.ID] = s
	}
	for id, l := range c.loops {
		s, ok := want[id]
		if !ok || !c.runnable(s, now) || !reflect.DeepEqual(s, l.sub) {
			l.stop()
			delete(c.loops, id)
		}
	}
	for _, s := range file.Subscriptions {
		switch {
		case !s.Enabled:
			c.setStatic(ctx, s.ID, StateOff)
		case s.Paused(now):
			c.setStatic(ctx, s.ID, StatePaused)
		default:
			if _, running := c.loops[s.ID]; running {
				continue
			}
			if f, ok := c.failed[s.ID]; ok && reflect.DeepEqual(f, s) {
				continue
			}
			c.start(ctx, s)
		}
	}
}

// start builds a subscription's source and starts its loop; a build failure
// is the subscription's health until the store changes.
func (c *Collector) start(ctx context.Context, s feedsources.Subscription) {
	src, err := build(s, c.deps)
	if err != nil {
		c.failed[s.ID] = s
		c.recordBuildError(ctx, s.ID, err)
		return
	}
	delete(c.failed, s.ID)
	c.update(ctx, s.ID, func(h *subHealth) { h.static, h.cond, h.detail = "", "", "" }, false)
	lctx, cancel := context.WithCancel(ctx)
	l := &subLoop{sub: s, cancel: cancel, done: make(chan struct{})}
	c.loops[s.ID] = l
	go func() {
		defer close(l.done)
		c.loop(lctx, src)
	}()
}

func (l *subLoop) stop() {
	l.cancel()
	<-l.done
}

func (c *Collector) stopAll() {
	for id, l := range c.loops {
		l.stop()
		delete(c.loops, id)
	}
}

// forgetRemoved deletes the health rows of subscriptions the new file drops.
func (c *Collector) forgetRemoved(ctx context.Context, old, next feedsources.File) {
	keep := map[string]bool{}
	for _, s := range next.Subscriptions {
		keep[s.ID] = true
	}
	for _, s := range old.Subscriptions {
		if keep[s.ID] {
			continue
		}
		c.mu.Lock()
		delete(c.health, s.ID)
		err := c.db.DeleteHealth(ctx, domain.FeedSource(s.ID))
		c.mu.Unlock()
		if err != nil && ctx.Err() == nil {
			c.log("feed: %s: clear health: %v", s.ID, err)
		}
	}
}

func (c *Collector) loop(ctx context.Context, src Source) {
	every := src.Every()
	if every <= 0 {
		every = src.Sub().IntervalOrDefault()
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		c.pollOnce(ctx, src)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// pollOnce is one tick of a loop: a poll cut short by a stop writes nothing.
func (c *Collector) pollOnce(ctx context.Context, src Source) {
	_ = c.PollOnce(ctx, src) // health and the log carry the error
}

// PollOnce polls src now with its stored cursors and writes its events,
// entities, documents and cursors in one Writer.Append. A failure keeps the
// cursors, is the subscription's health and is returned; a poll whose ctx
// ended writes no health.
func (c *Collector) PollOnce(ctx context.Context, src Source) error {
	start := c.now()
	err := c.poll(ctx, src)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.recordPoll(ctx, src.Sub().ID, start, err)
	return err
}

func (c *Collector) poll(ctx context.Context, src Source) error {
	sub := src.Sub()
	name := domain.FeedSource(sub.ID)
	cursors, err := c.db.Cursors(ctx, name)
	if err != nil {
		return fmt.Errorf("read cursors: %w", err)
	}
	events, next, err := src.Poll(ctx, cursors)
	if err != nil {
		return err
	}
	events = c.prepare(events, sub)
	keys := make(map[feeddb.CursorKey]string, len(next))
	for k, v := range next {
		keys[feeddb.CursorKey{Source: name, Key: k}] = v
	}
	// A key the source left out of next is one it dropped (an idle thread).
	var drop []feeddb.CursorKey
	for k := range cursors {
		if _, kept := next[k]; !kept {
			drop = append(drop, feeddb.CursorKey{Source: name, Key: k})
		}
	}
	stored, err := c.db.Append(ctx, events, keys, drop...)
	if err != nil {
		return fmt.Errorf("store events: %w", err)
	}
	if len(stored) > 0 {
		c.log("feed: %s stored %d events", sub.ID, len(stored))
	}
	return nil
}

// prepare finishes every event for sub and adds the registered extractor's
// entities.
func (c *Collector) prepare(events []domain.FeedEvent, sub feedsources.Subscription) []domain.FeedEvent {
	extract := extractor()
	for i := range events {
		events[i] = finish(events[i], sub)
		if extract != nil {
			events[i] = mergeEntities(events[i], extract(events[i]))
		}
	}
	return events
}

// --- health ---

// state is the §3.4 state of h, in the table's order.
func (h *subHealth) state() (string, string) {
	switch {
	case h.static != "":
		return h.static, ""
	case h.cond == StateNeedsAuth || h.cond == StateNeedsPermission:
		return h.cond, h.detail
	case h.busy != "":
		return h.busy, ""
	case h.cond != "":
		return h.cond, h.detail
	case h.fails >= failingAfter:
		return StateFailing, ""
	default:
		return StateActive, ""
	}
}

// update changes one subscription's health under the lock and writes it.
// With onlyChange it writes only when the state or detail changed.
func (c *Collector) update(ctx context.Context, id string, fn func(*subHealth), onlyChange bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := c.health[id]
	if h == nil {
		h = &subHealth{}
		c.health[id] = h
	}
	beforeState, beforeDetail := h.state()
	fn(h)
	state, detail := h.state()
	if onlyChange && h.written && state == beforeState && detail == beforeDetail {
		return
	}
	h.written = true
	err := c.db.SetHealth(ctx, feeddb.Health{
		Source: domain.FeedSource(id), LastPoll: h.lastPoll, LastOK: h.lastOK, Error: h.err,
		Calls: h.calls, State: state, Detail: detail, Fails: h.fails,
	})
	if err != nil && ctx.Err() == nil {
		c.log("feed: %s: write health: %v", id, err)
	}
}

func (c *Collector) setStatic(ctx context.Context, id, state string) {
	c.update(ctx, id, func(h *subHealth) { h.static = state }, true)
}

// classify maps an error to a needs_auth or needs_permission condition.
func classify(err error) (cond, detail string) {
	switch {
	case errors.Is(err, ErrNeedsAuth):
		return StateNeedsAuth, oneLine(err.Error())
	case errors.Is(err, ErrNeedsPermission):
		return StateNeedsPermission, oneLine(err.Error())
	}
	return "", ""
}

func (c *Collector) recordBuildError(ctx context.Context, id string, err error) {
	c.log("feed: %s: %v", id, err)
	c.update(ctx, id, func(h *subHealth) {
		h.static = ""
		h.err = oneLine(redactText(err.Error()))
		h.cond, h.detail = classify(err)
		if h.cond == "" {
			h.cond, h.detail = StateFailing, h.err
			if errors.Is(err, errUnknownKind) {
				h.detail = "unknown kind"
			}
		}
	}, false)
}

// recordPoll writes a poll's outcome and logs an error once per distinct text.
func (c *Collector) recordPoll(ctx context.Context, id string, at time.Time, pollErr error) {
	c.update(ctx, id, func(h *subHealth) {
		h.calls++
		h.lastPoll = at
		if pollErr == nil {
			if h.err != "" {
				c.log("feed: %s recovered", id)
			}
			h.lastOK, h.err, h.fails = at, "", 0
			h.cond, h.detail = "", ""
			return
		}
		msg := oneLine(redactText(pollErr.Error()))
		if msg != h.err {
			c.log("feed: %s: %s", id, msg)
		}
		h.err = msg
		h.fails++
		h.cond, h.detail = classify(pollErr)
	}, false)
}

// --- prune ---

// prune deletes each subscription's events past its retention and, once the
// store has been imported and read, the events of subscriptions it no longer
// lists and no queued purge names.
func (c *Collector) prune(ctx context.Context, file feedsources.File, loaded bool) {
	now := c.now()
	keep := map[string]bool{}
	for _, s := range file.Subscriptions {
		keep[s.ID] = true
		n, err := c.db.PruneSub(ctx, s.ID, now.Add(-s.RetentionOr(c.retention)))
		c.logPrune(ctx, s.ID, n, err)
	}
	if !loaded || !file.Imported {
		return // an unread or not yet imported store names no subscription to keep
	}
	for _, r := range file.Requests {
		if r.Op == feedsources.RequestPurge {
			keep[r.Sub] = true
		}
	}
	ids := make([]string, 0, len(keep))
	for id := range keep {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	n, err := c.db.PruneOrphans(ctx, ids)
	c.logPrune(ctx, "orphaned subscriptions", n, err)
}

func (c *Collector) logPrune(ctx context.Context, what string, n int, err error) {
	switch {
	case err != nil && ctx.Err() == nil:
		c.log("feed: prune %s: %v", what, err)
	case n > 0:
		c.log("feed: pruned %d events of %s", n, what)
	}
}

// --- requests ---

// startRequests runs, in the background and one at a time, every request of
// the file this collector has not taken yet.
func (c *Collector) startRequests(ctx context.Context, wg *sync.WaitGroup, file feedsources.File) {
	var todo []feedsources.Request
	c.qMu.Lock()
	for _, r := range file.Requests {
		if !c.queued[r.ID] {
			c.queued[r.ID] = true
			todo = append(todo, r)
		}
	}
	c.qMu.Unlock()
	if len(todo) == 0 {
		return
	}
	subs := make(map[string]feedsources.Subscription, len(file.Subscriptions))
	for _, s := range file.Subscriptions {
		subs[s.ID] = s
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		c.reqMu.Lock()
		defer c.reqMu.Unlock()
		for _, r := range todo {
			if ctx.Err() != nil {
				c.unqueue(r.ID)
				continue
			}
			c.runRequest(ctx, r, subs)
		}
	}()
}

func (c *Collector) unqueue(id string) {
	c.qMu.Lock()
	delete(c.queued, id)
	c.qMu.Unlock()
}

// runRequest runs one request unless feed.db already has a row for it: a
// running row first, a done or failed row last.
func (c *Collector) runRequest(ctx context.Context, r feedsources.Request, subs map[string]feedsources.Subscription) {
	seen, err := c.db.RequestSeen(ctx, r.ID)
	if err != nil {
		c.log("feed: request %s: %v", r.ID, err)
		c.unqueue(r.ID)
		return
	}
	if seen {
		return
	}
	if err := c.db.StartRequest(ctx, feeddb.Request{ID: r.ID, Sub: r.Sub, Op: string(r.Op), StartedAt: c.now()}); err != nil {
		c.log("feed: request %s: start: %v", r.ID, err)
		c.unqueue(r.ID)
		return
	}
	result, err := c.doRequest(ctx, r, subs)
	state, errText := "done", ""
	if err != nil {
		state, errText = "failed", oneLine(redactText(err.Error()))
	}
	raw, merr := json.Marshal(result)
	if merr != nil {
		state, errText, raw = "failed", merr.Error(), nil
	}
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), requestFinishTimeout)
	defer cancel()
	if err := c.db.FinishRequest(fctx, r.ID, state, string(raw), errText); err != nil {
		c.log("feed: request %s: finish: %v", r.ID, err)
		return
	}
	c.log("feed: request %s (%s %s) %s", r.ID, r.Op, r.Sub, state)
}

func (c *Collector) doRequest(ctx context.Context, r feedsources.Request, subs map[string]feedsources.Subscription) (map[string]any, error) {
	if r.Op == feedsources.RequestPurge {
		n, err := c.db.Purge(ctx, r.Sub, r.Before)
		return map[string]any{"events": n}, err
	}
	sub, ok := subs[r.Sub]
	if !ok {
		return nil, fmt.Errorf("no subscription %s", r.Sub)
	}
	switch r.Op {
	case feedsources.RequestTest:
		return c.testRequest(ctx, sub)
	case feedsources.RequestBackfill:
		if r.Days < 1 || r.Days > 30 {
			return nil, errors.New("backfill days must be 1..30")
		}
		return c.backfillRequest(ctx, sub, c.now().Add(-time.Duration(r.Days)*24*time.Hour))
	case feedsources.RequestDryRun:
		if r.Hours < 1 || r.Hours > 72 {
			return nil, errors.New("dryrun hours must be 1..72")
		}
		src, err := build(sub, c.deps)
		if err != nil {
			return nil, err
		}
		dr, ok := src.(DryRunner)
		if !ok {
			return nil, errors.New("dryrun not supported")
		}
		counts, err := dr.DryRun(ctx, c.now().Add(-time.Duration(r.Hours)*time.Hour))
		if err != nil {
			return nil, err
		}
		if counts == nil {
			counts = map[string]int{}
		}
		return map[string]any{"counts": counts}, nil
	}
	return nil, fmt.Errorf("unknown request op %q", r.Op)
}

// testRequest runs Tester.Test, or for a source without it one poll with
// empty cursors whose result is not stored. The outcome sets the
// subscription's needs_auth or needs_permission state, or clears it.
func (c *Collector) testRequest(ctx context.Context, sub feedsources.Subscription) (map[string]any, error) {
	src, err := build(sub, c.deps)
	if err != nil {
		return nil, err
	}
	c.update(ctx, sub.ID, func(h *subHealth) { h.busy = StateTesting }, true)
	var checks []TestCheck
	var failure, testErr error // failure sets the state; testErr fails the request
	if t, ok := src.(Tester); ok {
		checks, testErr = t.Test(ctx)
		failure = testErr
	} else {
		_, _, perr := src.Poll(ctx, map[string]string{})
		check := TestCheck{Name: "poll", OK: perr == nil}
		if perr != nil {
			check.Error = oneLine(redactText(perr.Error()))
		}
		checks, failure = []TestCheck{check}, perr
	}
	c.update(ctx, sub.ID, func(h *subHealth) {
		h.busy = ""
		cond, detail := classify(failure)
		if cond == "" && missingPermissions(checks) != "" {
			cond, detail = StateNeedsPermission, missingPermissions(checks)
		}
		if cond != "" || h.cond == StateNeedsAuth || h.cond == StateNeedsPermission {
			h.cond, h.detail = cond, detail
		}
	}, false)
	if checks == nil {
		checks = []TestCheck{}
	}
	return map[string]any{"checks": checks}, testErr
}

// missingPermissions joins the permissions of the failed checks that name one.
func missingPermissions(checks []TestCheck) string {
	var perms []string
	for _, ch := range checks {
		if !ch.OK && ch.Permission != "" {
			perms = append(perms, ch.Permission)
		}
	}
	return strings.Join(perms, ", ")
}

// backfillRequest stores what Backfiller.Backfill reads since since, moving
// no cursor.
func (c *Collector) backfillRequest(ctx context.Context, sub feedsources.Subscription, since time.Time) (map[string]any, error) {
	src, err := build(sub, c.deps)
	if err != nil {
		return nil, err
	}
	bf, ok := src.(Backfiller)
	if !ok {
		return nil, errors.New("backfill not supported")
	}
	c.update(ctx, sub.ID, func(h *subHealth) { h.busy = StateBackfilling }, true)
	defer c.update(ctx, sub.ID, func(h *subHealth) { h.busy = "" }, true)
	events, err := bf.Backfill(ctx, since)
	if err != nil {
		return nil, err
	}
	stored, err := c.db.Append(ctx, c.prepare(events, sub), nil)
	if err != nil {
		return nil, fmt.Errorf("store events: %w", err)
	}
	return map[string]any{"events": len(stored)}, nil
}
