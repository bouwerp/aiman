//go:build acceptance_p0

// Acceptance tests for intel-feed P0 (docs/specs/intel-feed.md §3). Do not edit: the piece's child must make them pass.

package feedcollect_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedcollect"
	"github.com/bouwerp/aiman/internal/feeddb"
	"github.com/bouwerp/aiman/internal/feedsources"
)

// The tests register their own kinds. p0Full implements every optional
// interface; p0Plain implements only Source. p0NoKind has no factory.
const (
	p0Full   domain.FeedSource = "p0full"
	p0Plain  domain.FeedSource = "p0plain"
	p0NoKind domain.FeedSource = "p0nokind"
)

var p0T0 = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// p0Behaviour is what one subscription's fake source does and saw.
type p0Behaviour struct {
	mu         sync.Mutex
	builds     []feedsources.Subscription
	deps       []feedcollect.Deps
	polls      int
	cursors    []map[string]string
	poll       func(n int, cursors map[string]string) ([]domain.FeedEvent, map[string]string)
	err        error
	factoryErr error
	checks     []feedcollect.TestCheck
	backfill   []domain.FeedEvent
	bfSince    []time.Time
	counts     map[string]int
	drySince   []time.Time
}

func (b *p0Behaviour) pollCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.polls
}

func (b *p0Behaviour) buildList() []feedsources.Subscription {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.builds)
}

func (b *p0Behaviour) setErr(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.err = err
}

var p0Reg = struct {
	sync.Mutex
	m map[string]*p0Behaviour
}{m: map[string]*p0Behaviour{}}

var p0Seq atomic.Int64

// p0Sub registers a behaviour under a fresh subscription id of kind k.
func p0Sub(t *testing.T, k domain.FeedSource, account string) (feedsources.Subscription, *p0Behaviour) {
	t.Helper()
	name := fmt.Sprintf("s%d", p0Seq.Add(1))
	s := feedsources.Subscription{ID: string(k) + "/" + name, Kind: k, Name: name, Account: account, Enabled: true}
	b := &p0Behaviour{}
	p0Reg.Lock()
	p0Reg.m[s.ID] = b
	p0Reg.Unlock()
	t.Cleanup(func() {
		p0Reg.Lock()
		delete(p0Reg.m, s.ID)
		p0Reg.Unlock()
	})
	return s, b
}

func p0Lookup(id string) *p0Behaviour {
	p0Reg.Lock()
	defer p0Reg.Unlock()
	if b, ok := p0Reg.m[id]; ok {
		return b
	}
	return &p0Behaviour{}
}

type p0PlainSource struct {
	sub feedsources.Subscription
	b   *p0Behaviour
}

func (s *p0PlainSource) Sub() feedsources.Subscription { return s.sub }
func (s *p0PlainSource) Every() time.Duration          { return 20 * time.Millisecond }

func (s *p0PlainSource) Poll(_ context.Context, cursors map[string]string) ([]domain.FeedEvent, map[string]string, error) {
	b := s.b
	b.mu.Lock()
	b.polls++
	n := b.polls
	b.cursors = append(b.cursors, maps.Clone(cursors))
	poll, err := b.poll, b.err
	b.mu.Unlock()
	if err != nil {
		return nil, nil, err
	}
	if poll == nil {
		return nil, cursors, nil
	}
	evs, next := poll(n, maps.Clone(cursors))
	return evs, next, nil
}

type p0FullSource struct{ p0PlainSource }

func (s *p0FullSource) Test(context.Context) ([]feedcollect.TestCheck, error) {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	return s.b.checks, nil
}

func (s *p0FullSource) Backfill(_ context.Context, since time.Time) ([]domain.FeedEvent, error) {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	s.b.bfSince = append(s.b.bfSince, since)
	return s.b.backfill, nil
}

func (s *p0FullSource) DryRun(_ context.Context, since time.Time) (map[string]int, error) {
	s.b.mu.Lock()
	defer s.b.mu.Unlock()
	s.b.drySince = append(s.b.drySince, since)
	return s.b.counts, nil
}

func p0Factory(full bool) feedcollect.Factory {
	return func(sub feedsources.Subscription, d feedcollect.Deps) (feedcollect.Source, error) {
		b := p0Lookup(sub.ID)
		b.mu.Lock()
		b.builds = append(b.builds, sub)
		b.deps = append(b.deps, d)
		ferr := b.factoryErr
		b.mu.Unlock()
		if ferr != nil {
			return nil, ferr
		}
		if full {
			return &p0FullSource{p0PlainSource{sub: sub, b: b}}, nil
		}
		return &p0PlainSource{sub: sub, b: b}, nil
	}
}

func init() {
	feedcollect.RegisterKind(p0Full, p0Factory(true))
	feedcollect.RegisterKind(p0Plain, p0Factory(false))
}

// p0Clock is an injectable clock.
type p0Clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *p0Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *p0Clock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type p0Env struct {
	home  string
	st    feedsources.Store
	w     *feeddb.Writer
	r     *feeddb.Reader
	clock *p0Clock
	mtime time.Time
}

// p0Event is an event of sub as a source hands it over.
func p0Event(sub feedsources.Subscription, ext string, at time.Time) domain.FeedEvent {
	return domain.FeedEvent{
		Source: sub.Kind, Sub: sub.ID, Account: sub.Account, ExternalID: ext, At: at,
		Actor: "a", Kind: "k", Title: "title " + ext, Body: "body " + ext, ThreadKey: "t:" + ext, Class: "ambient",
	}
}

// p0New opens feed.db and writes the store; prep runs on the writer before
// the collector starts. Call run to start the collector.
func p0New(t *testing.T, subs []feedsources.Subscription, reqs []feedsources.Request) *p0Env {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".aiman"), 0o700); err != nil {
		t.Fatal(err)
	}
	e := &p0Env{home: home, st: feedsources.Store{Path: feedsources.Path(home)}, clock: &p0Clock{t: p0T0}, mtime: time.Now().Add(-time.Hour)}
	w, err := feeddb.OpenWriter(feeddb.Path(filepath.Join(home, ".aiman")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	e.w = w
	r, err := feeddb.OpenReader(feeddb.Path(filepath.Join(home, ".aiman")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	e.r = r
	e.write(t, subs, reqs)
	return e
}

// write replaces the store file as serve would (temp file and rename) and
// moves its mtime forward so a reload sees the change.
func (e *p0Env) write(t *testing.T, subs []feedsources.Subscription, reqs []feedsources.Request) {
	t.Helper()
	raw, err := yaml.Marshal(feedsources.File{Version: 1, Imported: true, Subscriptions: subs, Requests: reqs})
	if err != nil {
		t.Fatal(err)
	}
	tmp := e.st.Path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, e.st.Path); err != nil {
		t.Fatal(err)
	}
	e.mtime = e.mtime.Add(time.Second)
	if err := os.Chtimes(e.st.Path, e.mtime, e.mtime); err != nil {
		t.Fatal(err)
	}
}

func (e *p0Env) run(t *testing.T) {
	t.Helper()
	c, err := feedcollect.New(feedcollect.Options{
		DB:               e.w,
		Store:            e.st,
		Deps:             feedcollect.Deps{Home: e.home, Now: e.clock.Now, Log: func(string, ...any) {}},
		Now:              e.clock.Now,
		DefaultRetention: 30 * 24 * time.Hour,
		ReloadEvery:      30 * time.Millisecond,
		Log:              func(string, ...any) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("Run did not return after cancel")
		}
	})
}

func p0Eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func (e *p0Env) health(t *testing.T, id string) (feeddb.Health, bool) {
	t.Helper()
	hs, err := e.r.Health(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range hs {
		if string(h.Source) == id {
			return h, true
		}
	}
	return feeddb.Health{}, false
}

func (e *p0Env) state(t *testing.T, id string) string {
	t.Helper()
	h, _ := e.health(t, id)
	return h.State
}

func (e *p0Env) events(t *testing.T, sub string) []domain.FeedEvent {
	t.Helper()
	all, err := e.r.After(context.Background(), 0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	var out []domain.FeedEvent
	for _, ev := range all {
		if ev.Sub == sub {
			out = append(out, ev)
		}
	}
	return out
}

func (e *p0Env) request(t *testing.T, id string) (feeddb.Request, bool) {
	t.Helper()
	rs, err := e.r.Requests(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		if r.ID == id {
			return r, true
		}
	}
	return feeddb.Request{}, false
}

func (e *p0Env) waitRequest(t *testing.T, id string) feeddb.Request {
	t.Helper()
	var got feeddb.Request
	p0Eventually(t, "request "+id+" to end", func() bool {
		r, ok := e.request(t, id)
		got = r
		return ok && (r.State == "done" || r.State == "failed")
	})
	return got
}

func resultMap(t *testing.T, r feeddb.Request) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(r.Result), &m); err != nil {
		t.Fatalf("request %s result %q is not a JSON object: %v", r.ID, r.Result, err)
	}
	return m
}

func resultEvents(t *testing.T, r feeddb.Request) int {
	t.Helper()
	var n int
	if err := json.Unmarshal(resultMap(t, r)["events"], &n); err != nil {
		t.Fatalf("result %q has no events count: %v", r.Result, err)
	}
	return n
}

func TestFactoryRegistrationAndBuild(t *testing.T) {
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("a second RegisterKind of a kind did not panic")
			}
		}()
		feedcollect.RegisterKind(p0Full, p0Factory(true))
	}()
	if feedcollect.FirstPollWindow != 7*24*time.Hour {
		t.Fatalf("FirstPollWindow = %v, want 7 days", feedcollect.FirstPollWindow)
	}

	a, ab := p0Sub(t, p0Full, "acct-a")
	off, offB := p0Sub(t, p0Full, "acct-off")
	off.Enabled = false
	bad, badB := p0Sub(t, p0Full, "acct-bad")
	badB.factoryErr = errors.New("no such profile")
	plain, _ := p0Sub(t, p0Plain, "acct-p")
	unknown := feedsources.Subscription{ID: "p0nokind/x", Kind: p0NoKind, Name: "x", Account: "y", Enabled: true}

	deps := feedcollect.Deps{Home: "/home/test"}
	srcs, errs := feedcollect.SourcesFromConfig([]feedsources.Subscription{a, off, bad, plain, unknown}, deps)
	var ids []string
	for _, s := range srcs {
		ids = append(ids, s.Sub().ID)
	}
	slices.Sort(ids)
	want := []string{a.ID, plain.ID}
	slices.Sort(want)
	if !slices.Equal(ids, want) {
		t.Fatalf("built sources %v, want %v", ids, want)
	}
	if len(errs) != 2 || errs[bad.ID] == nil || errs[unknown.ID] == nil {
		t.Fatalf("errs = %v, want one for %s and one for %s", errs, bad.ID, unknown.ID)
	}
	if !strings.Contains(errs[unknown.ID].Error(), "unknown kind") {
		t.Fatalf("unknown kind error = %v", errs[unknown.ID])
	}
	if len(offB.buildList()) != 0 {
		t.Fatal("a disabled subscription was built")
	}
	builds := ab.buildList()
	if len(builds) != 1 || builds[0].Account != "acct-a" || ab.deps[0].Home != "/home/test" {
		t.Fatalf("factory got %+v / %+v", builds, ab.deps)
	}
	for _, s := range srcs {
		if s.Sub().ID == a.ID {
			if _, ok := s.(feedcollect.Tester); !ok {
				t.Fatal("full source lost its Tester")
			}
		}
	}
}

func TestPollNoMutesStoresSubAccountAndCursors(t *testing.T) {
	sub, b := p0Sub(t, p0Full, "acct-1")
	b.poll = func(n int, _ map[string]string) ([]domain.FeedEvent, map[string]string) {
		next := map[string]string{"pos": fmt.Sprint(n)}
		if n == 1 {
			ev := p0Event(sub, "e1", p0T0)
			ev.Entities = []domain.FeedEntity{{Kind: domain.FeedEntityIssue, Value: "PROJ-1"}}
			return []domain.FeedEvent{ev}, next
		}
		return nil, next
	}
	e := p0New(t, []feedsources.Subscription{sub}, nil)
	e.run(t)

	p0Eventually(t, "two polls", func() bool { return b.pollCount() >= 2 })
	p0Eventually(t, "the event stored", func() bool { return len(e.events(t, sub.ID)) == 1 })
	ev := e.events(t, sub.ID)[0]
	if ev.Source != p0Full || ev.Account != "acct-1" || ev.ExternalID != "e1" {
		t.Fatalf("stored event %+v", ev)
	}
	if !slices.Contains(ev.Entities, domain.FeedEntity{Kind: domain.FeedEntityIssue, Value: "PROJ-1"}) {
		t.Fatalf("source entities lost: %+v", ev.Entities)
	}

	b.mu.Lock()
	first, second := b.cursors[0], b.cursors[1]
	b.mu.Unlock()
	if len(first) != 0 {
		t.Fatalf("first poll got cursors %v, want none", first)
	}
	if second["pos"] != "1" {
		t.Fatalf("second poll got cursors %v, want pos=1", second)
	}
	curs, err := e.w.Cursors(context.Background(), domain.FeedSource(sub.ID))
	if err != nil {
		t.Fatal(err)
	}
	if curs["pos"] == "" {
		t.Fatalf("cursors are not keyed by the subscription id: %v", curs)
	}
	p0Eventually(t, "health active", func() bool {
		h, ok := e.health(t, sub.ID)
		return ok && h.State == "active" && h.Fails == 0 && h.Calls > 0
	})
}

func TestReloadStartsStopsAndRestarts(t *testing.T) {
	a, ab := p0Sub(t, p0Full, "acct")
	b, bb := p0Sub(t, p0Full, "acct")
	c, cb := p0Sub(t, p0Plain, "acct")
	e := p0New(t, []feedsources.Subscription{a, b}, nil)
	e.run(t)
	p0Eventually(t, "a and b poll", func() bool { return ab.pollCount() > 0 && bb.pollCount() > 0 })
	if cb.pollCount() != 0 {
		t.Fatal("c polled before it was added")
	}

	// a changes, b goes, c comes.
	a2 := a
	a2.Interval = "7m"
	e.write(t, []feedsources.Subscription{a2, c}, nil)
	p0Eventually(t, "c to start", func() bool { return cb.pollCount() > 0 })
	p0Eventually(t, "a to restart with its new value", func() bool {
		bl := ab.buildList()
		return len(bl) == 2 && bl[1].Interval == "7m"
	})
	time.Sleep(100 * time.Millisecond)
	stopped := bb.pollCount()
	time.Sleep(300 * time.Millisecond)
	if bb.pollCount() != stopped {
		t.Fatal("removed subscription b still polls")
	}
	if len(cb.buildList()) != 1 {
		t.Fatalf("c built %d times, want once", len(cb.buildList()))
	}

	// c is switched off; a is paused for an hour.
	c2 := c
	c2.Enabled = false
	a3 := a2
	a3.PausedUntil = p0T0.Add(time.Hour)
	e.write(t, []feedsources.Subscription{a3, c2}, nil)
	p0Eventually(t, "c off", func() bool { return e.state(t, c.ID) == "off" })
	p0Eventually(t, "a paused", func() bool { return e.state(t, a.ID) == "paused" })
	time.Sleep(100 * time.Millisecond)
	ap, cp := ab.pollCount(), cb.pollCount()
	time.Sleep(300 * time.Millisecond)
	if ab.pollCount() != ap || cb.pollCount() != cp {
		t.Fatalf("paused or disabled subscriptions still poll: a %d→%d c %d→%d", ap, ab.pollCount(), cp, cb.pollCount())
	}

	// The pause runs out without a file change.
	e.clock.Add(2 * time.Hour)
	p0Eventually(t, "a to resume after its pause", func() bool { return ab.pollCount() > ap })
	p0Eventually(t, "a active again", func() bool { return e.state(t, a.ID) == "active" })
}

func TestReloadHealthStates(t *testing.T) {
	failing, fb := p0Sub(t, p0Full, "acct")
	fb.err = errors.New("boom")
	auth, ab := p0Sub(t, p0Full, "acct")
	ab.err = fmt.Errorf("token rejected: %w", feedcollect.ErrNeedsAuth)
	perm, pb := p0Sub(t, p0Full, "acct")
	pb.err = fmt.Errorf("AccessDenied: %w", feedcollect.ErrNeedsPermission)
	unknown := feedsources.Subscription{ID: "p0nokind/z", Kind: p0NoKind, Name: "z", Account: "y", Enabled: true}

	e := p0New(t, []feedsources.Subscription{failing, auth, perm, unknown}, nil)
	e.run(t)

	p0Eventually(t, "unknown kind failing", func() bool {
		h, ok := e.health(t, unknown.ID)
		return ok && h.State == "failing" && h.Detail == "unknown kind"
	})
	p0Eventually(t, "three failed polls", func() bool {
		h, ok := e.health(t, failing.ID)
		return ok && h.Fails >= 3 && h.State == "failing" && strings.Contains(h.Error, "boom")
	})
	// needs_auth and needs_permission win over failing, however many polls failed.
	p0Eventually(t, "needs_auth", func() bool {
		h, ok := e.health(t, auth.ID)
		return ok && h.Fails >= 3 && h.State == "needs_auth"
	})
	p0Eventually(t, "needs_permission", func() bool {
		h, ok := e.health(t, perm.ID)
		return ok && h.Fails >= 3 && h.State == "needs_permission"
	})

	fb.setErr(nil)
	p0Eventually(t, "recovery", func() bool {
		h, ok := e.health(t, failing.ID)
		return ok && h.State == "active" && h.Fails == 0 && !h.LastOK.IsZero()
	})
}

func TestPurgeRequests(t *testing.T) {
	keep, _ := p0Sub(t, p0Full, "acct")
	gone := feedsources.Subscription{ID: "p0gone/x", Kind: "p0gone", Name: "x", Account: "acct"}
	reqs := []feedsources.Request{
		{ID: "00000000000000a1", Sub: gone.ID, Op: feedsources.RequestPurge, At: p0T0},
		{ID: "00000000000000a2", Sub: keep.ID, Op: feedsources.RequestPurge, Before: p0T0.Add(-time.Hour), At: p0T0},
	}
	e := p0New(t, []feedsources.Subscription{keep}, reqs)
	if _, err := e.w.Append(context.Background(), []domain.FeedEvent{
		p0Event(gone, "g1", p0T0.Add(-2*time.Hour)),
		p0Event(gone, "g2", p0T0.Add(-time.Minute)),
		p0Event(keep, "k-old", p0T0.Add(-48*time.Hour)),
		p0Event(keep, "k-new", p0T0.Add(-time.Minute)),
	}, nil); err != nil {
		t.Fatal(err)
	}
	e.run(t)

	all := e.waitRequest(t, "00000000000000a1")
	if all.State != "done" || all.Sub != gone.ID || all.Op != "purge" || resultEvents(t, all) != 2 {
		t.Fatalf("purge of a removed subscription: %+v", all)
	}
	older := e.waitRequest(t, "00000000000000a2")
	if older.State != "done" || resultEvents(t, older) != 1 || older.EndedAt.IsZero() || older.StartedAt.IsZero() {
		t.Fatalf("purge with before: %+v", older)
	}
	if n := len(e.events(t, gone.ID)); n != 0 {
		t.Fatalf("%d events of the purged subscription left", n)
	}
	left := e.events(t, keep.ID)
	if len(left) != 1 || left[0].ExternalID != "k-new" {
		t.Fatalf("purge with before left %+v, want only k-new", left)
	}
	for _, id := range []string{"00000000000000a1", "00000000000000a2"} {
		seen, err := e.w.RequestSeen(context.Background(), id)
		if err != nil || !seen {
			t.Fatalf("RequestSeen(%s) = %v, %v", id, seen, err)
		}
	}

	// A reload with the requests still listed runs neither again.
	e.write(t, []feedsources.Subscription{keep}, reqs)
	time.Sleep(300 * time.Millisecond)
	if r, _ := e.request(t, "00000000000000a1"); r.State != "done" || resultEvents(t, r) != 2 || !r.EndedAt.Equal(all.EndedAt) {
		t.Fatalf("purge ran twice: %+v", r)
	}
}

func TestPurgeOrphansAndRetentionAtStart(t *testing.T) {
	short, _ := p0Sub(t, p0Full, "acct")
	short.Retention = "2d"
	orphan := feedsources.Subscription{ID: "p0old/y", Kind: "p0old", Name: "y", Account: "acct"}
	e := p0New(t, []feedsources.Subscription{short}, nil)
	if _, err := e.w.Append(context.Background(), []domain.FeedEvent{
		p0Event(short, "old", p0T0.Add(-72*time.Hour)),
		p0Event(short, "recent", p0T0.Add(-24*time.Hour)),
		p0Event(orphan, "o1", p0T0),
	}, nil); err != nil {
		t.Fatal(err)
	}
	e.run(t)
	p0Eventually(t, "the orphan pruned", func() bool { return len(e.events(t, orphan.ID)) == 0 })
	p0Eventually(t, "retention applied", func() bool {
		left := e.events(t, short.ID)
		return len(left) == 1 && left[0].ExternalID == "recent"
	})
}

func TestBackfillRequests(t *testing.T) {
	full, fb := p0Sub(t, p0Full, "acct")
	fb.backfill = []domain.FeedEvent{p0Event(full, "b1", p0T0.Add(-48*time.Hour)), p0Event(full, "b2", p0T0.Add(-24*time.Hour))}
	plain, _ := p0Sub(t, p0Plain, "acct")
	reqs := []feedsources.Request{
		{ID: "00000000000000b1", Sub: full.ID, Op: feedsources.RequestBackfill, Days: 3, At: p0T0},
		{ID: "00000000000000b2", Sub: plain.ID, Op: feedsources.RequestBackfill, Days: 1, At: p0T0},
	}
	e := p0New(t, []feedsources.Subscription{full, plain}, reqs)
	e.run(t)

	done := e.waitRequest(t, "00000000000000b1")
	if done.State != "done" || resultEvents(t, done) != 2 {
		t.Fatalf("backfill: %+v", done)
	}
	fb.mu.Lock()
	since := slices.Clone(fb.bfSince)
	fb.mu.Unlock()
	if len(since) != 1 || !since[0].Equal(p0T0.Add(-72*time.Hour)) {
		t.Fatalf("Backfill since = %v, want now - 3 days", since)
	}
	if n := len(e.events(t, full.ID)); n != 2 {
		t.Fatalf("backfilled events stored = %d, want 2", n)
	}
	curs, err := e.w.Cursors(context.Background(), domain.FeedSource(full.ID))
	if err != nil || len(curs) != 0 {
		t.Fatalf("backfill moved cursors: %v %v", curs, err)
	}

	failed := e.waitRequest(t, "00000000000000b2")
	if failed.State != "failed" || !strings.Contains(failed.Error, "backfill not supported") {
		t.Fatalf("backfill of a source without Backfiller: %+v", failed)
	}
}

func TestReloadRunsTestAndDryRunRequests(t *testing.T) {
	full, fb := p0Sub(t, p0Full, "acct")
	fb.checks = []feedcollect.TestCheck{
		{Name: "x:Describe", OK: true},
		{Name: "x:Read", OK: false, Permission: "x:Read", Error: "AccessDenied"},
	}
	fb.counts = map[string]int{"iam.amazonaws.com/CreateRole": 3}
	plain, pb := p0Sub(t, p0Plain, "acct")
	pb.poll = func(_ int, cursors map[string]string) ([]domain.FeedEvent, map[string]string) {
		if len(cursors) == 0 { // only the test poll has no cursors
			return []domain.FeedEvent{p0Event(plain, "probe", p0T0)}, map[string]string{"pos": "probe"}
		}
		return nil, cursors
	}
	reqs := []feedsources.Request{
		{ID: "00000000000000c1", Sub: full.ID, Op: feedsources.RequestTest, At: p0T0},
		{ID: "00000000000000c2", Sub: plain.ID, Op: feedsources.RequestTest, At: p0T0},
		{ID: "00000000000000c3", Sub: full.ID, Op: feedsources.RequestDryRun, Hours: 4, At: p0T0},
	}
	e := p0New(t, []feedsources.Subscription{full, plain}, reqs)
	if _, err := e.w.Append(context.Background(), nil, map[feeddb.CursorKey]string{{Source: domain.FeedSource(plain.ID), Key: "pos"}: "9"}); err != nil {
		t.Fatal(err)
	}
	e.run(t)

	tested := e.waitRequest(t, "00000000000000c1")
	var checks []feedcollect.TestCheck
	if err := json.Unmarshal(resultMap(t, tested)["checks"], &checks); err != nil {
		t.Fatalf("test result %q: %v", tested.Result, err)
	}
	if tested.State != "done" || len(checks) != 2 || checks[1].Permission != "x:Read" || checks[1].OK {
		t.Fatalf("test request: %+v %+v", tested, checks)
	}

	probe := e.waitRequest(t, "00000000000000c2")
	if probe.State != "done" {
		t.Fatalf("test of a source without Tester: %+v", probe)
	}
	if _, ok := resultMap(t, probe)["checks"]; !ok {
		t.Fatalf("test result %q has no checks", probe.Result)
	}
	if n := len(e.events(t, plain.ID)); n != 0 {
		t.Fatalf("the test poll stored %d events", n)
	}
	curs, err := e.w.Cursors(context.Background(), domain.FeedSource(plain.ID))
	if err != nil || curs["pos"] != "9" {
		t.Fatalf("the test poll moved cursors: %v %v", curs, err)
	}

	dry := e.waitRequest(t, "00000000000000c3")
	var counts map[string]int
	if err := json.Unmarshal(resultMap(t, dry)["counts"], &counts); err != nil {
		t.Fatalf("dryrun result %q: %v", dry.Result, err)
	}
	if dry.State != "done" || counts["iam.amazonaws.com/CreateRole"] != 3 {
		t.Fatalf("dryrun: %+v %v", dry, counts)
	}
	fb.mu.Lock()
	since := slices.Clone(fb.drySince)
	fb.mu.Unlock()
	if len(since) != 1 || !since[0].Equal(p0T0.Add(-4*time.Hour)) {
		t.Fatalf("DryRun since = %v, want now - 4h", since)
	}
}
