package feed

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/agentjob"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/usage"
)

// EventReader is feed.db as serve reads it.
type EventReader interface {
	After(ctx context.Context, afterID int64, limit int) ([]domain.FeedEvent, error)
	ByIDs(ctx context.Context, ids []int64) ([]domain.FeedEvent, error)
	Thread(ctx context.Context, threadKey string, beforeID int64, limit int) ([]domain.FeedEvent, error)
}

// Store is serve's feed tables (the repository's feed methods).
type Store interface {
	CutFeedBatch(ctx context.Context, b domain.FeedBatch) (domain.FeedBatch, error)
	FeedHighWater(ctx context.Context) (int64, error)
	UpdateFeedBatch(ctx context.Context, b domain.FeedBatch) error
	GetFeedBatch(ctx context.Context, id int64) (domain.FeedBatch, error)
	ListFeedBatches(ctx context.Context, limit int) ([]domain.FeedBatch, error)
	RunningFeedBatches(ctx context.Context) ([]domain.FeedBatch, error)
	DailyFeedBatches(ctx context.Context, since time.Time) (int, error)
}

// ManagerOptions are the manager's seams and settings.
type ManagerOptions struct {
	Events EventReader
	Store  Store
	RunJob func(ctx context.Context, j agentjob.Job) (agentjob.JobResult, error)
	Now    func() time.Time
	// Dir is ~/.aiman/feed: the batch directories.
	Dir, Agent, Model   string
	Interval, UrgentGap time.Duration
	// DailyBatches caps the batches cut per day; 0 is no cap.
	DailyBatches int
	// RunTimeout bounds one run; zero is agentjob's default.
	RunTimeout time.Duration
	// Digests stores digest events with negative ids; nil keeps them only for
	// the batch.
	Digests DigestStore
	// Context lists the operator's visible sessions for context.md; nil
	// writes none.
	Context func(ctx context.Context) ([]SessionFacts, error)
	// CondenseOff names the subscriptions whose events never join a batch;
	// nil condenses every subscription. It is read once per batch.
	CondenseOff func() map[string]bool
	// Insights stores the condensed topic and daily texts; nil stores none.
	Insights InsightStore
	// Gate answers false while the host is under pressure; nil is open.
	Gate func() bool
	// Exact returns the values serve masks in every batch file; nil masks
	// none beyond what the collector redacted.
	Exact func() []string
	// OnBatch reports a batch change (hub event).
	OnBatch func(domain.FeedBatch)
	// Prices prices Codex runs; nil is usage.DefaultPrices().
	Prices usage.PriceTable
	// OnInsights reports that a batch stored n > 0 insights (hub event).
	OnInsights func(batch int64, n int)
	Log        func(format string, args ...any)
}

// Batch states the manager writes.
const (
	BatchRunning = domain.FeedBatchState("running")
	BatchDone    = domain.FeedBatchState("done")
	BatchFailed  = domain.FeedBatchState("failed")
)

const (
	maxBatchEvents = 30
	readPage       = 500
	maxAttempts    = 2
	tickEvery      = 15 * time.Second
)

// Manager cuts batches from feed.db, runs one agent call per batch and
// stores its topic insights, daily summaries and batch summary.
type Manager struct {
	o  ManagerOptions
	mu sync.Mutex // one Tick at a time
}

// NewManager checks the seams and fills defaults.
func NewManager(o ManagerOptions) (*Manager, error) {
	if o.Events == nil || o.Store == nil || o.RunJob == nil {
		return nil, errors.New("feed manager: Events, Store and RunJob are required")
	}
	if o.Dir == "" {
		return nil, errors.New("feed manager: Dir is required")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Interval <= 0 {
		o.Interval = 5 * time.Minute
	}
	if o.Log == nil {
		o.Log = func(string, ...any) {}
	}
	return &Manager{o: o}, nil
}

// Recover marks every batch left running by an earlier serve failed, so the
// next Tick retries it.
func (m *Manager) Recover(ctx context.Context) error {
	running, err := m.o.Store.RunningFeedBatches(ctx)
	if err != nil {
		return err
	}
	for _, b := range running {
		b.State, b.Error, b.EndedAt = BatchFailed, "serve restarted during the run", m.o.Now()
		if err := m.o.Store.UpdateFeedBatch(ctx, b); err != nil {
			return err
		}
		m.batchChanged(b)
	}
	return nil
}

// Run recovers, then ticks until ctx ends.
func (m *Manager) Run(ctx context.Context) {
	if err := m.Recover(ctx); err != nil {
		m.o.Log("feed: recover: %v", err)
	}
	t := time.NewTicker(tickEvery)
	defer t.Stop()
	var last string
	for {
		if err := m.Tick(ctx); err != nil && ctx.Err() == nil && err.Error() != last {
			last = err.Error()
			m.o.Log("feed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Tick makes one scheduling decision: nothing while a batch runs; else retry
// the newest batch when it failed once; else cut and run a new batch when the
// interval (or, for an urgent event, the urgent gap) has passed since the
// newest batch ended.
func (m *Manager) Tick(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	running, err := m.o.Store.RunningFeedBatches(ctx)
	if err != nil {
		return err
	}
	if len(running) > 0 {
		return nil
	}
	latest, err := m.o.Store.ListFeedBatches(ctx, 1)
	if err != nil {
		return err
	}
	if m.o.Gate != nil && !m.o.Gate() {
		return nil
	}
	if len(latest) == 1 && latest[0].State == BatchFailed && latest[0].Attempts < maxAttempts {
		return m.retry(ctx, latest[0])
	}
	now := m.o.Now()
	if m.o.DailyBatches > 0 {
		y, mo, d := now.Date()
		n, err := m.o.Store.DailyFeedBatches(ctx, time.Date(y, mo, d, 0, 0, 0, 0, now.Location()))
		if err != nil {
			return err
		}
		if n >= m.o.DailyBatches {
			return nil
		}
	}
	events, err := m.pending(ctx)
	if err != nil || len(events) == 0 {
		return err
	}
	if len(latest) == 1 {
		ended := latest[0].EndedAt
		if ended.IsZero() {
			ended = latest[0].StartedAt
		}
		gap := now.Sub(ended)
		urgent := m.o.UrgentGap > 0 && gap >= m.o.UrgentGap && slices.ContainsFunc(events, func(e domain.FeedEvent) bool { return e.Urgent })
		if gap < m.o.Interval && !urgent {
			return nil
		}
	}
	ids := make([]int64, len(events))
	for i, e := range events {
		ids[i] = e.ID
	}
	b, err := m.o.Store.CutFeedBatch(ctx, domain.FeedBatch{
		EventIDs: ids, UpToEventID: ids[len(ids)-1], State: BatchRunning, Attempts: 1,
		Agent: m.o.Agent, Model: m.o.Model, StartedAt: now,
	})
	if err != nil {
		return err
	}
	m.batchChanged(b)
	return m.process(ctx, b, events)
}

// pending is the oldest maxBatchEvents events above the high-water
// mark that are not the operator's own and whose subscription condenses.
func (m *Manager) pending(ctx context.Context) ([]domain.FeedEvent, error) {
	hw, err := m.o.Store.FeedHighWater(ctx)
	if err != nil {
		return nil, err
	}
	var off map[string]bool
	if m.o.CondenseOff != nil {
		off = m.o.CondenseOff()
	}
	var out []domain.FeedEvent
	for after := hw; len(out) < maxBatchEvents; {
		page, err := m.o.Events.After(ctx, after, readPage)
		if err != nil {
			return nil, err
		}
		for _, e := range page {
			if len(out) == maxBatchEvents {
				break
			}
			if !e.Own && !off[e.Sub] {
				out = append(out, e)
			}
		}
		if len(page) < readPage {
			break
		}
		after = page[len(page)-1].ID
	}
	return out, nil
}

func (m *Manager) retry(ctx context.Context, b domain.FeedBatch) error {
	events, err := m.o.Events.ByIDs(ctx, b.EventIDs)
	if err != nil {
		return err
	}
	slices.SortFunc(events, func(a, b domain.FeedEvent) int { return int(a.ID - b.ID) })
	b.Attempts++
	b.State, b.Error, b.StartedAt, b.EndedAt = BatchRunning, "", m.o.Now(), time.Time{}
	if err := m.o.Store.UpdateFeedBatch(ctx, b); err != nil {
		return err
	}
	m.batchChanged(b)
	return m.process(ctx, b, events)
}

// process runs one batch and stores its outcome.
func (m *Manager) process(ctx context.Context, b domain.FeedBatch, raw []domain.FeedEvent) error {
	in, err := m.input(ctx, b, raw)
	if err == nil {
		var res runResult
		res, err = m.runBatch(ctx, in)
		b = addBatchUsage(b, res.Usage)
		if err == nil {
			b.Agent, b.Model = res.Agent, res.Model
			if n := m.storeInsights(context.WithoutCancel(ctx), b, res.Reply, raw, knownGroups(in.Context)); n > 0 && m.o.OnInsights != nil {
				m.o.OnInsights(b.ID, n)
			}
			b.State, b.Summary = BatchDone, cutBytes(oneLine(res.Reply.Summary), MaxSummaryBytes)
		}
	}
	if err != nil {
		b.State, b.Error = BatchFailed, cutBytes(err.Error(), MaxSummaryBytes)
	}
	b.EndedAt = m.o.Now()
	if uerr := m.o.Store.UpdateFeedBatch(context.WithoutCancel(ctx), b); uerr != nil && err == nil {
		err = uerr
	}
	m.batchChanged(b)
	if err != nil {
		return fmt.Errorf("batch %d attempt %d: %w", b.ID, b.Attempts, err)
	}
	return nil
}

// input builds the batch's files: digests folded and stored, open threads,
// session facts and the current insights of the topics the events name.
func (m *Manager) input(ctx context.Context, b domain.FeedBatch, raw []domain.FeedEvent) (BatchInput, error) {
	threads := map[string][]domain.FeedEvent{}
	folded := FoldDigests(raw)
	for i, e := range folded {
		if e.Kind != DigestKind {
			continue
		}
		if m.o.Digests != nil {
			stored, err := m.o.Digests.SaveFeedDigest(ctx, digestMembers(raw, e.Channel), e)
			if err != nil {
				return BatchInput{}, fmt.Errorf("store a digest: %w", err)
			}
			e = stored
		} else {
			e.ID = -b.ID*1000 - int64(i) - 1
		}
		folded[i] = e
	}
	for _, e := range folded {
		if e.Kind == DigestKind {
			continue
		}
		if _, ok := threads[e.ThreadKey]; ok {
			continue
		}
		earlier, err := m.o.Events.Thread(ctx, e.ThreadKey, firstInThread(raw, e.ThreadKey), maxThreadEvents)
		if err != nil {
			return BatchInput{}, err
		}
		threads[e.ThreadKey] = earlier
	}
	in := BatchInput{Batch: b, Events: folded, Threads: threads, Nonce: newNonce(), Now: m.o.Now()}
	if m.o.Exact != nil {
		in.Exact = append([]string{}, m.o.Exact()...)
	}
	var err error
	if m.o.Context != nil {
		if in.Context, err = m.o.Context(ctx); err != nil {
			m.o.Log("feed: session context: %v", err)
		}
	}
	if in.Insights, err = m.currentInsights(ctx, raw); err != nil {
		return in, fmt.Errorf("read current insights: %w", err)
	}
	return in, nil
}

func firstInThread(events []domain.FeedEvent, key string) int64 {
	for _, e := range events {
		if e.ThreadKey == key {
			return e.ID
		}
	}
	return 0
}

func (m *Manager) batchChanged(b domain.FeedBatch) {
	if m.o.OnBatch != nil {
		m.o.OnBatch(b)
	}
}

// addBatchUsage adds what a run spent to the batch's cost fields.
func addBatchUsage(b domain.FeedBatch, u JobUsage) domain.FeedBatch {
	b.Calls += u.Calls
	b.TokensIn += u.TokensIn
	b.TokensOut += u.TokensOut
	b.TokensCache += u.TokensCache
	b.CostUSD += u.CostUSD
	b.DurationMS += u.Duration.Milliseconds()
	return b
}
