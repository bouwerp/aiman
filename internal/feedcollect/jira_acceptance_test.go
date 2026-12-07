//go:build acceptance_p2

// Acceptance tests for intel-feed P2 (docs/specs/intel-feed.md §6.3). Do not edit: the piece's child must make them pass.

package feedcollect_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedcollect"
	"github.com/bouwerp/aiman/internal/feedsources"
	"github.com/bouwerp/aiman/internal/infra/config"
)

var jt0 = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

const jtTimeLayout = "2006-01-02T15:04:05.000-0700"

// jtIssue is one issue the fake JIRA site holds.
type jtIssue struct {
	Key, Summary, Status string
	Created, Updated     time.Time
	AssigneeID, Assignee string // empty is unassigned
}

func (i jtIssue) json() map[string]any {
	var assignee any
	if i.AssigneeID != "" {
		assignee = map[string]any{"accountId": i.AssigneeID, "displayName": i.Assignee}
	}
	return map[string]any{
		"key": i.Key,
		"fields": map[string]any{
			"summary":   i.Summary,
			"status":    map[string]any{"name": i.Status},
			"assignee":  assignee,
			"updated":   i.Updated.Format(jtTimeLayout),
			"created":   i.Created.Format(jtTimeLayout),
			"issuetype": map[string]any{"name": "Task"},
		},
	}
}

// jtReq is one search request as the fake read it.
type jtReq struct {
	JQL        string
	MaxResults int
	Fields     string
	User, Pass string
}

// jtSite is a fake JIRA Cloud site: it answers the search endpoint with
// every issue it holds, in pages of the requested size, and records each
// request. It does not evaluate the JQL.
type jtSite struct {
	mu     sync.Mutex
	issues []jtIssue // ascending Updated
	reqs   []jtReq
	status int // non-zero: answer every request with this status
	srv    *httptest.Server
}

func newJTSite(t *testing.T) *jtSite {
	t.Helper()
	s := &jtSite{}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *jtSite) host() string {
	u, _ := url.Parse(s.srv.URL)
	return u.Host
}

func (s *jtSite) set(issues ...jtIssue) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issues = issues
}

func (s *jtSite) requests() []jtReq {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]jtReq(nil), s.reqs...)
}

func (s *jtSite) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/rest/api/3/search/jql" && r.URL.Path != "/rest/api/3/search" {
		http.NotFound(w, r)
		return
	}
	req := jtReq{}
	req.User, req.Pass, _ = r.BasicAuth()
	q := r.URL.Query()
	start := 0
	req.JQL = q.Get("jql")
	req.MaxResults, _ = strconv.Atoi(q.Get("maxResults"))
	req.Fields = q.Get("fields")
	token := q.Get("nextPageToken")
	if v := q.Get("startAt"); v != "" {
		start, _ = strconv.Atoi(v)
	}
	if r.Method == http.MethodPost {
		var body struct {
			JQL           string          `json:"jql"`
			MaxResults    int             `json:"maxResults"`
			Fields        json.RawMessage `json:"fields"`
			NextPageToken string          `json:"nextPageToken"`
			StartAt       int             `json:"startAt"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		req.JQL, req.MaxResults, token, start = body.JQL, body.MaxResults, body.NextPageToken, body.StartAt
		var list []string
		if json.Unmarshal(body.Fields, &list) == nil {
			req.Fields = strings.Join(list, ",")
		} else {
			_ = json.Unmarshal(body.Fields, &req.Fields)
		}
	}
	if token != "" {
		start, _ = strconv.Atoi(strings.TrimPrefix(token, "at"))
	}
	s.mu.Lock()
	s.reqs = append(s.reqs, req)
	status, issues := s.status, s.issues
	s.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, `{"errorMessages":["refused"]}`)
		return
	}
	size := req.MaxResults
	if size <= 0 {
		size = 50
	}
	if start > len(issues) {
		start = len(issues)
	}
	end := min(start+size, len(issues))
	page := make([]map[string]any, 0, end-start)
	for _, i := range issues[start:end] {
		page = append(page, i.json())
	}
	ans := map[string]any{
		"issues": page, "startAt": start, "maxResults": size, "total": len(issues),
		"isLast": end >= len(issues),
	}
	if end < len(issues) {
		ans["nextPageToken"] = "at" + strconv.Itoa(end)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(ans)
}

func jtSub(name string, scope feedsources.Scope) feedsources.Subscription {
	return feedsources.Subscription{
		ID: "jira/" + name, Kind: domain.FeedKindJira, Name: name, Account: "default",
		Enabled: true, Scope: scope,
	}
}

func jtDeps(t *testing.T, site *jtSite, now *time.Time) feedcollect.Deps {
	t.Helper()
	cfg := &config.Config{}
	cfg.Integrations.Jira = config.JiraConfig{URL: site.srv.URL, Email: "ana@example.com", APIToken: "tok-default"}
	return feedcollect.Deps{
		Home:  t.TempDir(),
		Serve: cfg,
		HTTP:  site.srv.Client(),
		Now:   func() time.Time { return *now },
		Log:   func(string, ...any) {},
	}
}

// jtBuild builds the one source of sub and fails the test when it cannot.
func jtBuild(t *testing.T, sub feedsources.Subscription, d feedcollect.Deps) feedcollect.Source {
	t.Helper()
	srcs, errs := feedcollect.SourcesFromConfig([]feedsources.Subscription{sub}, d)
	if err := errs[sub.ID]; err != nil {
		t.Fatalf("build %s: %v", sub.ID, err)
	}
	if len(srcs) != 1 {
		t.Fatalf("built %d sources for %s, want 1", len(srcs), sub.ID)
	}
	return srcs[0]
}

// jtBuildOrPollErr returns the factory's error for sub, else the error of
// one poll with empty cursors.
func jtBuildOrPollErr(t *testing.T, sub feedsources.Subscription, d feedcollect.Deps) error {
	t.Helper()
	srcs, errs := feedcollect.SourcesFromConfig([]feedsources.Subscription{sub}, d)
	if err := errs[sub.ID]; err != nil {
		return err
	}
	if len(srcs) != 1 {
		t.Fatalf("built %d sources for %s, want 1", len(srcs), sub.ID)
	}
	_, _, err := srcs[0].Poll(context.Background(), map[string]string{})
	return err
}

func jtPoll(t *testing.T, src feedcollect.Source, cursors map[string]string) ([]domain.FeedEvent, map[string]string) {
	t.Helper()
	evs, next, err := src.Poll(context.Background(), cursors)
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	return evs, next
}

func jtHasEntity(ev domain.FeedEvent, kind domain.FeedEntityKind, value string) bool {
	for _, e := range ev.Entities {
		if e.Kind == kind && e.Value == value {
			return true
		}
	}
	return false
}

func TestJiraQuery(t *testing.T) {
	site := newJTSite(t)
	now := jt0
	src := jtBuild(t, jtSub("work", feedsources.Scope{Projects: []string{"PROJ", "OPS"}}), jtDeps(t, site, &now))

	_, next := jtPoll(t, src, map[string]string{})
	reqs := site.requests()
	if len(reqs) == 0 {
		t.Fatal("no search request")
	}
	r := reqs[0]
	if r.User != "ana@example.com" || r.Pass != "tok-default" {
		t.Errorf("basic auth %q/%q, want serve's integrations.jira login", r.User, r.Pass)
	}
	if !regexp.MustCompile(`project in \(PROJ, ?OPS\)`).MatchString(r.JQL) {
		t.Errorf("jql %q lacks project in (PROJ, OPS)", r.JQL)
	}
	if !regexp.MustCompile(`updated >= "\d{4}/\d{2}/\d{2} \d{2}:\d{2}"`).MatchString(r.JQL) {
		t.Errorf("jql %q lacks updated >= \"yyyy/MM/dd HH:mm\"", r.JQL)
	}
	if !strings.HasSuffix(strings.TrimSpace(r.JQL), "ORDER BY updated ASC") {
		t.Errorf("jql %q does not end ORDER BY updated ASC", r.JQL)
	}
	for _, f := range []string{"summary", "status", "assignee", "updated", "created", "issuetype"} {
		if !strings.Contains(r.Fields, f) {
			t.Errorf("fields %q lack %s", r.Fields, f)
		}
	}
	if r.MaxResults != 100 {
		t.Errorf("maxResults %d, want 100", r.MaxResults)
	}

	// The second poll starts one minute before the cursor.
	cursor := time.Date(2026, 12, 7, 11, 31, 0, 0, time.UTC)
	if next == nil {
		next = map[string]string{}
	}
	next["updated"] = cursor.Format(time.RFC3339)
	jtPoll(t, src, next)
	reqs = site.requests()
	last := reqs[len(reqs)-1].JQL
	want := cursor.Add(-time.Minute)
	utc := `updated >= "` + want.UTC().Format("2006/01/02 15:04") + `"`
	local := `updated >= "` + want.Local().Format("2006/01/02 15:04") + `"`
	if !strings.Contains(last, utc) && !strings.Contains(last, local) {
		t.Errorf("jql %q, want %s (cursor minus one minute)", last, utc)
	}
}

func TestJiraQueryJQLScope(t *testing.T) {
	site := newJTSite(t)
	now := jt0
	src := jtBuild(t, jtSub("mine", feedsources.Scope{JQL: "assignee = currentUser()"}), jtDeps(t, site, &now))
	jtPoll(t, src, map[string]string{})
	reqs := site.requests()
	if len(reqs) == 0 {
		t.Fatal("no search request")
	}
	jql := reqs[0].JQL
	if !strings.HasPrefix(jql, "(assignee = currentUser()) AND updated >= ") {
		t.Errorf("jql %q, want (assignee = currentUser()) AND updated >= …", jql)
	}
	if strings.Contains(jql, "project in") {
		t.Errorf("jql %q names projects for a jql scope", jql)
	}
}

func TestJiraKinds(t *testing.T) {
	site := newJTSite(t)
	now := jt0
	src := jtBuild(t, jtSub("work", feedsources.Scope{Projects: []string{"PROJ"}}), jtDeps(t, site, &now))
	created := jt0.Add(-time.Hour)
	issue := jtIssue{Key: "PROJ-12", Summary: "Fix login", Status: "To Do", Created: created, Updated: created}

	steps := []struct {
		name   string
		change func(*jtIssue)
		kind   string
		title  string
		person string // "" skips the check
	}{
		{"created", func(*jtIssue) {}, "issue.created", "PROJ-12 created: Fix login", ""},
		{"status", func(i *jtIssue) { i.Status = "In Progress" }, "issue.status", "PROJ-12 To Do → In Progress", ""},
		{"assignee", func(i *jtIssue) { i.AssigneeID, i.Assignee = "5b10ac8d82e05b22cc7d4ef5", "Ana" }, "issue.assignee", "PROJ-12 assigned to Ana", "jira:5b10ac8d82e05b22cc7d4ef5"},
		{"status wins over assignee", func(i *jtIssue) { i.Status, i.AssigneeID, i.Assignee = "Done", "70121:bob", "Bob" }, "issue.status", "PROJ-12 In Progress → Done", ""},
		{"unassigned", func(i *jtIssue) { i.AssigneeID, i.Assignee = "", "" }, "issue.assignee", "PROJ-12 assigned to nobody", ""},
		{"updated", func(i *jtIssue) { i.Summary = "Fix login flow" }, "issue.updated", "PROJ-12 updated: Fix login flow", ""},
	}
	cursors := map[string]string{}
	for n, st := range steps {
		if n > 0 {
			now = now.Add(5 * time.Minute)
			issue.Updated = now.Add(-time.Minute)
		}
		st.change(&issue)
		site.set(issue)
		evs, next := jtPoll(t, src, cursors)
		cursors = next
		if len(evs) != 1 {
			t.Fatalf("%s: %d events, want 1 (one event per issue per poll)", st.name, len(evs))
		}
		ev := evs[0]
		if ev.Kind != st.kind || ev.Title != st.title {
			t.Errorf("%s: kind %q title %q, want %q %q", st.name, ev.Kind, ev.Title, st.kind, st.title)
		}
		if ev.Source != domain.FeedKindJira || ev.Sub != "jira/work" || ev.Account != "default" {
			t.Errorf("%s: source %q sub %q account %q", st.name, ev.Source, ev.Sub, ev.Account)
		}
		wantExt := fmt.Sprintf("%s/PROJ-12/%d", site.host(), issue.Updated.UnixMilli())
		if ev.ExternalID != wantExt {
			t.Errorf("%s: external id %q, want %q", st.name, ev.ExternalID, wantExt)
		}
		if ev.URL != site.srv.URL+"/browse/PROJ-12" {
			t.Errorf("%s: url %q", st.name, ev.URL)
		}
		if ev.ThreadKey != "issue:PROJ-12" {
			t.Errorf("%s: thread key %q, want issue:PROJ-12", st.name, ev.ThreadKey)
		}
		if !jtHasEntity(ev, domain.FeedEntityIssue, "PROJ-12") {
			t.Errorf("%s: entities %v lack issue PROJ-12", st.name, ev.Entities)
		}
		if st.person != "" && !jtHasEntity(ev, domain.FeedEntityPerson, st.person) {
			t.Errorf("%s: entities %v lack person %s", st.name, ev.Entities, st.person)
		}
		if ev.Class != "direct" || ev.Urgent {
			t.Errorf("%s: class %q urgent %v, want direct and not urgent", st.name, ev.Class, ev.Urgent)
		}
	}
}

func TestJiraCreatedOnlyInsideWindow(t *testing.T) {
	site := newJTSite(t)
	now := jt0
	src := jtBuild(t, jtSub("work", feedsources.Scope{Projects: []string{"PROJ", "OPS"}}), jtDeps(t, site, &now))
	long := "Rework the\nrelease " + strings.Repeat("pipeline ", 40)
	site.set(
		jtIssue{Key: "OPS-3", Summary: "Rotate keys", Status: "To Do", Created: jt0.Add(-40 * 24 * time.Hour), Updated: jt0.Add(-2 * time.Hour)},
		jtIssue{Key: "PROJ-1", Summary: long, Status: "To Do", Created: jt0.Add(-time.Hour), Updated: jt0.Add(-time.Hour)},
	)
	evs, _ := jtPoll(t, src, map[string]string{})
	kinds := map[string]domain.FeedEvent{}
	for _, ev := range evs {
		kinds[strings.Fields(ev.Title)[0]] = ev
	}
	if ev, ok := kinds["OPS-3"]; !ok || ev.Kind != "issue.updated" {
		t.Errorf("OPS-3 (created 40 days ago) = %+v, want issue.updated", ev)
	}
	ev, ok := kinds["PROJ-1"]
	if !ok || ev.Kind != "issue.created" {
		t.Fatalf("PROJ-1 (created an hour ago) = %+v, want issue.created", ev)
	}
	if strings.ContainsAny(ev.Title, "\r\n") || utf8.RuneCountInString(ev.Title) > 200 {
		t.Errorf("title %q is not one line of at most 200 runes", ev.Title)
	}
}

func TestJiraCursors(t *testing.T) {
	site := newJTSite(t)
	now := jt0
	src := jtBuild(t, jtSub("work", feedsources.Scope{Projects: []string{"PROJ"}}), jtDeps(t, site, &now))
	newest := jt0.Add(-10 * time.Minute)
	site.set(
		jtIssue{Key: "PROJ-1", Summary: "a", Status: "To Do", Created: jt0.Add(-time.Hour), Updated: jt0.Add(-30 * time.Minute)},
		jtIssue{Key: "PROJ-2", Summary: "b", Status: "In Review", AssigneeID: "acc-2", Assignee: "Bo", Created: jt0.Add(-time.Hour), Updated: newest},
	)
	old := jt0.Add(-40 * 24 * time.Hour).UnixMilli()
	recent := jt0.Add(-2 * 24 * time.Hour).UnixMilli()
	_, next := jtPoll(t, src, map[string]string{
		"state:OLD-1": fmt.Sprintf("Done|acc-9|%d", old),
		"state:NEW-1": fmt.Sprintf("Done|acc-9|%d", recent),
	})
	got, err := time.Parse(time.RFC3339, next["updated"])
	if err != nil || !got.Equal(newest) {
		t.Errorf("updated cursor %q, want %s", next["updated"], newest.Format(time.RFC3339))
	}
	if v := next["state:PROJ-1"]; !strings.HasPrefix(v, "To Do|") {
		t.Errorf("state:PROJ-1 = %q, want To Do|<no assignee>", v)
	}
	if v := next["state:PROJ-2"]; !strings.HasPrefix(v, "In Review|acc-2") {
		t.Errorf("state:PROJ-2 = %q, want In Review|acc-2", v)
	}
	if _, ok := next["state:OLD-1"]; ok {
		t.Error("state cursor of an issue last seen 40 days ago was kept")
	}
	if _, ok := next["state:NEW-1"]; !ok {
		t.Error("state cursor of an issue seen 2 days ago was dropped")
	}
}

func TestJiraPageCap(t *testing.T) {
	site := newJTSite(t)
	now := jt0
	src := jtBuild(t, jtSub("work", feedsources.Scope{Projects: []string{"PROJ"}}), jtDeps(t, site, &now))
	var issues []jtIssue
	for i := 0; i < 600; i++ {
		at := jt0.Add(-6 * 24 * time.Hour).Add(time.Duration(i) * time.Minute)
		issues = append(issues, jtIssue{Key: fmt.Sprintf("PROJ-%d", i+1), Summary: "s", Status: "To Do", Created: at, Updated: at})
	}
	site.set(issues...)
	evs, next := jtPoll(t, src, map[string]string{})
	if n := len(site.requests()); n > 5 {
		t.Errorf("%d search requests in one poll, want at most 5", n)
	}
	if len(evs) == 0 || len(evs) >= 600 {
		t.Fatalf("%d events, want some but not all of 600 (page cap)", len(evs))
	}
	got, err := time.Parse(time.RFC3339, next["updated"])
	if want := issues[len(evs)-1].Updated; err != nil || !got.Equal(want) {
		t.Errorf("updated cursor %q, want %s so the next poll resumes after the last issue read", next["updated"], want.Format(time.RFC3339))
	}
}

func TestJiraAccounts(t *testing.T) {
	site := newJTSite(t)
	now := jt0
	d := jtDeps(t, site, &now)
	path := feedsources.AccountsPath(d.Home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	accounts := fmt.Sprintf("jira:\n  - name: client\n    url: %s\n    email: bo@client.example\n    token: tok-client\n", site.srv.URL)
	if err := os.WriteFile(path, []byte(accounts), 0o600); err != nil {
		t.Fatal(err)
	}
	sub := jtSub("client", feedsources.Scope{Projects: []string{"CL"}})
	sub.Account = "client"
	src := jtBuild(t, sub, d)
	site.set(jtIssue{Key: "CL-4", Summary: "x", Status: "To Do", Created: jt0.Add(-time.Hour), Updated: jt0.Add(-time.Hour)})
	evs, _ := jtPoll(t, src, map[string]string{})
	reqs := site.requests()
	if len(reqs) == 0 || reqs[0].User != "bo@client.example" || reqs[0].Pass != "tok-client" {
		t.Fatalf("requests %+v, want basic auth from feed-accounts.yaml", reqs)
	}
	if len(evs) != 1 || evs[0].Account != "client" {
		t.Fatalf("events %+v, want one with account client", evs)
	}

	missing := jtSub("nope", feedsources.Scope{Projects: []string{"CL"}})
	missing.Account = "nope"
	if err := jtBuildOrPollErr(t, missing, d); !errors.Is(err, feedcollect.ErrNeedsAuth) {
		t.Errorf("unknown account: %v, want ErrNeedsAuth", err)
	}
	d.Serve = &config.Config{}
	if err := jtBuildOrPollErr(t, jtSub("work", feedsources.Scope{Projects: []string{"PROJ"}}), d); !errors.Is(err, feedcollect.ErrNeedsAuth) {
		t.Errorf("default account with no integrations.jira: %v, want ErrNeedsAuth", err)
	}
}

func TestJiraAuthErrors(t *testing.T) {
	for _, tt := range []struct {
		status int
		want   error
	}{
		{http.StatusUnauthorized, feedcollect.ErrNeedsAuth},
		{http.StatusForbidden, feedcollect.ErrNeedsPermission},
	} {
		site := newJTSite(t)
		site.status = tt.status
		now := jt0
		err := jtBuildOrPollErr(t, jtSub("work", feedsources.Scope{Projects: []string{"PROJ"}}), jtDeps(t, site, &now))
		if !errors.Is(err, tt.want) {
			t.Errorf("HTTP %d: %v, want %v", tt.status, err, tt.want)
		}
	}
}

func TestJiraTester(t *testing.T) {
	site := newJTSite(t)
	now := jt0
	src := jtBuild(t, jtSub("work", feedsources.Scope{Projects: []string{"PROJ"}}), jtDeps(t, site, &now))
	tester, ok := src.(feedcollect.Tester)
	if !ok {
		t.Fatal("the jira source does not implement Tester")
	}
	site.set(jtIssue{Key: "PROJ-1", Summary: "s", Status: "To Do", Created: jt0, Updated: jt0})
	checks, err := tester.Test(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) == 0 {
		t.Fatal("no checks")
	}
	for _, c := range checks {
		if !c.OK {
			t.Errorf("check %+v failed", c)
		}
	}
	reqs := site.requests()
	if len(reqs) != 1 || reqs[0].MaxResults != 1 {
		t.Errorf("requests %+v, want one search with maxResults=1", reqs)
	}
}
