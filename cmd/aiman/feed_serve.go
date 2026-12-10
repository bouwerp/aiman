package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/exec"
	"path/filepath"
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

// feedEvents is what the feed RPCs read: digest ids resolved, plus health.
type feedEvents struct {
	feed.DigestReader
	db *lazyFeedDB
}

func (f feedEvents) Health(ctx context.Context) ([]feeddb.Health, error) { return f.db.Health(ctx) }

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
	groups := f.Sessions.Groups
	m, err := feed.NewManager(feed.ManagerOptions{
		Events: events, Store: db, RunJob: runJob, Dir: fdir,
		Agent: agent, Model: model,
		Interval: f.IntervalOrDefault(), UrgentGap: f.UrgentGapOrDefault(),
		DailyBatches: f.DailyBatchesOrDefault(), RunTimeout: f.RunTimeoutOrDefault(),
		Digests:    db,
		Context:    func(ctx context.Context) ([]feed.SessionFacts, error) { return srv.FeedContext(ctx, groups) },
		Gate:       srv.PressureOpen,
		OffSources: feedOffSources(f),
		OnBatch:    srv.FeedBatchChanged,
		Log:        log.Printf,
	})
	if err != nil {
		log.Printf("feed unavailable: %v", err)
		lazy.Close()
		return nil
	}
	srv.SetFeed(server.FeedDeps{Enabled: true, Store: db, Events: events, Dir: fdir, Settings: f})
	if f.PushOn() {
		pusher := srv.FeedPusher(filepath.Join(fdir, "push.json"), f.PushMinGapOrDefault())
		go srv.RunFeedPush(ctx, pusher, events, feedPushOn(dir))
	}
	if agent == "" {
		log.Printf("feed: no agent the job container can run in feed.agent or the %s tier; batches wait", f.TierOrDefault())
	} else {
		go m.Run(ctx)
	}
	return lazy.Close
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

// feedOffSources is the config's switched-off sources as feed sources.
func feedOffSources(f config.FeedConfig) []domain.FeedSource {
	var out []domain.FeedSource
	for _, s := range f.OffSources() {
		out = append(out, domain.FeedSource(s))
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
