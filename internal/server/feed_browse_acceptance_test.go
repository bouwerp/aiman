//go:build acceptance_p9

// Acceptance tests for intel-feed P9 (docs/specs/intel-feed.md §11.1, §4.4, §10.3, §13). Do not edit: the piece's child must make them pass.

package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feeddb"
	"github.com/bouwerp/aiman/internal/feedsources"
	"github.com/bouwerp/aiman/internal/infra/sqlite"
)

type browseRig struct {
	srv   *Server
	repo  *sqlite.Repository
	w     *feeddb.Writer
	iw    *feeddb.InsightWriter
	store feedsources.Store
	home  string
	seq   int
}

func newBrowseRig(t *testing.T) *browseRig {
	t.Helper()
	home := shortTempDir(t)
	aimanDir := filepath.Join(home, ".aiman")
	if err := os.MkdirAll(aimanDir, 0o700); err != nil {
		t.Fatal(err)
	}
	repo, err := sqlite.NewRepository(filepath.Join(home, "aiman.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = repo.Close() })
	dbPath := feeddb.Path(aimanDir)
	w, err := feeddb.OpenWriter(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	rd, err := feeddb.OpenReader(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rd.Close() })
	iw, err := feeddb.OpenInsightWriter(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = iw.Close() })
	r := &browseRig{
		srv: New(nil, repo, nil, nil, nil, nil, "test"), repo: repo, w: w, iw: iw, home: home,
		store: feedsources.Store{Path: feedsources.Path(home)},
	}
	r.srv.SetFeed(FeedDeps{
		Enabled: true, Store: repo, Events: rd, Sources: r.store, Dir: t.TempDir(),
		Accounts: func(context.Context) ([]FeedAccount, error) {
			return []FeedAccount{
				{Kind: "aiman", Name: "local"},
				{Kind: "github", Name: "github.com"},
				{Kind: "jira", Name: "default", Detail: "acme.atlassian.net"},
				{Kind: "aws", Name: "prod", Detail: "eu-west-1"},
				{Kind: "aws", Name: "lab"},
			}, nil
		},
	})
	for _, id := range []string{"s1", "s2"} {
		s := todoSession(id)
		if err := repo.Save(context.Background(), &s); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// ev builds one event; ents are topics ("issue:PROJ-12").
func (r *browseRig) ev(sub, kind, title string, at time.Time, topics ...string) domain.FeedEvent {
	r.seq++
	var ents []domain.FeedEntity
	for _, tp := range topics {
		e, err := domain.ParseFeedTopic(tp)
		if err != nil {
			panic(err)
		}
		ents = append(ents, e)
	}
	thread := ""
	if len(topics) > 0 {
		thread = topics[0]
	}
	kindOf := domain.FeedSource(strings.SplitN(sub, "/", 2)[0])
	return domain.FeedEvent{
		Source: kindOf, Sub: sub, Account: strings.SplitN(sub, "/", 2)[1], ExternalID: fmt.Sprintf("x-%d", r.seq),
		At: at, Actor: "a", Kind: kind, Title: title, Body: "body " + title, ThreadKey: thread, Class: "direct", Entities: ents,
	}
}

func (r *browseRig) add(t *testing.T, evs ...domain.FeedEvent) []domain.FeedEvent {
	t.Helper()
	out, err := r.w.Append(context.Background(), evs, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != len(evs) {
		t.Fatalf("stored %d of %d events", len(out), len(evs))
	}
	return out
}

func (r *browseRig) seedSubs(t *testing.T, subs ...feedsources.Subscription) {
	t.Helper()
	if err := r.store.Update(func(f *feedsources.File) error {
		f.Subscriptions = append(f.Subscriptions, subs...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func boolp(b bool) *bool { return &b }

type searchHit struct {
	domain.FeedEvent
	Snippet string `json:"snippet"`
}

type searchResult struct {
	Type         string      `json:"type"`
	Events       []searchHit `json:"events"`
	More         bool        `json:"more"`
	NextBeforeID int64       `json:"next_before_id"`
}

func hitIDs(hits []searchHit) []int64 {
	var out []int64
	for _, h := range hits {
		out = append(out, h.ID)
	}
	return out
}

func TestFeedSearchTextAndDocuments(t *testing.T) {
	r := newBrowseRig(t)
	now := time.Now()
	withDoc := r.ev("meet/work", "meeting.transcript", "Sprint sync transcript, 41 min", now.Add(-time.Hour), "meeting:conferenceRecords/abc")
	withDoc.Doc = &domain.FeedDocument{Mime: "text/plain", Text: "Ann: the kubernetes upgrade waits on PROJ-12"}
	evs := r.add(t,
		r.ev("aws_stacks/prod", "stack.UPDATE_ROLLBACK_COMPLETE", "api-prod UPDATE_ROLLBACK_COMPLETE", now.Add(-3*time.Hour), "stack:prod/eu-west-1/api-prod"),
		r.ev("jira/wave", "issue.status", "PROJ-12 In Progress → Blocked", now.Add(-2*time.Hour), "issue:PROJ-12"),
		withDoc,
	)
	var res searchResult
	rpcOK(t, r.srv, "", "feed.search", map[string]any{"q": "rollback"}, &res)
	if res.Type != "feed_search" || !slices.Equal(hitIDs(res.Events), []int64{evs[0].ID}) {
		t.Fatalf("search rollback = %+v", res)
	}
	if !strings.Contains(res.Events[0].Snippet, "[") || !strings.Contains(res.Events[0].Snippet, "]") || len(res.Events[0].Snippet) > 300 {
		t.Errorf("snippet = %q, want matches in [ ] and at most 300 bytes", res.Events[0].Snippet)
	}
	if len(res.Events[0].Entities) != 1 || res.Events[0].Entities[0].Topic() != "stack:prod/eu-west-1/api-prod" {
		t.Errorf("entities = %+v", res.Events[0].Entities)
	}

	rpcOK(t, r.srv, "", "feed.search", map[string]any{"q": "kubernetes"}, &res)
	if !slices.Equal(hitIDs(res.Events), []int64{evs[2].ID}) {
		t.Errorf("a document match = %v, want the transcript event", hitIDs(res.Events))
	}
	// Terms are quoted: FTS operators in the text are not syntax.
	if resp := rpc(t, r.srv, "", "feed.search", map[string]any{"q": `PROJ-12 AND "NEAR(`}); resp.Error != nil {
		t.Errorf("quoted terms refused: %+v", resp.Error)
	}
	rpcOK(t, r.srv, "", "feed.search", map[string]any{"q": "Blo*"}, &res)
	if !slices.Equal(hitIDs(res.Events), []int64{evs[1].ID}) {
		t.Errorf("prefix term = %v, want the Blocked event", hitIDs(res.Events))
	}
}

func TestFeedSearchFiltersAndPages(t *testing.T) {
	r := newBrowseRig(t)
	now := time.Now()
	var in []domain.FeedEvent
	for i := 0; i < 5; i++ {
		in = append(in, r.ev("jira/wave", "issue.status", fmt.Sprintf("PROJ-12 step %d", i), now.Add(time.Duration(i-10)*time.Minute), "issue:PROJ-12"))
	}
	in = append(in,
		r.ev("github/notifications", "pr.merged", "acme/api#42 merged", now.Add(-time.Minute), "pr:acme/api#42", "repo:acme/api"),
		r.ev("aws_alarms/lab", "alarm.ALARM", "api-5xx OK → ALARM", now.Add(-time.Minute), "alarm:lab/eu-west-1/api-5xx"),
	)
	evs := r.add(t, in...)

	var res searchResult
	rpcOK(t, r.srv, "", "feed.search", map[string]any{"kinds": []string{"jira"}, "limit": 2}, &res)
	if !slices.Equal(hitIDs(res.Events), []int64{evs[4].ID, evs[3].ID}) || !res.More || res.NextBeforeID != evs[3].ID {
		t.Fatalf("first page = %v more=%v next=%d", hitIDs(res.Events), res.More, res.NextBeforeID)
	}
	rpcOK(t, r.srv, "", "feed.search", map[string]any{"kinds": []string{"jira"}, "limit": 2, "before_id": res.NextBeforeID}, &res)
	if !slices.Equal(hitIDs(res.Events), []int64{evs[2].ID, evs[1].ID}) {
		t.Fatalf("second page = %v", hitIDs(res.Events))
	}

	rpcOK(t, r.srv, "", "feed.search", map[string]any{"entity": "repo:Acme/API"}, &res)
	if !slices.Equal(hitIDs(res.Events), []int64{evs[5].ID}) {
		t.Errorf("entity filter = %v, want the PR event (value normalised)", hitIDs(res.Events))
	}
	rpcOK(t, r.srv, "", "feed.search", map[string]any{"subs": []string{"aws_alarms/lab"}}, &res)
	if !slices.Equal(hitIDs(res.Events), []int64{evs[6].ID}) {
		t.Errorf("subs filter = %v", hitIDs(res.Events))
	}
	rpcOK(t, r.srv, "", "feed.search", map[string]any{"accounts": []string{"lab"}}, &res)
	if !slices.Equal(hitIDs(res.Events), []int64{evs[6].ID}) {
		t.Errorf("accounts filter = %v", hitIDs(res.Events))
	}
	rpcOK(t, r.srv, "", "feed.search", map[string]any{"since": now.Add(-5 * time.Minute).Format(time.RFC3339)}, &res)
	if !slices.Equal(hitIDs(res.Events), []int64{evs[6].ID, evs[5].ID}) {
		t.Errorf("since filter = %v", hitIDs(res.Events))
	}
	if resp := rpc(t, r.srv, "", "feed.search", map[string]any{"entity": "nonsense:x"}); resp.Error == nil || resp.Error.Code != CodeInvalidParams {
		t.Errorf("bad entity = %+v, want invalid_params", resp.Error)
	}
	// A session may search.
	rpcOK(t, r.srv, "s1", "feed.search", map[string]any{"q": "merged"}, &res)
	if len(res.Events) != 1 {
		t.Errorf("session search = %v", hitIDs(res.Events))
	}
}

func TestFeedSearchFeedOff(t *testing.T) {
	srv := New(nil, testRepo(t), nil, nil, nil, nil, "test")
	for _, m := range []string{"feed.search", "feed.event", "feed.insights", "feed.sources"} {
		if resp := rpc(t, srv, "", m, map[string]any{"id": 1}); resp.Error == nil || resp.Error.Code != CodeUnavailable {
			t.Errorf("%s with the feed off = %+v, want unavailable", m, resp.Error)
		}
	}
}

type eventResult struct {
	Type     string               `json:"type"`
	Event    domain.FeedEvent     `json:"event"`
	Document *feeddb.Document     `json:"document"`
	Insights []domain.FeedInsight `json:"insights"`
	Related  []domain.FeedEvent   `json:"related"`
}

func TestFeedEventDocumentInsightsRelated(t *testing.T) {
	r := newBrowseRig(t)
	ctx := context.Background()
	now := time.Now()
	long := strings.Repeat("abcdefghij", 10000) // 100000 bytes
	main := r.ev("meet/work", "meeting.transcript", "Sprint sync transcript, 41 min", now.Add(-time.Hour), "meeting:conferenceRecords/abc", "issue:PROJ-12")
	main.Doc = &domain.FeedDocument{Mime: "text/plain", Text: long}
	var in []domain.FeedEvent
	for i := 0; i < 12; i++ {
		in = append(in, r.ev("jira/wave", "issue.status", fmt.Sprintf("PROJ-12 change %d", i), now.Add(time.Duration(-120+i)*time.Minute), "issue:PROJ-12"))
	}
	in = append(in, r.ev("jira/wave", "issue.status", "PROJ-99 unrelated", now.Add(-time.Minute), "issue:PROJ-99"), main)
	evs := r.add(t, in...)
	mainID := evs[len(evs)-1].ID
	for _, text := range []string{"PROJ-12 old state", "PROJ-12 blocked on the API key"} {
		if _, err := r.iw.Put(ctx, domain.FeedInsight{Topic: "issue:PROJ-12", Kind: domain.FeedInsightTopic, Text: text, EventIDs: []int64{evs[0].ID}, At: now}); err != nil {
			t.Fatal(err)
		}
	}

	var res eventResult
	rpcOK(t, r.srv, "", "feed.event", map[string]any{"id": mainID}, &res)
	if res.Type != "feed_event" || res.Event.ID != mainID || len(res.Event.Entities) != 2 {
		t.Fatalf("event = %+v", res.Event)
	}
	if res.Document == nil || res.Document.Bytes != len(long) || res.Document.EOF || len(res.Document.Text) != 65536 || res.Document.Offset != 0 {
		t.Fatalf("document = %+v (text %d bytes), want the first 65536 bytes", res.Document, len(res.Document.Text))
	}
	if len(res.Insights) != 1 || res.Insights[0].Topic != "issue:PROJ-12" || res.Insights[0].Version != 2 {
		t.Errorf("insights = %+v, want only v2 of issue:PROJ-12", res.Insights)
	}
	if len(res.Related) == 0 || len(res.Related) > 10 {
		t.Errorf("related = %d events, want 1..10", len(res.Related))
	}
	for _, e := range res.Related {
		if e.ID == mainID || strings.Contains(e.Title, "PROJ-99") {
			t.Errorf("related holds %d %q: not another event sharing an entity", e.ID, e.Title)
		}
	}

	rpcOK(t, r.srv, "", "feed.event", map[string]any{"id": mainID, "doc_offset": 65536}, &res)
	if res.Document == nil || !res.Document.EOF || res.Document.Offset != 65536 || len(res.Document.Text) != len(long)-65536 {
		t.Errorf("second page = %+v", res.Document)
	}

	rpcOK(t, r.srv, "", "feed.event", map[string]any{"id": evs[12].ID}, &res)
	if res.Document != nil {
		t.Errorf("an event without a document carries %+v", res.Document)
	}
	if resp := rpc(t, r.srv, "", "feed.event", map[string]any{"id": 999999}); resp.Error == nil || resp.Error.Code != CodeNotFound {
		t.Errorf("unknown event = %+v, want not_found", resp.Error)
	}
}

type insightsResult struct {
	Type     string               `json:"type"`
	Insights []domain.FeedInsight `json:"insights"`
}

func TestFeedInsightsQueries(t *testing.T) {
	r := newBrowseRig(t)
	ctx := context.Background()
	day := time.Date(2026, 12, 6, 18, 0, 0, 0, time.Local)
	put := func(in domain.FeedInsight) {
		t.Helper()
		in.EventIDs = []int64{1}
		if in.At.IsZero() {
			in.At = day
		}
		if _, err := r.iw.Put(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	put(domain.FeedInsight{Topic: "issue:PROJ-12", Kind: domain.FeedInsightTopic, Group: "realfi", Text: "PROJ-12 in progress"})
	put(domain.FeedInsight{Topic: "issue:PROJ-12", Kind: domain.FeedInsightTopic, Group: "realfi", Text: "PROJ-12 blocked on the wave key", At: day.Add(time.Hour)})
	put(domain.FeedInsight{Topic: "stack:prod/eu-west-1/api", Kind: domain.FeedInsightTopic, Text: "api rolled back"})
	put(domain.FeedInsight{Topic: domain.DailyTopic("realfi", day), Kind: domain.FeedInsightDaily, Group: "realfi", Text: "realfi day summary"})
	put(domain.FeedInsight{Topic: domain.DailyTopic("realfi", day.AddDate(0, 0, -1)), Kind: domain.FeedInsightDaily, Group: "realfi", Text: "the day before", At: day.AddDate(0, 0, -1)})

	var res insightsResult
	rpcOK(t, r.srv, "", "feed.insights", map[string]any{"topic": "issue:PROJ-12"}, &res)
	if res.Type != "feed_insights" || len(res.Insights) != 1 || res.Insights[0].Version != 2 {
		t.Fatalf("newest only = %+v", res.Insights)
	}
	rpcOK(t, r.srv, "", "feed.insights", map[string]any{"topic": "issue:PROJ-12", "versions": true}, &res)
	if len(res.Insights) != 2 || res.Insights[0].Version != 2 || res.Insights[1].Version != 1 {
		t.Fatalf("versions = %+v, want v2 then v1", res.Insights)
	}
	rpcOK(t, r.srv, "", "feed.insights", map[string]any{"kind": "daily", "day": day.Format("2006-01-02")}, &res)
	if len(res.Insights) != 1 || res.Insights[0].Text != "realfi day summary" {
		t.Fatalf("daily for the day = %+v", res.Insights)
	}
	rpcOK(t, r.srv, "", "feed.insights", map[string]any{"q": "rolled"}, &res)
	if len(res.Insights) != 1 || res.Insights[0].Topic != "stack:prod/eu-west-1/api" {
		t.Fatalf("text search = %+v", res.Insights)
	}
	rpcOK(t, r.srv, "", "feed.insights", map[string]any{"kind": "topic", "group": "realfi"}, &res)
	if len(res.Insights) != 1 || res.Insights[0].Topic != "issue:PROJ-12" {
		t.Fatalf("group filter = %+v", res.Insights)
	}
	rpcOK(t, r.srv, "s1", "feed.insights", map[string]any{"kind": "topic"}, &res)
	if len(res.Insights) != 2 {
		t.Fatalf("session read = %+v, want both current topics", res.Insights)
	}
}

type intelResult struct {
	Type     string `json:"type"`
	Markdown string `json:"markdown"`
	Count    int    `json:"count"`
}

func TestFeedInsightsIntelFacts(t *testing.T) {
	r := newBrowseRig(t)
	ctx := context.Background()
	s := todoSession("fix")
	s.IssueKey, s.RepoName = "PROJ-12", "Acme/API"
	if err := r.repo.Save(ctx, &s); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	r.add(t,
		r.ev("jira/wave", "issue.status", "IN-issue PROJ-12 blocked", now.Add(-time.Hour), "issue:PROJ-12"),
		r.ev("jira/wave", "issue.status", "OUT-old PROJ-12 done", now.Add(-15*24*time.Hour), "issue:PROJ-12"),
		r.ev("github/notifications", "pr.merged", "IN-merged acme/api#40", now.Add(-2*time.Hour), "pr:acme/api#40", "repo:acme/api"),
		r.ev("github/notifications", "comment", "OUT-comment on acme/api#40", now.Add(-2*time.Hour), "pr:acme/api#40", "repo:acme/api"),
		r.ev("aws_stacks/prod", "stack.UPDATE_ROLLBACK_COMPLETE", "IN-rollback api", now.Add(-3*time.Hour), "stack:prod/eu-west-1/api", "repo:acme/api"),
		r.ev("aws_stacks/prod", "stack.UPDATE_COMPLETE", "OUT-update api", now.Add(-3*time.Hour), "stack:prod/eu-west-1/api", "repo:acme/api"),
		r.ev("aws_alarms/prod", "alarm.ALARM", "IN-alarm api-5xx", now.Add(-4*time.Hour), "alarm:prod/eu-west-1/api-5xx", "repo:acme/api"),
		r.ev("jira/wave", "issue.status", "OUT-other PROJ-99", now.Add(-time.Hour), "issue:PROJ-99"),
	)
	var res intelResult
	rpcOK(t, r.srv, "", "feed.intel", map[string]any{"session": "fix"}, &res)
	if res.Type != "feed_intel" || res.Count != 4 {
		t.Fatalf("feed.intel count = %d, want 4:\n%s", res.Count, res.Markdown)
	}
	for _, in := range []string{"IN-issue", "IN-merged", "IN-rollback", "IN-alarm"} {
		if !strings.Contains(res.Markdown, in) {
			t.Errorf("markdown lacks %s:\n%s", in, res.Markdown)
		}
	}
	if strings.Contains(res.Markdown, "OUT-") {
		t.Errorf("markdown holds an event outside the rules:\n%s", res.Markdown)
	}
	if !strings.Contains(res.Markdown, "# Feed facts") || strings.Index(res.Markdown, "IN-issue") > strings.Index(res.Markdown, "IN-alarm") {
		t.Errorf("markdown is not the intel file, newest first:\n%s", res.Markdown)
	}
	if resp := rpc(t, r.srv, "s2", "feed.intel", map[string]any{"session": "fix"}); resp.Error == nil || resp.Error.Code != CodeSessionScope {
		t.Errorf("another session's intel = %+v, want session_scope", resp.Error)
	}
	if resp := rpc(t, r.srv, "", "feed.intel", map[string]any{"session": "nosuch"}); resp.Error == nil {
		t.Error("an unknown session was answered")
	}
}

func TestFeedInsightsIntelCapsAt20(t *testing.T) {
	r := newBrowseRig(t)
	s := todoSession("fix")
	s.IssueKey = "PROJ-12"
	if err := r.repo.Save(context.Background(), &s); err != nil {
		t.Fatal(err)
	}
	var in []domain.FeedEvent
	for i := 0; i < 25; i++ {
		in = append(in, r.ev("jira/wave", "issue.status", fmt.Sprintf("PROJ-12 step %02d", i), time.Now().Add(time.Duration(i-30)*time.Minute), "issue:PROJ-12"))
	}
	r.add(t, in...)
	var res intelResult
	rpcOK(t, r.srv, "", "feed.intel", map[string]any{"session": "fix"}, &res)
	if res.Count != 20 || !strings.Contains(res.Markdown, "step 24") || strings.Contains(res.Markdown, "step 04") {
		t.Fatalf("count %d, want the newest 20:\n%s", res.Count, res.Markdown)
	}
}

type sourcesResult struct {
	Type          string           `json:"type"`
	Subscriptions []map[string]any `json:"subscriptions"`
	Accounts      []struct {
		Kind       string `json:"kind"`
		Name       string `json:"name"`
		Subscribed bool   `json:"subscribed"`
		Detail     string `json:"detail"`
	} `json:"accounts"`
}

func (s sourcesResult) sub(id string) map[string]any {
	for _, m := range s.Subscriptions {
		if m["id"] == id {
			return m
		}
	}
	return nil
}

func TestFeedSourcesListsHealthCountsAndAccounts(t *testing.T) {
	r := newBrowseRig(t)
	ctx := context.Background()
	now := time.Now()
	r.seedSubs(t,
		feedsources.Subscription{ID: "aiman/local", Kind: domain.FeedKindAiman, Name: "local", Account: "local", Enabled: true},
		feedsources.Subscription{ID: "jira/wave", Kind: domain.FeedKindJira, Name: "wave", Account: "default", Enabled: true,
			Condense: boolp(false), Scope: feedsources.Scope{Projects: []string{"WAVE"}}},
	)
	r.add(t,
		r.ev("jira/wave", "issue.status", "a", now.Add(-time.Hour), "issue:WAVE-1"),
		r.ev("jira/wave", "issue.status", "b", now.Add(-2*time.Hour), "issue:WAVE-2"),
		r.ev("jira/wave", "issue.status", "c", now.Add(-10*24*time.Hour), "issue:WAVE-3"),
	)
	if err := r.w.SetHealth(ctx, feeddb.Health{Source: "jira/wave", LastPoll: now, LastOK: now, Calls: 12, State: "needs_permission", Detail: "jira:search", Fails: 1}); err != nil {
		t.Fatal(err)
	}
	if err := r.w.StartRequest(ctx, feeddb.Request{ID: "00000000000000aa", Sub: "jira/wave", Op: "test", State: "running", StartedAt: now}); err != nil {
		t.Fatal(err)
	}

	var res sourcesResult
	rpcOK(t, r.srv, "s1", "feed.sources", map[string]any{}, &res)
	if res.Type != "feed_sources" || len(res.Subscriptions) != 2 {
		t.Fatalf("feed.sources = %+v", res)
	}
	j := res.sub("jira/wave")
	if j == nil || j["kind"] != "jira" || j["name"] != "wave" || j["account"] != "default" || j["enabled"] != true {
		t.Fatalf("jira/wave = %v", j)
	}
	if j["state"] != "needs_permission" || j["detail"] != "jira:search" || j["events_7d"] != float64(2) || j["condense"] != false || j["push"] != true {
		t.Errorf("jira/wave state/counts = %v", j)
	}
	if h, _ := j["health"].(map[string]any); h == nil || h["calls"] != float64(12) || h["fails"] != float64(1) {
		t.Errorf("jira/wave health = %v", j["health"])
	}
	if reqs, _ := j["requests"].([]any); len(reqs) != 1 {
		t.Errorf("jira/wave requests = %v, want the running test", j["requests"])
	}
	subscribed := map[string]bool{}
	for _, a := range res.Accounts {
		subscribed[a.Kind+"/"+a.Name] = a.Subscribed
	}
	if !subscribed["jira/default"] || subscribed["aws/prod"] || subscribed["aws/lab"] {
		t.Errorf("accounts = %+v, want jira default subscribed and the AWS profiles not", res.Accounts)
	}
}

func ledgerOps(t *testing.T, r *browseRig) []map[string]any {
	t.Helper()
	rows, err := r.repo.ListSessionEvents(context.Background(), domain.FeedLedger, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, row := range rows {
		if string(row.Kind) != "feed.source_changed" {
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

var requestIDRe = regexp.MustCompile(`^[0-9a-f]{16}$`)

func TestFeedSourcesAddAWSAddsFourWithDefaults(t *testing.T) {
	r := newBrowseRig(t)
	var res struct {
		Type     string   `json:"type"`
		IDs      []string `json:"ids"`
		Requests []any    `json:"requests"`
	}
	rpcOK(t, r.srv, "", "feed.source_add", map[string]any{"kind": "aws", "account": "prod", "scope": map[string]any{"regions": []string{"eu-west-1"}}}, &res)
	want := []string{"aws_alarms/prod", "aws_logs/prod", "aws_stacks/prod", "aws_trail/prod"}
	got := slices.Clone(res.IDs)
	slices.Sort(got)
	if res.Type != "feed_sources_changed" || !slices.Equal(got, want) || len(res.Requests) != 4 {
		t.Fatalf("source_add aws = %+v", res)
	}
	f, err := r.store.Load()
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]feedsources.Subscription{}
	for _, s := range f.Subscriptions {
		byID[s.ID] = s
	}
	for _, id := range want {
		s, ok := byID[id]
		if !ok || s.Account != "prod" || s.Name != "prod" || !slices.Equal(s.Scope.Regions, []string{"eu-west-1"}) {
			t.Errorf("%s = %+v", id, s)
			continue
		}
		if d := feedsources.KindDefaults(s.Kind); s.Enabled != d.Enabled {
			t.Errorf("%s enabled = %v, want the kind default %v", id, s.Enabled, d.Enabled)
		}
	}
	tests := map[string]bool{}
	for _, q := range f.Requests {
		if q.Op == feedsources.RequestTest && requestIDRe.MatchString(q.ID) {
			tests[q.Sub] = true
		}
	}
	for _, id := range want {
		if !tests[id] {
			t.Errorf("no test request queued for %s: %+v", id, f.Requests)
		}
	}
	ops := ledgerOps(t, r)
	if len(ops) != 1 || ops[0]["op"] != "add" || len(ops[0]["ids"].([]any)) != 4 {
		t.Errorf("ledger = %v, want one feed.source_changed {op add, 4 ids}", ops)
	}
}

func TestFeedSourcesAddRefusals(t *testing.T) {
	r := newBrowseRig(t)
	r.seedSubs(t, feedsources.Subscription{ID: "jira/wave", Kind: domain.FeedKindJira, Name: "wave", Account: "default", Enabled: true, Scope: feedsources.Scope{Projects: []string{"WAVE"}}})
	cases := []struct {
		name   string
		caller string
		params map[string]any
		code   string
	}{
		{"session caller", "s1", map[string]any{"kind": "github", "name": "notifications", "account": "github.com"}, CodeNeedsOperator},
		{"unknown account", "", map[string]any{"kind": "aws", "account": "nope", "scope": map[string]any{"regions": []string{"eu-west-1"}}}, CodeInvalidParams},
		{"scope the kind needs", "", map[string]any{"kind": "jira", "name": "bare", "account": "default"}, CodeInvalidParams},
		{"unknown kind", "", map[string]any{"kind": "fax", "name": "x", "account": "local"}, CodeInvalidParams},
		{"exists", "", map[string]any{"kind": "jira", "name": "wave", "account": "default", "scope": map[string]any{"projects": []string{"WAVE"}}}, "feed_source_exists"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resp := rpc(t, r.srv, c.caller, "feed.source_add", c.params)
			if resp.Error == nil || resp.Error.Code != c.code {
				t.Fatalf("error = %+v, want %s", resp.Error, c.code)
			}
		})
	}
	f, _ := r.store.Load()
	if len(f.Subscriptions) != 1 || len(f.Requests) != 0 {
		t.Errorf("refused adds changed the store: %+v", f)
	}
}

func TestFeedSourcesSetAndRemove(t *testing.T) {
	r := newBrowseRig(t)
	r.seedSubs(t, feedsources.Subscription{ID: "aws_alarms/prod", Kind: domain.FeedKindAWSAlarms, Name: "prod", Account: "prod", Enabled: true,
		Scope: feedsources.Scope{Regions: []string{"eu-west-1"}}})
	until := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	var set struct {
		Type         string         `json:"type"`
		Subscription map[string]any `json:"subscription"`
	}
	rpcOK(t, r.srv, "", "feed.source_set", map[string]any{"id": "aws_alarms/prod", "paused_until": until.Format(time.RFC3339), "condense": false, "interval": "10m"}, &set)
	if set.Type != "feed_source" || set.Subscription["id"] != "aws_alarms/prod" {
		t.Fatalf("source_set = %+v", set)
	}
	f, _ := r.store.Load()
	s := f.Subscriptions[0]
	if !s.PausedUntil.Equal(until) || s.CondenseOn() || s.Interval != "10m" || !s.Enabled {
		t.Errorf("stored = %+v", s)
	}
	for _, bad := range []map[string]any{{"id": "aws_alarms/prod", "interval": "90m"}, {"id": "aws_alarms/prod", "scope": map[string]any{"projects": []string{"X"}}}} {
		if resp := rpc(t, r.srv, "", "feed.source_set", bad); resp.Error == nil || resp.Error.Code != CodeInvalidParams {
			t.Errorf("set %v = %+v, want invalid_params", bad, resp.Error)
		}
	}
	if resp := rpc(t, r.srv, "", "feed.source_set", map[string]any{"id": "aws_alarms/nope", "enabled": false}); resp.Error == nil || resp.Error.Code != CodeNotFound {
		t.Errorf("unknown id = %+v, want not_found", resp.Error)
	}
	if resp := rpc(t, r.srv, "s1", "feed.source_set", map[string]any{"id": "aws_alarms/prod", "paused_until": until.Format(time.RFC3339)}); resp.Error == nil || resp.Error.Code != CodeNeedsOperator {
		t.Errorf("session set = %+v, want needs_operator", resp.Error)
	}

	var rm struct {
		Type     string   `json:"type"`
		IDs      []string `json:"ids"`
		Requests []any    `json:"requests"`
	}
	rpcOK(t, r.srv, "", "feed.source_remove", map[string]any{"id": "aws_alarms/prod"}, &rm)
	if rm.Type != "feed_sources_changed" || !slices.Equal(rm.IDs, []string{"aws_alarms/prod"}) || len(rm.Requests) != 1 {
		t.Fatalf("source_remove = %+v", rm)
	}
	f, _ = r.store.Load()
	if len(f.Subscriptions) != 0 || len(f.Requests) != 1 || f.Requests[0].Op != feedsources.RequestPurge || f.Requests[0].Sub != "aws_alarms/prod" || !f.Requests[0].Before.IsZero() {
		t.Errorf("after remove = %+v, want no subscription and a purge of everything", f)
	}
	var opsSeen []string
	for _, p := range ledgerOps(t, r) {
		opsSeen = append(opsSeen, fmt.Sprint(p["op"]))
	}
	if !slices.Equal(opsSeen, []string{"set", "remove"}) {
		t.Errorf("ledger ops = %v, want [set remove]", opsSeen)
	}
}

func TestFeedSourcesRequests(t *testing.T) {
	r := newBrowseRig(t)
	r.seedSubs(t, feedsources.Subscription{ID: "aws_trail/prod", Kind: domain.FeedKindAWSTrail, Name: "prod", Account: "prod",
		Scope: feedsources.Scope{Regions: []string{"eu-west-1"}}})
	type reqResult struct {
		Type    string `json:"type"`
		Request struct {
			ID, Sub, Op, State, Error string
			Result                    json.RawMessage
		} `json:"request"`
	}
	cases := []struct {
		method string
		params map[string]any
		check  func(q feedsources.Request) bool
	}{
		{"feed.source_backfill", map[string]any{"id": "aws_trail/prod", "days": 3}, func(q feedsources.Request) bool { return q.Op == feedsources.RequestBackfill && q.Days == 3 }},
		{"feed.source_dryrun", map[string]any{"id": "aws_trail/prod", "hours": 24}, func(q feedsources.Request) bool { return q.Op == feedsources.RequestDryRun && q.Hours == 24 }},
		{"feed.source_purge", map[string]any{"id": "aws_trail/prod", "before": "2026-12-01T00:00:00Z"}, func(q feedsources.Request) bool {
			return q.Op == feedsources.RequestPurge && q.Before.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
		}},
		{"feed.source_test", map[string]any{"id": "aws_trail/prod"}, func(q feedsources.Request) bool { return q.Op == feedsources.RequestTest }},
	}
	for _, c := range cases {
		var res reqResult
		rpcOK(t, r.srv, "", c.method, c.params, &res)
		if res.Type != "feed_request" || !requestIDRe.MatchString(res.Request.ID) || res.Request.Sub != "aws_trail/prod" {
			t.Fatalf("%s = %+v", c.method, res)
		}
		f, _ := r.store.Load()
		var found bool
		for _, q := range f.Requests {
			if q.ID == res.Request.ID {
				found = c.check(q)
			}
		}
		if !found {
			t.Errorf("%s: store requests %+v lack a matching request %s", c.method, f.Requests, res.Request.ID)
		}
	}
	for _, bad := range []struct {
		method string
		params map[string]any
	}{
		{"feed.source_backfill", map[string]any{"id": "aws_trail/prod", "days": 0}},
		{"feed.source_backfill", map[string]any{"id": "aws_trail/prod", "days": 31}},
		{"feed.source_dryrun", map[string]any{"id": "aws_trail/prod", "hours": 73}},
		{"feed.source_test", map[string]any{"id": "nope/x"}},
	} {
		resp := rpc(t, r.srv, "", bad.method, bad.params)
		if resp.Error == nil || (resp.Error.Code != CodeInvalidParams && resp.Error.Code != CodeNotFound) {
			t.Errorf("%s %v = %+v, want a refusal", bad.method, bad.params, resp.Error)
		}
	}
	for _, m := range []string{"feed.source_test", "feed.source_backfill", "feed.source_purge", "feed.source_dryrun", "feed.source_remove"} {
		if resp := rpc(t, r.srv, "s1", m, map[string]any{"id": "aws_trail/prod", "days": 1, "hours": 1}); resp.Error == nil || resp.Error.Code != CodeNeedsOperator {
			t.Errorf("session %s = %+v, want needs_operator", m, resp.Error)
		}
	}
}

// wait holds the call until the collector finishes the request.
func TestFeedSourcesTestWaits(t *testing.T) {
	r := newBrowseRig(t)
	r.seedSubs(t, feedsources.Subscription{ID: "github/notifications", Kind: domain.FeedKindGitHub, Name: "notifications", Account: "github.com", Enabled: true})
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // the collector
		defer wg.Done()
		done := map[string]bool{}
		for ctx.Err() == nil {
			f, _ := r.store.Load()
			for _, q := range f.Requests {
				if done[q.ID] {
					continue
				}
				done[q.ID] = true
				_ = r.w.StartRequest(ctx, feeddb.Request{ID: q.ID, Sub: q.Sub, Op: string(q.Op), State: "running", StartedAt: time.Now()})
				_ = r.w.FinishRequest(ctx, q.ID, "done", `{"checks":[{"name":"gh:notifications","ok":true}]}`, "")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	defer func() { cancel(); wg.Wait() }()
	var res struct {
		Request struct {
			ID, Sub, Op, State, Error string
			Result                    json.RawMessage
		} `json:"request"`
	}
	rpcOK(t, r.srv, "", "feed.source_test", map[string]any{"id": "github/notifications", "wait": true}, &res)
	if res.Request.State != "done" || !strings.Contains(string(res.Request.Result), "gh:notifications") || res.Request.Op != "test" {
		t.Fatalf("waited request = %+v", res.Request)
	}
}
