package memory

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

const (
	healthTTL   = 5 * time.Second
	spendTTL    = time.Minute
	recallLimit = 10 * time.Second
	healthLimit = 3 * time.Second
)

// Broker is serve's memory broker. Its methods are safe for concurrent use.
type Broker struct {
	c     Engine
	q     *queue
	cfg   Config
	now   func() time.Time
	llm   func() string
	turns TurnReader

	imageDigest func(ctx context.Context) string
	wantDigest  string

	mu         sync.Mutex
	redactions func() []string
	ledger     LedgerFunc
	healthAt   time.Time
	healthy    bool
	spendAt    time.Time
	spendDay   time.Time
	spend      int
	failures   []time.Time

	drainMu sync.Mutex
	turnsMu sync.Mutex
}

// NewBroker opens the queue tables and returns a broker.
func NewBroker(o Options) (*Broker, error) {
	eng := o.Engine
	if eng == nil && o.Client != nil {
		eng = o.Client
	}
	if eng == nil || o.DB == nil || o.Dir == "" {
		return nil, errors.New("memory: broker needs an engine, a database and a directory")
	}
	if err := os.MkdirAll(filepath.Join(o.Dir, "queue"), 0o700); err != nil {
		return nil, fmt.Errorf("memory: queue directory: %w", err)
	}
	//nolint:gosec // G302: a directory needs its search bit; 0700 keeps it to serve's user
	if err := os.Chmod(filepath.Join(o.Dir, "queue"), 0o700); err != nil {
		return nil, fmt.Errorf("memory: queue directory: %w", err)
	}
	q, err := openQueue(o.DB, filepath.Join(o.Dir, "queue"))
	if err != nil {
		return nil, err
	}
	b := &Broker{c: eng, q: q, cfg: o.Config, now: o.Now, llm: o.LLM, turns: o.Turns,
		imageDigest: o.ImageDigest, wantDigest: o.WantDigest}
	if b.now == nil {
		b.now = time.Now
	}
	if b.llm == nil {
		b.llm = func() string { return "ok" }
	}
	if b.cfg.RetainEvery <= 0 {
		b.cfg.RetainEvery = DefaultRetainEvery
	}
	if b.cfg.RecallBudget <= 0 {
		b.cfg.RecallBudget = DefaultRecallBudget
	}
	return b, nil
}

// SetRedactions sets the source of exact values every retained text masks.
func (b *Broker) SetRedactions(fn func() []string) {
	b.mu.Lock()
	b.redactions = fn
	b.mu.Unlock()
}

// SetLedger sets where the broker records its ledger rows.
func (b *Broker) SetLedger(fn LedgerFunc) {
	b.mu.Lock()
	b.ledger = fn
	b.mu.Unlock()
}

func (b *Broker) exact() []string {
	b.mu.Lock()
	fn := b.redactions
	b.mu.Unlock()
	if fn == nil {
		return nil
	}
	return fn()
}

func (b *Broker) record(ctx context.Context, ledger string, kind domain.EventKind, payload any) {
	b.mu.Lock()
	fn := b.ledger
	b.mu.Unlock()
	if fn != nil && ledger != "" {
		fn(ctx, ledger, kind, payload)
	}
}

// healthyNow is GET /health, cached for 5s by the broker's clock.
func (b *Broker) healthyNow(ctx context.Context) bool {
	now := b.now()
	b.mu.Lock()
	if !b.healthAt.IsZero() && now.Sub(b.healthAt) < healthTTL && !now.Before(b.healthAt) {
		ok := b.healthy
		b.mu.Unlock()
		return ok
	}
	b.mu.Unlock()
	hctx, cancel := context.WithTimeout(ctx, healthLimit)
	err := b.c.Health(hctx)
	cancel()
	b.mu.Lock()
	b.healthAt, b.healthy = now, err == nil
	b.mu.Unlock()
	return err == nil
}

// localMidnight is the start of the local day of t.
func localMidnight(t time.Time) time.Time {
	t = t.Local()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.Local)
}

// spentToday is the LLM tokens every bank spent since local midnight, cached
// for a minute within one day.
func (b *Broker) spentToday(ctx context.Context) (int, error) {
	if !b.c.Capabilities().Spend {
		return 0, nil
	}
	now := b.now()
	day := localMidnight(now)
	b.mu.Lock()
	if b.spendDay.Equal(day) && now.Sub(b.spendAt) < spendTTL && !now.Before(b.spendAt) {
		n := b.spend
		b.mu.Unlock()
		return n, nil
	}
	b.mu.Unlock()
	banks, err := b.c.Banks(ctx)
	if err != nil {
		return 0, err
	}
	total := 0
	for _, bank := range banks {
		n, err := b.c.LLMTokensSince(ctx, bank, day)
		if err != nil {
			return 0, err
		}
		total += n
	}
	b.mu.Lock()
	b.spendAt, b.spendDay, b.spend = now, day, total
	b.mu.Unlock()
	return total, nil
}

// overBudget reports whether today's spend reached the cap. A failed read
// counts as over, so LLM work waits rather than overspends.
func (b *Broker) overBudget(ctx context.Context) bool {
	if b.cfg.DailyRetainTokens <= 0 {
		return false
	}
	n, err := b.spentToday(ctx)
	if err != nil {
		log.Printf("memory: reading today's LLM spend: %v", err)
		return true
	}
	return n >= b.cfg.DailyRetainTokens
}

func (b *Broker) noteRecallFailure() {
	now := b.now()
	b.mu.Lock()
	keep := b.failures[:0]
	for _, t := range b.failures {
		if now.Sub(t) < 24*time.Hour {
			keep = append(keep, t)
		}
	}
	keep = append(keep, now)
	b.failures = keep
	b.mu.Unlock()
}

func (b *Broker) recallFailed24h() int {
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, t := range b.failures {
		if now.Sub(t) < 24*time.Hour {
			n++
		}
	}
	return n
}

// Status reports the engine, the LLM key, the queue, today's spend and the
// banks. It never fails for an engine that is down: that is in the answer.
func (b *Broker) Status(ctx context.Context) (Status, error) {
	st := Status{Enabled: true, LLM: b.llm(), Banks: []BankStatus{}, RecallFailed24h: b.recallFailed24h()}
	st.Today.Cap = b.cfg.DailyRetainTokens
	counts, err := b.q.counts(ctx)
	if err != nil {
		return Status{}, err
	}
	st.Queue = counts
	if b.imageDigest != nil {
		st.Engine.ImageDigest = b.imageDigest(ctx)
		st.Engine.DigestOK = st.Engine.ImageDigest != "" && st.Engine.ImageDigest == b.wantDigest
	}
	if !b.healthyNow(ctx) {
		return st, nil
	}
	st.Engine.Healthy = true
	if v, err := b.c.Version(ctx); err == nil {
		st.Engine.Version = v
	}
	if n, err := b.spentToday(ctx); err == nil {
		st.Today.Tokens = n
	}
	banks, err := b.c.Banks(ctx)
	if err != nil {
		return st, nil
	}
	for _, bank := range banks {
		if bs, err := b.c.BankStats(ctx, bank); err == nil {
			st.Banks = append(st.Banks, bs)
		}
	}
	return st, nil
}
