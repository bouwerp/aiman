package feedcollect

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedsources"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// FirstPollWindow is the furthest back a source reads when it polls with
// empty cursors.
const FirstPollWindow = 7 * 24 * time.Hour

// Source reads one subscription. Poll returns processed events and the new
// cursors; it sets Sub, Account and Source on every event, and the Entities
// it knows, and stores nothing.
type Source interface {
	Sub() feedsources.Subscription
	Every() time.Duration
	Poll(ctx context.Context, cursors map[string]string) ([]domain.FeedEvent, map[string]string, error)
}

// Tester is a Source that can check its account and permissions.
type Tester interface {
	Test(ctx context.Context) ([]TestCheck, error)
}

// Backfiller is a Source that can read items newer than since without
// moving its cursors.
type Backfiller interface {
	Backfill(ctx context.Context, since time.Time) ([]domain.FeedEvent, error)
}

// DryRunner is a Source that can count what it would store since a time.
type DryRunner interface {
	DryRun(ctx context.Context, since time.Time) (map[string]int, error)
}

// TestCheck is one check of a test request.
type TestCheck struct {
	Name       string `json:"name"` // "cloudformation:DescribeStackEvents"
	OK         bool   `json:"ok"`
	Permission string `json:"permission,omitempty"` // the IAM action or OAuth scope that is missing
	Error      string `json:"error,omitempty"`      // redacted, one line
}

// ErrNeedsAuth and ErrNeedsPermission mark a poll or test failure that the
// collector shows as needs_auth or needs_permission. Wrap them.
var (
	ErrNeedsAuth       = errors.New("needs auth")
	ErrNeedsPermission = errors.New("needs permission")
)

// AWSRunner runs `aws --profile <profile> --region <region> --output json
// <args…>` and returns stdout.
type AWSRunner func(ctx context.Context, profile, region string, args ...string) ([]byte, error)

// Deps is what a Factory may use to build a source.
type Deps struct {
	Home  string         // the user's home; ~/.aiman is Home/.aiman
	Serve *config.Config // the host's ~/.aiman/config.yaml as serve reads it
	RPC   RPCFunc        // serve's socket
	GH    func(ctx context.Context, args ...string) ([]byte, error)
	AWS   AWSRunner
	HTTP  *http.Client
	Now   func() time.Time
	Log   func(format string, args ...any)
}

// AimanDir is Home/.aiman.
func (d Deps) AimanDir() string { return filepath.Join(d.Home, config.DirName) }

// Factory builds the source of one subscription.
type Factory func(sub feedsources.Subscription, d Deps) (Source, error)

var registry = struct {
	sync.RWMutex
	kinds     map[domain.FeedSource]Factory
	extractor func(domain.FeedEvent) []domain.FeedEntity
}{kinds: map[domain.FeedSource]Factory{}}

// RegisterKind registers the factory of a kind. Each kind's file calls it
// from init; a second registration of a kind panics.
func RegisterKind(k domain.FeedSource, f Factory) {
	registry.Lock()
	defer registry.Unlock()
	if _, dup := registry.kinds[k]; dup {
		panic(fmt.Sprintf("feedcollect: kind %q registered twice", k))
	}
	registry.kinds[k] = f
}

// RegisterExtractor sets the entity extractor the collector runs on every
// polled event. Without one, events keep only the entities their source set.
func RegisterExtractor(fn func(domain.FeedEvent) []domain.FeedEntity) {
	registry.Lock()
	defer registry.Unlock()
	registry.extractor = fn
}

func factoryOf(k domain.FeedSource) (Factory, bool) {
	registry.RLock()
	defer registry.RUnlock()
	f, ok := registry.kinds[k]
	return f, ok
}

func extractor() func(domain.FeedEvent) []domain.FeedEntity {
	registry.RLock()
	defer registry.RUnlock()
	return registry.extractor
}

// errUnknownKind is the build error of a kind with no factory.
var errUnknownKind = errors.New("unknown kind")

// build runs a subscription's factory, enabled or not.
func build(sub feedsources.Subscription, d Deps) (Source, error) {
	f, ok := factoryOf(sub.Kind)
	if !ok {
		return nil, fmt.Errorf("%s: %w %q", sub.ID, errUnknownKind, sub.Kind)
	}
	src, err := f(sub, d)
	if err != nil {
		return nil, err
	}
	if src == nil {
		return nil, fmt.Errorf("%s: the %s factory built no source", sub.ID, sub.Kind)
	}
	return src, nil
}

// SourcesFromConfig builds a Source for every enabled subscription whose
// kind is registered. errs holds one entry per enabled subscription that
// could not be built, an unregistered kind included.
func SourcesFromConfig(subs []feedsources.Subscription, d Deps) (srcs []Source, errs map[string]error) {
	errs = map[string]error{}
	for _, sub := range subs {
		if !sub.Enabled {
			continue
		}
		src, err := build(sub, d)
		if err != nil {
			errs[sub.ID] = err
			continue
		}
		srcs = append(srcs, src)
	}
	return srcs, errs
}

// everyOr is the subscription's own interval when it sets one, else def.
func everyOr(sub feedsources.Subscription, def time.Duration) time.Duration {
	if sub.Interval != "" {
		return sub.IntervalOrDefault()
	}
	return def
}
