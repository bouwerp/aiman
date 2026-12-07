//go:build acceptance_p9

// Acceptance tests for intel-feed P9 (docs/specs/intel-feed.md §11.3; design rev 8 "UI"). Do not edit: the piece's child must make them pass.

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

const intelHost = "10.0.1.7"

type intelCall struct {
	method string
	params map[string]any
}

// intelFake answers the feed.* reads of one host and records every call.
type intelFake struct {
	mu       sync.Mutex
	calls    []intelCall
	topics   []domain.FeedInsight
	daily    []domain.FeedInsight
	events   []domain.FeedEvent
	intelN   int
	sources  []map[string]any
	accounts []map[string]any
}

func (f *intelFake) count(method string) int {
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

func (f *intelFake) lastParams(method string) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].method == method {
			return f.calls[i].params
		}
	}
	return nil
}

func (f *intelFake) answer(method string, p map[string]any) (any, error) {
	switch method {
	case "feed.status":
		return map[string]any{"type": "feed_status", "enabled": true, "collector": map[string]any{"state": "running", "health": []any{}},
			"high_water": 920, "pending": 0, "batches_today": 3, "settings": map[string]any{}}, nil
	case "feed.search":
		return map[string]any{"type": "feed_search", "events": f.events, "more": false, "next_before_id": 0}, nil
	case "feed.event":
		for _, e := range f.events {
			if id, _ := p["id"].(float64); int64(id) == e.ID {
				return map[string]any{"type": "feed_event", "event": e, "insights": f.topics[:1], "related": []any{}}, nil
			}
		}
		return nil, &usecase.RPCError{Code: server.CodeNotFound, Message: "no such event"}
	case "feed.insights":
		pool := append(append([]domain.FeedInsight{}, f.topics...), f.daily...)
		switch p["kind"] {
		case "daily":
			pool = f.daily
		case "topic":
			pool = f.topics
		}
		var want []string
		if tp, ok := p["topic"].(string); ok && tp != "" {
			want = append(want, tp)
		}
		if tps, ok := p["topics"].([]any); ok {
			for _, x := range tps {
				if s, ok := x.(string); ok {
					want = append(want, s)
				}
			}
		}
		var out []domain.FeedInsight
		for _, in := range pool {
			if len(want) == 0 || containsStr(want, in.Topic) {
				out = append(out, in)
			}
		}
		return map[string]any{"type": "feed_insights", "insights": out}, nil
	case "feed.intel":
		return map[string]any{"type": "feed_intel", "markdown": "# Feed facts\n", "count": f.intelN}, nil
	case "feed.sources":
		return map[string]any{"type": "feed_sources", "subscriptions": f.sources, "accounts": f.accounts}, nil
	}
	return nil, &usecase.RPCError{Code: server.CodeInvalidParams, Message: "unknown method " + method}
}

func containsStr(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func installIntelFake(t *testing.T, f *intelFake) {
	t.Helper()
	prev := feedRPC
	feedRPC = func(_ context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
		var p map[string]any
		b, _ := json.Marshal(params)
		_ = json.Unmarshal(b, &p)
		f.mu.Lock()
		f.calls = append(f.calls, intelCall{method: method, params: p})
		res, err := f.answer(method, p)
		f.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return json.Marshal(res)
	}
	t.Cleanup(func() { feedRPC = prev })
}

func sampleIntel() *intelFake {
	now := time.Now()
	day := now.Add(-time.Hour)
	return &intelFake{
		intelN: 3,
		topics: []domain.FeedInsight{
			{ID: 7, Topic: "issue:PROJ-12", Kind: domain.FeedInsightTopic, Version: 7, Text: "Blocked on the Wave API key; Ann owns it.", EventIDs: []int64{912}, At: now.Add(-2 * time.Hour)},
			{ID: 5, Topic: "repo:acme/api", Kind: domain.FeedInsightTopic, Version: 2, Text: "Two PRs merged today, deploy queued.", EventIDs: []int64{905}, At: now.Add(-3 * time.Hour)},
			{ID: 3, Topic: "issue:PROJ-99", Kind: domain.FeedInsightTopic, Version: 1, Text: "OTHER-TOPIC-TEXT", EventIDs: []int64{800}, At: now.Add(-time.Hour)},
		},
		daily: []domain.FeedInsight{
			{ID: 9, Topic: domain.DailyTopic("realfi", day), Kind: domain.FeedInsightDaily, Group: "realfi", Version: 1, Text: "DAILY-SUMMARY-TEXT realfi had two merges.", EventIDs: []int64{905}, At: day},
		},
		events: []domain.FeedEvent{
			{ID: 912, Source: domain.FeedKindJira, Sub: "jira/wave", Account: "default", ExternalID: "x", At: now.Add(-2 * time.Hour), Kind: "issue.status",
				Title: "EVENT-TITLE PROJ-12 In Progress → Blocked", ThreadKey: "issue:PROJ-12", Class: "direct",
				Entities: []domain.FeedEntity{{Kind: domain.FeedEntityIssue, Value: "PROJ-12"}}},
		},
		sources: []map[string]any{
			{"id": "jira/wave", "kind": "jira", "name": "wave", "account": "default", "enabled": true, "state": "active", "interval": "5m",
				"retention": "60d", "condense": true, "push": true, "events_7d": 84, "health": map[string]any{"calls": 12}},
			{"id": "aws_alarms/dev", "kind": "aws_alarms", "name": "dev", "account": "dev", "enabled": true, "state": "needs_permission",
				"detail": "cloudwatch:DescribeAlarmHistory", "condense": true, "push": true, "events_7d": 0, "health": map[string]any{}},
		},
		accounts: []map[string]any{{"kind": "jira", "name": "default", "subscribed": true}, {"kind": "aws", "name": "dev", "subscribed": true}},
	}
}

// intelModel is the sessions tab on one host, after the startup reads.
func intelModel(t *testing.T, f *intelFake) *Model {
	t.Helper()
	installIntelFake(t, f)
	cfg := &config.Config{Remotes: []config.Remote{{Name: "regent0", Host: intelHost, User: "code"}}}
	s := domain.Session{ID: "s1", Name: "fix-login", IssueKey: "PROJ-12", RepoName: "acme/api", RemoteHost: intelHost, Status: domain.SessionStatusActive}
	m := NewModel(cfg, nil, []domain.Session{s}, &mockSessionRepo{}, nil, nil, nil)
	m.Update(tea.WindowSizeMsg{Width: 160, Height: 50})
	runThroughUpdate(m, m.Init(), 0)
	return m
}

func intelView(m *Model) string { return ansi.Strip(m.View().Content) }

func intelKey(t *testing.T, m *Model, key string) *Model {
	t.Helper()
	next, cmd := m.Update(pressKey(key))
	m = next.(*Model)
	runThroughUpdate(m, cmd, 0)
	return m
}

func TestFeedIntelPanelShowsSessionInsights(t *testing.T) {
	f := sampleIntel()
	m := intelModel(t, f)
	v := intelView(m)
	for _, want := range []string{"Blocked on the Wave API key", "Two PRs merged today"} {
		if !strings.Contains(v, want) {
			t.Errorf("panel lacks %q:\n%s", want, v)
		}
	}
	if strings.Contains(v, "OTHER-TOPIC-TEXT") {
		t.Errorf("panel shows an insight for an entity the session does not name:\n%s", v)
	}
	if strings.Contains(v, "DAILY-SUMMARY-TEXT") {
		t.Errorf("panel shows a daily summary:\n%s", v)
	}
	if i, j := strings.Index(v, "fix-login"), strings.Index(v, "Blocked on the Wave API key"); i < 0 || j < i {
		t.Errorf("panel is not under the session list:\n%s", v)
	}
	if f.count("feed.actions") != 0 || f.count("feed.act") != 0 {
		t.Error("the TUI still calls the removed action methods")
	}
}

func TestFeedIntelMetaLineCount(t *testing.T) {
	m := intelModel(t, sampleIntel())
	if v := intelView(m); !strings.Contains(v, "intel 3") {
		t.Errorf("meta line lacks %q:\n%s", "intel 3", v)
	}
	f := sampleIntel()
	f.intelN = 0
	m = intelModel(t, f)
	if v := intelView(m); strings.Contains(v, "intel 0") {
		t.Errorf("meta line shows intel 0:\n%s", v)
	}
	if p := f.lastParams("feed.intel"); p == nil || p["session"] != "s1" {
		t.Errorf("feed.intel params = %v, want session s1", p)
	}
}

func TestFeedIntelPanelEnterOpensTopic(t *testing.T) {
	f := sampleIntel()
	m := intelModel(t, f)
	m = intelKey(t, m, "ctrl+e")
	m = intelKey(t, m, "enter")
	if m.state != viewStateFeed {
		t.Fatalf("state = %v, want the F page", m.state)
	}
	v := intelView(m)
	for _, want := range []string{"Topics", "PROJ-12", "Blocked on the Wave API key"} {
		if !strings.Contains(v, want) {
			t.Errorf("topic page lacks %q:\n%s", want, v)
		}
	}
}

func TestFeedPageTabsCycle(t *testing.T) {
	f := sampleIntel()
	m := intelModel(t, f)
	m = intelKey(t, m, "F")
	if m.state != viewStateFeed {
		t.Fatalf("F did not open the feed page: state %v", m.state)
	}
	v := intelView(m)
	for _, tab := range []string{"Events", "Topics", "Daily", "Sources"} {
		if !strings.Contains(v, tab) {
			t.Errorf("page lacks the %s tab:\n%s", tab, v)
		}
	}
	if f.count("feed.search") == 0 || !strings.Contains(v, "EVENT-TITLE") {
		t.Fatalf("Events tab did not search or show the event:\n%s", v)
	}

	m = intelKey(t, m, "tab")
	if p := f.lastParams("feed.insights"); p == nil || (p["kind"] != nil && p["kind"] != "topic") {
		t.Errorf("Topics tab read %v, want topic insights", p)
	}
	if v := intelView(m); !strings.Contains(v, "Blocked on the Wave API key") || !strings.Contains(v, "OTHER-TOPIC-TEXT") {
		t.Errorf("Topics tab lacks the current insights:\n%s", v)
	}

	m = intelKey(t, m, "tab")
	if p := f.lastParams("feed.insights"); p == nil || p["kind"] != "daily" {
		t.Errorf("Daily tab read %v, want kind daily", p)
	}
	if v := intelView(m); !strings.Contains(v, "DAILY-SUMMARY-TEXT") {
		t.Errorf("Daily tab lacks the daily summary:\n%s", v)
	}

	m = intelKey(t, m, "tab")
	if f.count("feed.sources") == 0 {
		t.Fatal("Sources tab did not read feed.sources")
	}
	v = intelView(m)
	for _, want := range []string{"jira/wave", "aws_alarms/dev", "cloudwatch:DescribeAlarmHistory"} {
		if !strings.Contains(v, want) {
			t.Errorf("Sources tab lacks %q:\n%s", want, v)
		}
	}
	if !strings.Contains(v, "needs permission") && !strings.Contains(v, "needs_permission") {
		t.Errorf("Sources tab lacks the needs-permission state:\n%s", v)
	}

	searches := f.count("feed.search")
	m = intelKey(t, m, "tab")
	if v := intelView(m); !strings.Contains(v, "EVENT-TITLE") && f.count("feed.search") == searches {
		t.Errorf("tab from Sources did not come back to Events:\n%s", v)
	}
	m = intelKey(t, m, "esc")
	if m.state == viewStateFeed {
		t.Error("esc left the feed page open")
	}
}
