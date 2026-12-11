package ui

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/server"
	"github.com/bouwerp/aiman/internal/usecase"
)

// Tests for the Feed page and its reads; the action panel and the header
// badge were removed in intel-feed P8.

const feedHost = "10.0.1.5"

type feedCall struct {
	method, host string
	params       map[string]any
}

// feedFake answers feed.* RPCs for one host and records every call.
type feedFake struct {
	mu    sync.Mutex
	calls []feedCall
}

func (f *feedFake) count(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c.method == method {
			n++
		}
	}
	return n
}

func (f *feedFake) answer(method string, _ map[string]any) (any, error) {
	switch method {
	case "feed.status":
		return map[string]any{
			"type": "feed_status", "enabled": true,
			"collector":  map[string]any{"state": "running", "health": []any{}},
			"high_water": 820, "pending": 0,
			"last_batch":    domain.FeedBatch{ID: 37, State: "done", Agent: "claude", EndedAt: time.Date(2026, 11, 26, 10, 4, 0, 0, time.Local)},
			"batches_today": 3, "settings": map[string]any{},
		}, nil
	case "feed.events":
		return map[string]any{"type": "feed_events", "events": []domain.FeedEvent{}}, nil
	}
	return nil, &usecase.RPCError{Code: server.CodeInvalidParams, Message: "unknown method " + method}
}

func installFeedFake(t *testing.T, f *feedFake) {
	t.Helper()
	prev := feedRPC
	feedRPC = func(_ context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
		var p map[string]any
		b, _ := json.Marshal(params)
		_ = json.Unmarshal(b, &p)
		f.mu.Lock()
		f.calls = append(f.calls, feedCall{method: method, host: r.Host, params: p})
		res, err := f.answer(method, p)
		f.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return json.Marshal(res)
	}
	t.Cleanup(func() { feedRPC = prev })
}

// feedModel is the sessions tab on one host, after the startup reads.
func feedModel(t *testing.T, f *feedFake) *Model {
	t.Helper()
	installFeedFake(t, f)
	cfg := &config.Config{Remotes: []config.Remote{{Name: "regent0", Host: feedHost, User: "code"}}}
	s := domain.Session{ID: "s1", Name: "wtb-2628", IssueKey: "WTB-2628", RemoteHost: feedHost, Status: domain.SessionStatusActive}
	m := NewModel(cfg, nil, []domain.Session{s}, &mockSessionRepo{}, nil, nil, nil)
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 50})
	runThroughUpdate(m, m.Init(), 0)
	if f.count("feed.status") == 0 {
		t.Fatal("no feed.status read at start")
	}
	return m
}

func feedView(m *Model) string { return ansi.Strip(m.View().Content) }

// The sessions tab has no feed badge and no feed panel, and the TUI never
// calls the removed action methods.
func TestFeedHasNoBadgeOrActionCalls(t *testing.T) {
	f := &feedFake{}
	m := feedModel(t, f)
	if v := feedView(m); strings.Contains(v, "feed 0") || strings.Contains(v, "high)") {
		t.Fatalf("header still shows a feed badge:\n%s", v)
	}
	for _, method := range []string{"feed.actions", "feed.memory", "feed.act"} {
		if n := f.count(method); n != 0 {
			t.Errorf("%s called %d times", method, n)
		}
	}
}

// A feed hub event rereads the host's status; nothing else polls.
func TestFeedHubEventRefetches(t *testing.T) {
	f := &feedFake{}
	m := feedModel(t, f)
	reads := f.count("feed.status")
	if m.streams == nil {
		m.streams = map[string]*sessionStream{}
	}
	m.streams[feedHost] = &sessionStream{host: feedHost, events: make(chan server.SessionEvent)}

	// Settle: a pass of the program's own commands must not read again.
	runThroughUpdate(m, tea.Batch(tickPane(), tickGit()), 0)
	if f.count("feed.status") != reads {
		t.Fatal("feed.status read without a feed event")
	}

	cmd := m.applySessionEvent(sessionEventMsg{host: feedHost, event: server.SessionEvent{Type: "feed", State: "done"}})
	runThroughUpdate(m, cmd, 0)
	if f.count("feed.status") != reads+1 {
		t.Fatalf("feed.status reads %d, want %d after the event", f.count("feed.status"), reads+1)
	}
}

// The Feed settings page keeps feed.interval within 1m..60m.
func TestFeedSettingsInterval(t *testing.T) {
	var f config.FeedConfig
	for _, v := range []string{"1m", "10m", "60m"} {
		if err := applyFeedSetting(&f, "interval", v); err != nil || f.Interval != v {
			t.Fatalf("interval %q: err %v, stored %q", v, err, f.Interval)
		}
	}
	for _, v := range []string{"90m", "30s", "soon"} {
		if err := applyFeedSetting(&f, "interval", v); err == nil {
			t.Errorf("interval %q accepted", v)
		}
		if f.Interval != "60m" {
			t.Errorf("interval %q changed the stored value to %q", v, f.Interval)
		}
	}
}
