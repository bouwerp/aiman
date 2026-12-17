package main

import (
	"context"
	"errors"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	harnessscanner "github.com/bouwerp/aiman/build/harness-scanner"
	"github.com/bouwerp/aiman/internal/agentjob"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feed"
	"github.com/bouwerp/aiman/internal/feeddb"
	"github.com/bouwerp/aiman/internal/feedsources"
	"github.com/bouwerp/aiman/internal/harness/images"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/slack"
	"github.com/bouwerp/aiman/internal/infra/sqlite"
	"github.com/bouwerp/aiman/internal/server"
)

// lazyFeedDB opens feed.db on first use and again after a failure, so serve
// can start before the collector has created the file. Until then every
// method answers feeddb.ErrNoDatabase.
type lazyFeedDB struct {
	path string
	mu   sync.Mutex
	rd   *feeddb.Reader
}

func (l *lazyFeedDB) handle() (*feeddb.Reader, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rd != nil {
		return l.rd, nil
	}
	rd, err := feeddb.OpenReader(l.path)
	if err != nil {
		return nil, err
	}
	l.rd = rd
	return rd, nil
}

func (l *lazyFeedDB) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rd != nil {
		_ = l.rd.Close()
	}
}

func (l *lazyFeedDB) After(ctx context.Context, afterID int64, limit int) ([]domain.FeedEvent, error) {
	rd, err := l.handle()
	if err != nil {
		return nil, err
	}
	return rd.After(ctx, afterID, limit)
}

func (l *lazyFeedDB) ByIDs(ctx context.Context, ids []int64) ([]domain.FeedEvent, error) {
	rd, err := l.handle()
	if err != nil {
		return nil, err
	}
	return rd.ByIDs(ctx, ids)
}

func (l *lazyFeedDB) Thread(ctx context.Context, key string, beforeID int64, limit int) ([]domain.FeedEvent, error) {
	rd, err := l.handle()
	if err != nil {
		return nil, err
	}
	return rd.Thread(ctx, key, beforeID, limit)
}

func (l *lazyFeedDB) Health(ctx context.Context) ([]feeddb.Health, error) {
	rd, err := l.handle()
	if err != nil {
		return nil, err
	}
	return rd.Health(ctx)
}

// feedEvents is what the feed RPCs read: digest ids resolved, plus the
// browser's reads straight from feed.db.
type feedEvents struct {
	feed.DigestReader
	db *lazyFeedDB
}

func (f feedEvents) Health(ctx context.Context) ([]feeddb.Health, error) { return f.db.Health(ctx) }

func (f feedEvents) Search(ctx context.Context, q feeddb.SearchQuery) ([]feeddb.SearchHit, bool, error) {
	rd, err := f.db.handle()
	if err != nil {
		return nil, false, err
	}
	return rd.Search(ctx, q)
}

func (f feedEvents) Event(ctx context.Context, id int64) (domain.FeedEvent, error) {
	rd, err := f.db.handle()
	if err != nil {
		return domain.FeedEvent{}, err
	}
	return rd.Event(ctx, id)
}

func (f feedEvents) Document(ctx context.Context, id int64, offset, limit int) (feeddb.Document, error) {
	rd, err := f.db.handle()
	if err != nil {
		return feeddb.Document{}, err
	}
	return rd.Document(ctx, id, offset, limit)
}

func (f feedEvents) ByEntity(ctx context.Context, e domain.FeedEntity, beforeID int64, limit int) ([]domain.FeedEvent, error) {
	rd, err := f.db.handle()
	if err != nil {
		return nil, err
	}
	return rd.ByEntity(ctx, e, beforeID, limit)
}

func (f feedEvents) Counts(ctx context.Context, since time.Time) (map[string]feeddb.SubCount, error) {
	rd, err := f.db.handle()
	if err != nil {
		return nil, err
	}
	return rd.Counts(ctx, since)
}

func (f feedEvents) Requests(ctx context.Context, sub string) ([]feeddb.Request, error) {
	rd, err := f.db.handle()
	if err != nil {
		return nil, err
	}
	return rd.Requests(ctx, sub)
}

func (f feedEvents) Insights(ctx context.Context, q feeddb.InsightQuery) ([]domain.FeedInsight, error) {
	rd, err := f.db.handle()
	if err != nil {
		return nil, err
	}
	return rd.Insights(ctx, q)
}

// feedAccounts lists the accounts a subscription may name on this host
// (docs/specs/intel-feed.md §2.4): never a credential.
func feedAccounts(cfg *config.Config, dir string) func(context.Context) ([]server.FeedAccount, error) {
	home := filepath.Dir(dir)
	return func(context.Context) ([]server.FeedAccount, error) {
		out := []server.FeedAccount{{Kind: domain.FeedKindAiman, Name: "local"}, {Kind: domain.FeedKindGitHub, Name: "github.com"}}
		if slackConfigured(slack.TokenPath(dir)) {
			out = append(out, server.FeedAccount{Kind: domain.FeedKindSlack, Name: "main"})
		}
		if j := cfg.Integrations.Jira; j.URL != "" {
			out = append(out, server.FeedAccount{Kind: domain.FeedKindJira, Name: "default", Detail: hostOfURL(j.URL)})
		}
		accts, err := feedsources.LoadAccounts(home)
		if err != nil {
			return nil, err
		}
		for _, j := range accts.Jira {
			out = append(out, server.FeedAccount{Kind: domain.FeedKindJira, Name: j.Name, Detail: hostOfURL(j.URL)})
		}
		for _, d := range cfg.AWS.Delegations {
			if d.Profile != "" {
				out = append(out, server.FeedAccount{Kind: "aws", Name: d.Profile, Detail: strings.Join(d.Regions, ",")})
			}
		}
		if _, err := os.Stat(filepath.Join(dir, "google-oauth.json")); err == nil {
			out = append(out, server.FeedAccount{Kind: domain.FeedKindMeet, Name: "google"})
		}
		return out, nil
	}
}

// hostOfURL is the host of a site URL, else the text as it is.
func hostOfURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		return u.Host
	}
	return raw
}

// feedAgent is feed.agent and feed.model when set, else the first entry of
// feed.tier whose agent the job container can run and is on PATH.
func feedAgent(cfg *config.Config) (string, string) {
	f := cfg.Feed
	if f.Agent != "" {
		return f.Agent, f.Model
	}
	for _, e := range cfg.Agents.Tier(f.TierOrDefault()) {
		name := filepath.Base(e.Agent)
		if !agentjob.Supported(name) {
			continue
		}
		if _, err := exec.LookPath(name); err == nil {
			return name, e.Model
		}
	}
	return "", ""
}

// slackConfigured is true when a Slack login file or token env var exists.
func slackConfigured(path string) bool {
	if strings.TrimSpace(os.Getenv("AIMAN_SLACK_USER_TOKEN")) != "" {
		return true
	}
	_, err := os.Stat(path)
	return err == nil
}

// wireFeed wires the feed RPCs and, when feed.enabled, starts the manager.
// It returns a closer for the feed.db handles, or nil.
func wireFeed(ctx context.Context, srv *server.Server, cfg *config.Config, dir string, db *sqlite.Repository) func() {
	f := cfg.Feed
	if !f.EnabledOrDefault() {
		srv.SetFeed(server.FeedDeps{Settings: f})
		return nil
	}
	importFeedSources(dir, f)
	fdir := filepath.Join(dir, "feed")
	lazy := &lazyFeedDB{path: feeddb.Path(dir)}
	if _, err := lazy.handle(); errors.Is(err, feeddb.ErrNoDatabase) {
		log.Printf("feed: the collector has not started yet (no %s)", lazy.path)
	} else if err != nil {
		log.Printf("feed: open %s: %v", lazy.path, err)
	}
	events := feedEvents{DigestReader: feed.DigestReader{EventReader: lazy, Digests: db}, db: lazy}
	agent, model := feedAgent(cfg)
	bin, err := os.Executable()
	if err == nil {
		bin, err = filepath.EvalSymlinks(bin)
	}
	if err != nil {
		log.Printf("feed: locate the aiman binary: %v", err)
	}
	args, warns := cfg.Harness.Images.ScannerBuildArgs()
	for _, w := range warns {
		log.Printf("config: %s", w)
	}
	image := &images.ScannerImage{Docker: images.ExecDockerCLI, Dockerfile: harnessscanner.Dockerfile, BuildArgs: args,
		Dir: filepath.Join(dir, "harness")}
	runJob := feed.NewJobRunner(agentjob.Options{
		Image: image.Ensure, AimanBin: bin, UID: os.Getuid(), GID: os.Getgid(),
	})
	subs := feedSubscriptions{store: feedsources.Store{Path: feedsources.Path(filepath.Dir(dir))}}
	insights := &lazyInsights{path: lazy.path, db: lazy}
	m, err := feed.NewManager(feed.ManagerOptions{
		Events: events, Store: db, RunJob: runJob, Dir: fdir,
		Agent: agent, Model: model,
		Interval: f.IntervalOrDefault(), UrgentGap: f.UrgentGapOrDefault(),
		DailyBatches: f.DailyBatchesOrDefault(), RunTimeout: f.RunTimeoutOrDefault(),
		Digests: db,
		Context: func(ctx context.Context) ([]feed.SessionFacts, error) {
			return srv.FeedContext(ctx, subs.groups())
		},
		Gate:        srv.PressureOpen,
		Exact:       srv.ExactRedactions,
		CondenseOff: subs.condenseOff,
		Insights:    insights,
		OnBatch:     srv.FeedBatchChanged,
		OnInsights: func(batch int64, _ int) {
			srv.FeedBatchChanged(domain.FeedBatch{ID: batch, State: domain.FeedBatchState("insights")})
		},
		Log: log.Printf,
	})
	if err != nil {
		log.Printf("feed unavailable: %v", err)
		lazy.Close()
		return nil
	}
	go insights.prune(ctx, f.InsightRetentionOrDefault())
	srv.SetFeed(server.FeedDeps{Enabled: true, Store: db, Events: events, Dir: fdir, Settings: f,
		Sources: subs.store, Accounts: feedAccounts(cfg, dir)})
	if f.PushOn() {
		pusher := srv.FeedPusher(filepath.Join(fdir, "push.json"), f.PushMinGapOrDefault())
		go srv.RunFeedPush(ctx, pusher, events, feedPushOn(dir))
		go srv.RunFeedOutcomes(ctx)
		go pruneFeedPushNotes(ctx, srv, f.RetentionOrDefault())
	}
	if agent == "" {
		log.Printf("feed: no agent the job container can run in feed.agent or the %s tier; batches wait", f.TierOrDefault())
	} else {
		go m.Run(ctx)
	}
	return func() {
		insights.Close()
		lazy.Close()
	}
}

// importFeedSources turns feed.sessions, feed.github and feed.slack into
// subscriptions in ~/.aiman/feed-sources.yaml once (feedsources.ImportLegacy),
// and after that warns once per start when those blocks are still set.
func importFeedSources(dir string, f config.FeedConfig) {
	store := feedsources.Store{Path: feedsources.Path(filepath.Dir(dir))}
	file, err := store.Load()
	if err != nil {
		log.Printf("feed: read subscriptions: %v", err)
		return
	}
	if file.Imported {
		if feedsources.LegacySet(f) {
			log.Printf("feed: feed.sessions, feed.github and feed.slack were imported into %s once and no longer apply", store.Path)
		}
		return
	}
	if err := feedsources.ImportLegacy(store, f, slackConfigured(slack.TokenPath(dir))); err != nil {
		log.Printf("feed: import feed sources: %v", err)
		return
	}
	log.Printf("feed: imported feed.sessions, feed.github and feed.slack into %s", store.Path)
}

// feedSubscriptions reads the subscription store for the manager: the
// groups the aiman subscriptions narrow context.md to, and the subscriptions
// whose events are not condensed. An unreadable store keeps the last good
// answer.
type feedSubscriptions struct {
	store feedsources.Store
	mu    sync.Mutex
	last  feedsources.File
	err   string
}

func (f *feedSubscriptions) load() feedsources.File {
	f.mu.Lock()
	defer f.mu.Unlock()
	file, err := f.store.Load()
	if err != nil {
		if err.Error() != f.err {
			f.err = err.Error()
			log.Printf("feed: read subscriptions: %v", err)
		}
		return f.last
	}
	f.last, f.err = file, ""
	return file
}

// groups is the union of the enabled aiman subscriptions' groups; empty is
// every group.
func (f *feedSubscriptions) groups() []string {
	var out []string
	for _, s := range f.load().Subscriptions {
		if s.Kind != domain.FeedKindAiman || !s.Enabled {
			continue
		}
		if len(s.Scope.Groups) == 0 {
			return nil
		}
		for _, g := range s.Scope.Groups {
			if !slices.Contains(out, g) {
				out = append(out, g)
			}
		}
	}
	return out
}

// feedPushOn reads each subscription's push switch from the subscription
// file on every call, so a change applies without a restart. An unknown
// subscription pushes nothing.
func feedPushOn(dir string) func(sub string) bool {
	store := feedsources.Store{Path: feedsources.Path(filepath.Dir(dir))}
	var (
		mu     sync.Mutex
		loaded time.Time
		file   feedsources.File
		loadOK bool
	)
	return func(sub string) bool {
		mu.Lock()
		if time.Since(loaded) > 5*time.Second {
			f, err := store.Load()
			file, loadOK, loaded = f, err == nil, time.Now()
		}
		f, ok := file, loadOK
		mu.Unlock()
		if !ok {
			return false
		}
		for _, s := range f.Subscriptions {
			if s.ID == sub {
				return s.Enabled && s.PushOn()
			}
		}
		return false
	}
}

// condenseOff names the subscriptions with condense off.
func (f *feedSubscriptions) condenseOff() map[string]bool {
	off := map[string]bool{}
	for _, s := range f.load().Subscriptions {
		if !s.CondenseOn() {
			off[s.ID] = true
		}
	}
	return off
}

// lazyInsights is feed.InsightStore over feed.db: Put through an
// InsightWriter opened on first use (the collector creates the file), Current
// through the shared reader.
type lazyInsights struct {
	path string
	db   *lazyFeedDB
	mu   sync.Mutex
	w    *feeddb.InsightWriter
}

func (l *lazyInsights) writer() (*feeddb.InsightWriter, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w != nil {
		return l.w, nil
	}
	w, err := feeddb.OpenInsightWriter(l.path)
	if err != nil {
		return nil, err
	}
	l.w = w
	return w, nil
}

func (l *lazyInsights) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.w != nil {
		_ = l.w.Close()
	}
}

func (l *lazyInsights) Put(ctx context.Context, in domain.FeedInsight) (domain.FeedInsight, error) {
	w, err := l.writer()
	if err != nil {
		return in, err
	}
	return w.Put(ctx, in)
}

// insightQueryMax is feeddb's largest Insights page.
const insightQueryMax = 200

func (l *lazyInsights) Current(ctx context.Context, topics []string) ([]domain.FeedInsight, error) {
	rd, err := l.db.handle()
	if err != nil {
		return nil, err
	}
	var out []domain.FeedInsight
	for chunk := range slices.Chunk(topics, insightQueryMax) {
		got, err := rd.Insights(ctx, feeddb.InsightQuery{Topics: chunk, Limit: insightQueryMax})
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}

// pruneFeedPushNotes deletes push notes older than retention once an hour
// until ctx ends.
func pruneFeedPushNotes(ctx context.Context, srv *server.Server, retention time.Duration) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		if err := srv.PruneFeedPushNotes(ctx, time.Now().Add(-retention)); err != nil {
			log.Printf("feed: prune push notes: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// prune deletes insights older than retention once an hour until ctx ends.
func (l *lazyInsights) prune(ctx context.Context, retention time.Duration) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		w, err := l.writer()
		if errors.Is(err, feeddb.ErrNoDatabase) {
			continue
		}
		if err != nil {
			log.Printf("feed: prune insights: %v", err)
			continue
		}
		if n, err := w.PruneInsights(ctx, time.Now().Add(-retention)); err != nil {
			log.Printf("feed: prune insights: %v", err)
		} else if n > 0 {
			log.Printf("feed: pruned %d insights older than %s", n, retention)
		}
	}
}
