//go:build acceptance_fs4

// Acceptance tests for feed-stats P4 (docs/specs/feed-stats.md §6, §7). Do not edit: the piece's child must make them pass.

package server

import (
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedpush"
	"github.com/bouwerp/aiman/internal/feedsources"
	"github.com/bouwerp/aiman/internal/todo"
)

type fs4Stats struct {
	CostUSD      float64  `json:"cost_usd"`
	Batches      int      `json:"batches"`
	Pushes       int      `json:"pushes"`
	Opened       int      `json:"opened"`
	Referenced   int      `json:"referenced"`
	Ignored      int      `json:"ignored"`
	Pending      int      `json:"pending"`
	Excluded     int      `json:"excluded"`
	ActedRate    *float64 `json:"acted_rate"`
	Quiet        []string `json:"quiet"`
	IntelReads   *int     `json:"intel_reads"`
	CostPerActed *float64 `json:"cost_per_acted"`
}

func fs4Near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// fs4Seed adds two subscriptions, three events, two batches (one older than
// 7 days) and push notes with each outcome.
func fs4Seed(t *testing.T, r *browseRig, now time.Time) {
	t.Helper()
	ctx := context.Background()
	r.seedSubs(t,
		feedsources.Subscription{ID: "jira/wave", Kind: domain.FeedKindJira, Name: "wave", Account: "default", Enabled: true, Scope: feedsources.Scope{Projects: []string{"WAVE"}}},
		feedsources.Subscription{ID: "github/notifications", Kind: domain.FeedKindGitHub, Name: "notifications", Account: "github.com", Enabled: true},
	)
	evs := r.add(t,
		r.ev("jira/wave", "issue.status", "a", now.Add(-2*time.Hour), "issue:WAVE-1"),
		r.ev("jira/wave", "issue.status", "b", now.Add(-2*time.Hour), "issue:WAVE-2"),
		r.ev("github/notifications", "pr.merged", "c", now.Add(-2*time.Hour), "pr:acme/api#4"),
	)
	ids := []int64{evs[0].ID, evs[1].ID, evs[2].ID}
	old, err := r.repo.CutFeedBatch(ctx, domain.FeedBatch{EventIDs: ids[:1], UpToEventID: ids[0], State: "running", StartedAt: now.Add(-10 * 24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	old.State, old.Calls, old.CostUSD = "done", 1, 5
	if err := r.repo.UpdateFeedBatch(ctx, old); err != nil {
		t.Fatal(err)
	}
	b, err := r.repo.CutFeedBatch(ctx, domain.FeedBatch{EventIDs: ids, UpToEventID: ids[2], State: "running", StartedAt: now.Add(-time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	b.State, b.Calls, b.CostUSD = "done", 1, 0.30
	if err := r.repo.UpdateFeedBatch(ctx, b); err != nil {
		t.Fatal(err)
	}

	note := int64(1000)
	push := func(sub, rule, outcome string, at time.Time) {
		note++
		if err := r.repo.AddFeedPushNote(ctx, domain.FeedPushNote{Note: note, SessionID: "s1", PushedAt: at, Events: []int64{ids[0]},
			Subs: []string{sub}, Rules: []string{rule}}); err != nil {
			t.Fatal(err)
		}
		if outcome != "" {
			if err := r.repo.SetFeedPushOutcome(ctx, note, outcome, "", at.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}
		}
	}
	recent := now.Add(-3 * time.Hour)
	for _, o := range []string{"opened", "referenced", "ignored", "ignored", "unknown", "undelivered", ""} {
		push("jira/wave", "issue.status", o, recent)
	}
	push("github/notifications", "pr.merged", "ignored", recent)
	push("jira/wave", "issue.status", "opened", now.Add(-20*24*time.Hour))

	r.srv.appendEvent(ctx, "s1", domain.EventActorAiman, domain.EventKind("feed.intel_read"),
		map[string]any{"file": "/w/s1/.aiman_intel.md", "version": recent.Format(time.RFC3339Nano), "tool": "Read"})
}

func TestFeedStatsSourcesRows(t *testing.T) {
	r := newBrowseRig(t)
	now := time.Now()
	fs4Seed(t, r, now)

	var res struct {
		Subscriptions []struct {
			ID      string   `json:"id"`
			Stats7d fs4Stats `json:"stats_7d"`
		} `json:"subscriptions"`
	}
	rpcOK(t, r.srv, "s1", "feed.sources", map[string]any{}, &res)
	by := map[string]fs4Stats{}
	for _, s := range res.Subscriptions {
		by[s.ID] = s.Stats7d
	}
	j := by["jira/wave"]
	if !fs4Near(j.CostUSD, 0.20) || j.Batches != 1 || j.Pushes != 7 || j.Opened != 1 || j.Referenced != 1 || j.Ignored != 2 ||
		j.Pending != 1 || j.Excluded != 2 || j.ActedRate == nil || !fs4Near(*j.ActedRate, 0.25) {
		t.Errorf("jira/wave stats_7d = %+v", j)
	}
	g := by["github/notifications"]
	if !fs4Near(g.CostUSD, 0.10) || g.Pushes != 1 || g.Ignored != 1 || g.ActedRate == nil || *g.ActedRate != 0 {
		t.Errorf("github/notifications stats_7d = %+v", g)
	}
}

func TestFeedStatsStatusAndRPC(t *testing.T) {
	r := newBrowseRig(t)
	now := time.Now()
	fs4Seed(t, r, now)

	var st struct {
		Stats7d fs4Stats `json:"stats_7d"`
	}
	rpcOK(t, r.srv, "s1", "feed.status", map[string]any{}, &st)
	s := st.Stats7d
	if !fs4Near(s.CostUSD, 0.30) || s.Pushes != 8 || s.Opened != 1 || s.ActedRate == nil || !fs4Near(*s.ActedRate, 0.2) ||
		s.IntelReads == nil || *s.IntelReads != 1 || s.CostPerActed == nil || !fs4Near(*s.CostPerActed, 0.30) {
		t.Errorf("feed.status stats_7d = %+v", s)
	}

	var out struct {
		Type  string   `json:"type"`
		Days  int      `json:"days"`
		Total fs4Stats `json:"total"`
		Subs  []struct {
			ID string `json:"id"`
			fs4Stats
		} `json:"subs"`
	}
	rpcOK(t, r.srv, "s1", "feed.stats", map[string]any{}, &out)
	if out.Type != "feed_stats" || out.Days != 7 || !fs4Near(out.Total.CostUSD, 0.30) || len(out.Subs) != 2 {
		t.Errorf("feed.stats = %+v", out)
	}
	rpcOK(t, r.srv, "s1", "feed.stats", map[string]any{"days": 30}, &out)
	if out.Days != 30 || !fs4Near(out.Total.CostUSD, 5.30) || out.Total.Opened != 2 {
		t.Errorf("feed.stats days 30 = %+v", out.Total)
	}
	for _, bad := range []map[string]any{{"days": 0}, {"days": 91}} {
		if resp := rpc(t, r.srv, "s1", "feed.stats", bad); resp.Error == nil || resp.Error.Code != CodeInvalidParams {
			t.Errorf("feed.stats %v = %+v, want invalid_params", bad, resp.Error)
		}
	}
}

// A rule that sessions never open goes quiet, records feed.push_quiet, shows
// in its row, and comes back when the operator sets push again.
func TestPushQuietServer(t *testing.T) {
	r := newBrowseRig(t)
	ctx := context.Background()
	now := time.Now()
	r.seedSubs(t, feedsources.Subscription{ID: "jira/wave", Kind: domain.FeedKindJira, Name: "wave", Account: "default", Enabled: true, Scope: feedsources.Scope{Projects: []string{"WAVE"}}})
	r.srv.EnableTodos(todo.NewFiles(t.TempDir()), r.repo)
	for i := range 10 {
		n := int64(2000 + i)
		if err := r.repo.AddFeedPushNote(ctx, domain.FeedPushNote{Note: n, SessionID: "s1", PushedAt: now.Add(-time.Duration(i+1) * time.Hour),
			Events: []int64{1}, Subs: []string{"jira/wave"}, Rules: []string{"issue.status"}}); err != nil {
			t.Fatal(err)
		}
		if err := r.repo.SetFeedPushOutcome(ctx, n, "ignored", "", now.Add(-time.Duration(i)*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	p := r.srv.FeedPusher(filepath.Join(t.TempDir(), "push.json"), 0)
	ev := domain.FeedEvent{ID: 912, Sub: "jira/wave", Kind: "issue.status", Title: "WAVE-1 To Do → Blocked",
		Entities: []domain.FeedEntity{{Kind: domain.FeedEntityIssue, Value: "WAVE-1"}}}
	hits := feedpush.Match([]domain.FeedEvent{ev}, []feedpush.Target{{SessionID: "s1", IssueKey: "WAVE-1"}}, func(string) bool { return true })
	if n, err := p.Step(ctx, hits); err != nil || n != 0 {
		t.Fatalf("Step = %d, %v; want nothing sent for a quiet rule", n, err)
	}
	if got := p.Quiet(); !slices.Equal(got, []string{"jira/wave|issue.status"}) {
		t.Fatalf("Quiet() = %v", got)
	}
	quietRows := fs4LedgerRows(t, r, "feed.push_quiet")
	if len(quietRows) != 1 || quietRows[0]["sub"] != "jira/wave" || quietRows[0]["rule"] != "issue.status" || quietRows[0]["pushes"] != float64(10) {
		t.Errorf("feed.push_quiet rows = %v", quietRows)
	}

	var res struct {
		Subscriptions []struct {
			ID      string   `json:"id"`
			Stats7d fs4Stats `json:"stats_7d"`
		} `json:"subscriptions"`
	}
	rpcOK(t, r.srv, "s1", "feed.sources", map[string]any{}, &res)
	if len(res.Subscriptions) != 1 || !slices.Equal(res.Subscriptions[0].Stats7d.Quiet, []string{"issue.status"}) {
		t.Errorf("row quiet = %+v", res.Subscriptions)
	}

	rpcOK(t, r.srv, "", "feed.source_set", map[string]any{"id": "jira/wave", "push": true}, nil)
	if got := p.Quiet(); len(got) != 0 {
		t.Errorf("Quiet() after push set again = %v", got)
	}
}

func fs4LedgerRows(t *testing.T, r *browseRig, kind string) []map[string]any {
	t.Helper()
	rows, err := r.repo.ListSessionEvents(context.Background(), domain.FeedLedger, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, row := range rows {
		if string(row.Kind) != kind {
			continue
		}
		var p map[string]any
		if err := json.Unmarshal(row.Payload, &p); err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
	return out
}
