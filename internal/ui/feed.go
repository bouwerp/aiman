package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/server"
	"github.com/bouwerp/aiman/internal/usecase"
)

// feedRPCTimeout bounds every feed call.
const feedRPCTimeout = 30 * time.Second

// feedRPC calls one feed.* method on a remote's agent API. Tests replace it.
var feedRPC = func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
	return usecase.ServeRPC(ctx, dialRemoteSSH(r), method, params)
}

// feedStatus is serve's feed.status answer.
type feedStatus struct {
	Enabled   bool `json:"enabled"`
	Collector struct {
		State  string `json:"state"`
		Error  string `json:"error,omitempty"`
		Health []struct {
			Source   string    `json:"source"`
			LastPoll time.Time `json:"last_poll"`
			Error    string    `json:"error,omitempty"`
		} `json:"health"`
	} `json:"collector"`
	HighWater    int64             `json:"high_water"`
	Pending      int               `json:"pending"`
	LastBatch    *domain.FeedBatch `json:"last_batch,omitempty"`
	BatchesToday int               `json:"batches_today"`
	Settings     json.RawMessage   `json:"settings,omitempty"`
}

// feedHostState is what the TUI knows of one host's feed.
type feedHostState struct {
	read     bool
	inflight bool
	// off is true when serve has no feed (an older serve) or it is disabled.
	off    bool
	status feedStatus
	readAt time.Time
	err    string
}

// feedReadMsg is one read of a host's feed.status.
type feedReadMsg struct {
	host   string
	status feedStatus
	off    bool
	err    error
}

// feedRemote finds the configured remote for host.
func (m *Model) feedRemote(host string) (config.Remote, bool) {
	for _, r := range agentAPIRemotes(m.cfg) {
		if r.Host == host {
			return r, true
		}
	}
	return config.Remote{}, false
}

func (m *Model) feedHost(host string) *feedHostState {
	if m.feed == nil {
		m.feed = map[string]*feedHostState{}
	}
	st := m.feed[host]
	if st == nil {
		st = &feedHostState{}
		m.feed[host] = st
	}
	return st
}

// feedReadCmd reads one host's feed. A background read takes a slot only when
// one is free and returns nil otherwise; a foreground read waits for one.
func (m *Model) feedReadCmd(host string, foreground bool) tea.Cmd {
	r, ok := m.feedRemote(host)
	if !ok {
		return nil
	}
	st := m.feedHost(host)
	if st.inflight && !foreground {
		return nil
	}
	if foreground {
		budget := m.hostBudget
		st.inflight = true
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), feedRPCTimeout)
			defer cancel()
			release, err := budgetAcquire(ctx, budget, host)
			if err != nil {
				return feedReadMsg{host: host, err: err}
			}
			msg := readFeed(ctx, r)
			release(callTimedOut(msg.err))
			return msg
		}
	}
	release, ok := m.budgetTry(host)
	if !ok {
		return nil
	}
	st.inflight = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), feedRPCTimeout)
		defer cancel()
		msg := readFeed(ctx, r)
		release(callTimedOut(msg.err))
		return msg
	}
}

// readFeed calls feed.status.
func readFeed(ctx context.Context, r config.Remote) feedReadMsg {
	out := feedReadMsg{host: r.Host}
	raw, err := feedRPC(ctx, r, "feed.status", map[string]any{})
	if err != nil {
		if feedUnsupported(err) {
			out.off = true
			return out
		}
		out.err = err
		return out
	}
	if err := json.Unmarshal(raw, &out.status); err != nil {
		out.err = fmt.Errorf("feed.status: %w", err)
		return out
	}
	if !out.status.Enabled {
		out.off = true
		return out
	}
	return out
}

// feedUnsupported is an older serve (unknown method) or a feed that is off.
func feedUnsupported(err error) bool {
	var rpcErr *usecase.RPCError
	if errors.As(err, &rpcErr) {
		return rpcErr.Code == server.CodeInvalidParams || rpcErr.Code == server.CodeUnavailable
	}
	return errors.Is(err, usecase.ErrRPCUnsupported)
}

// fetchFeedAll reads every remote's feed once, in the background.
func (m *Model) fetchFeedAll() tea.Cmd {
	var cmds []tea.Cmd
	seen := map[string]bool{}
	for _, r := range agentAPIRemotes(m.cfg) {
		if seen[r.Host] || r.Host == "" {
			continue
		}
		seen[r.Host] = true
		if cmd := m.feedEventFetch(r.Host); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	return tea.Batch(cmds...)
}

// feedEventFetch rereads a host's feed when serve says something changed. A
// read that finds no slot, or one already in flight, is remembered and run
// by drainPending.
func (m *Model) feedEventFetch(host string) tea.Cmd {
	if _, ok := m.feedRemote(host); !ok {
		return nil
	}
	cmd := m.feedReadCmd(host, false)
	if cmd == nil {
		m.markPending("feed.read", host, "")
	}
	return cmd
}

// feedFocusFetch rereads every host with a feed, in the foreground.
func (m *Model) feedFocusFetch() tea.Cmd {
	var cmds []tea.Cmd
	for _, host := range m.feedHosts() {
		cmds = append(cmds, m.feedReadCmd(host, true))
	}
	return tea.Batch(cmds...)
}

// feedHosts are the hosts whose feed is on, sorted.
func (m *Model) feedHosts() []string {
	var hosts []string
	for host, st := range m.feed {
		if st != nil && st.read && !st.off {
			hosts = append(hosts, host)
		}
	}
	sort.Strings(hosts)
	return hosts
}

// applyFeedRead stores a read.
func (m *Model) applyFeedRead(msg feedReadMsg) tea.Cmd {
	st := m.feedHost(msg.host)
	st.inflight = false
	cmds := []tea.Cmd{m.drainPending()}
	if msg.err != nil {
		st.err = msg.err.Error()
		return tea.Batch(cmds...)
	}
	st.err = ""
	st.read, st.readAt, st.off = true, time.Now(), msg.off
	st.status = msg.status
	if p := m.feedPage; p != nil && p.host == msg.host && m.state == viewStateFeed {
		cmds = append(cmds, m.feedPageReadCmd(p))
	}
	return tea.Batch(cmds...)
}

// routeFeedMsg applies feed results on any view.
func (m *Model) routeFeedMsg(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case feedReadMsg:
		return m, m.applyFeedRead(msg)
	case feedPageMsg:
		m.applyFeedPage(msg)
		return m, m.drainPending()
	}
	return m, nil
}

// feedLastBatch is the newest last batch any host reports.
func (m *Model) feedLastBatch() *domain.FeedBatch {
	var last *domain.FeedBatch
	for _, host := range m.feedHosts() {
		b := m.feed[host].status.LastBatch
		if b == nil {
			continue
		}
		if last == nil || feedBatchTime(*b).After(feedBatchTime(*last)) {
			last = b
		}
	}
	return last
}

func feedBatchTime(b domain.FeedBatch) time.Time {
	if !b.EndedAt.IsZero() {
		return b.EndedAt
	}
	return b.StartedAt
}

// feedMaxAge is how long a digest event stays on the Feed page.
const feedMaxAge = 24 * time.Hour

// feedNow is the clock of the page's age cutoff. Tests replace it.
var feedNow = time.Now

func firstLineOf(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}
