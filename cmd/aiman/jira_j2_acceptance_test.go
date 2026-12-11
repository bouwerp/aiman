//go:build !windows

package main

// Acceptance tests for the jira-cli design (piece J2). Do not edit.
//
// The fake Jira answers on the scoped gateway path /ex/jira/c-1/rest/...;
// the shared helpers (jiraAccHome, jiraAccRun, jiraAccCode, jiraAccNoToken,
// jiraAccStore, jiraAccToken) come from the J1 acceptance tests.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/jira"
)

const (
	j2Site    = "https://example.atlassian.net"
	j2Gateway = "/ex/jira/c-1"
)

type j2Req struct {
	Method string
	Path   string // without the gateway prefix; "!"+path when the prefix was missing
	Query  url.Values
	Body   []byte
}

type j2Handler func(w http.ResponseWriter, r *http.Request, body []byte)

// j2Jira is a fake Jira Cloud behind the API gateway.
type j2Jira struct {
	*httptest.Server
	mu     sync.Mutex
	reqs   []j2Req
	routes map[string]j2Handler // "METHOD /rest/..."
}

// j2Setup makes a temp HOME (cfg is its config.yaml, "" for none), stores a
// scoped auth file for cloud id c-1 and points the gateway at a fake Jira.
func j2Setup(t *testing.T, cfg string) *j2Jira {
	t.Helper()
	home := jiraAccHome(t, cfg)
	t.Setenv("AIMAN_ISSUE", "")
	jiraAccStore(t, home, jira.Auth{
		Kind: jira.KindScoped, Site: j2Site, Email: "dev@example.com",
		CloudID: "c-1", Token: jiraAccToken,
	})
	s := &j2Jira{routes: map[string]j2Handler{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		path := r.URL.Path
		if rest, ok := strings.CutPrefix(path, j2Gateway); ok {
			path = rest
		} else {
			path = "!" + path
		}
		s.mu.Lock()
		s.reqs = append(s.reqs, j2Req{Method: r.Method, Path: path, Query: r.URL.Query(), Body: body})
		h := s.routes[r.Method+" "+path]
		s.mu.Unlock()
		if h == nil {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"errorMessages":["no route ` + r.Method + " " + path + `"]}`))
			return
		}
		h(w, r, body)
	}))
	t.Cleanup(s.Close)
	prev := jira.APIGateway
	jira.APIGateway = s.URL
	t.Cleanup(func() { jira.APIGateway = prev })
	return s
}

func (s *j2Jira) on(method, path string, h j2Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes[method+" "+path] = h
}

// json answers status with body for method path.
func (s *j2Jira) json(method, path string, status int, body string) {
	s.on(method, path, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
}

func (s *j2Jira) requests() []j2Req {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]j2Req(nil), s.reqs...)
}

func (s *j2Jira) count(method, path string) int {
	n := 0
	for _, r := range s.requests() {
		if r.Method == method && r.Path == path {
			n++
		}
	}
	return n
}

// one returns the only request to method path.
func (s *j2Jira) one(t *testing.T, method, path string) j2Req {
	t.Helper()
	var found []j2Req
	for _, r := range s.requests() {
		if r.Method == method && r.Path == path {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s %s sent %d times, want 1; all requests: %v", method, path, len(found), s.describe())
	}
	return found[0]
}

func (s *j2Jira) describe() []string {
	var d []string
	for _, r := range s.requests() {
		d = append(d, r.Method+" "+r.Path)
	}
	return d
}

func (s *j2Jira) none(t *testing.T) {
	t.Helper()
	if reqs := s.requests(); len(reqs) != 0 {
		t.Errorf("requests sent: %v, want none", s.describe())
	}
}

// j2Run runs aiman jira and checks the token is in neither stream.
func j2Run(t *testing.T, stdin string, args ...string) (string, string, error) {
	t.Helper()
	out, errOut, err := jiraAccRun(t, stdin, args...)
	jiraAccNoToken(t, "stdout", out)
	jiraAccNoToken(t, "stderr", errOut)
	return out, errOut, err
}

// j2OK runs a command that must succeed and decodes stdout into v.
func j2OK(t *testing.T, v any, args ...string) {
	t.Helper()
	j2OKIn(t, "", v, args...)
}

func j2OKIn(t *testing.T, stdin string, v any, args ...string) {
	t.Helper()
	out, errOut, err := j2Run(t, stdin, args...)
	if err != nil {
		t.Fatalf("aiman jira %v: %v\nstderr: %s", args, err, errOut)
	}
	if err := json.Unmarshal([]byte(out), v); err != nil {
		t.Fatalf("aiman jira %v: stdout is not one JSON value: %v\n%s", args, err, out)
	}
}

// j2Fails runs a command that must fail with code.
func j2Fails(t *testing.T, code string, args ...string) string {
	t.Helper()
	return j2FailsIn(t, "", code, args...)
}

func j2FailsIn(t *testing.T, stdin, code string, args ...string) string {
	t.Helper()
	out, errOut, err := j2Run(t, stdin, args...)
	if err == nil {
		t.Fatalf("aiman jira %v succeeded, want %s: %s", args, code, out)
	}
	if got := jiraAccCode(t, errOut); got != code {
		t.Fatalf("aiman jira %v: code %q, want %q\nstderr: %s", args, got, code, errOut)
	}
	return errOut
}

func j2Body(t *testing.T, r j2Req) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(r.Body, &m); err != nil {
		t.Fatalf("%s %s body is not a JSON object: %v\n%s", r.Method, r.Path, err, r.Body)
	}
	return m
}

// j2Same compares two JSON values by meaning.
func j2Same(t *testing.T, what string, got any, want any) {
	t.Helper()
	norm := func(v any) any {
		var b []byte
		switch x := v.(type) {
		case json.RawMessage:
			b = x
		case []byte:
			b = x
		case string:
			b = []byte(x)
		default:
			var err error
			if b, err = json.Marshal(v); err != nil {
				t.Fatal(err)
			}
		}
		var out any
		if err := json.Unmarshal(b, &out); err != nil {
			t.Fatalf("%s: not JSON: %v\n%s", what, err, b)
		}
		return out
	}
	g, w := norm(got), norm(want)
	if !reflect.DeepEqual(g, w) {
		gb, _ := json.Marshal(g)
		wb, _ := json.Marshal(w)
		t.Errorf("%s =\n  %s\nwant\n  %s", what, gb, wb)
	}
}

func j2ADF(t *testing.T, md string) json.RawMessage {
	t.Helper()
	doc, err := jira.MarkdownToADF(md)
	if err != nil {
		t.Fatal(err)
	}
	return doc
}

func j2Keys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func j2File(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// Fixtures.

const j2DescADF = `{"type":"doc","version":1,"content":[{"type":"paragraph","content":[
	{"type":"text","text":"Hello "},{"type":"text","text":"world","marks":[{"type":"strong"}]}]}]}`

const j2IssueBody = `{"id":"10001","key":"PROJ-1","self":"x","fields":{
	"summary":"Fix the login",
	"status":{"name":"In Progress"},
	"issuetype":{"name":"Story"},
	"assignee":{"accountId":"557058:dev","displayName":"Dev One"},
	"updated":"2026-12-10T09:00:00.000+0000",
	"description":` + j2DescADF + `,
	"parent":{"key":"PROJ-0","fields":{"summary":"Logins epic"}},
	"subtasks":[{"key":"PROJ-2","fields":{"summary":"Write tests","status":{"name":"To Do"}}}],
	"issuelinks":[
		{"id":"1","type":{"name":"Blocks","inward":"is blocked by","outward":"blocks"},
		 "outwardIssue":{"key":"PROJ-9","fields":{"summary":"Release","status":{"name":"To Do"}}}},
		{"id":"2","type":{"name":"Relates","inward":"relates to","outward":"relates to"},
		 "inwardIssue":{"key":"OPS-3","fields":{"summary":"Deploy","status":{"name":"Done"}}}}]
}}`

const j2RemoteLinks = `[{"id":5,"object":{"url":"https://github.com/o/r/pull/7","title":"PR 7"}}]`

func j2Comment(id, author, text string) string {
	return `{"id":"` + id + `","author":{"accountId":"a-` + id + `","displayName":"` + author + `"},` +
		`"created":"2026-12-0` + id + `T10:00:00.000+0000","updated":"2026-12-0` + id + `T10:00:00.000+0000",` +
		`"body":{"type":"doc","version":1,"content":[{"type":"paragraph","content":[{"type":"text","text":"` + text + `"}]}]}}`
}

// j2Comments serves three comments two at a time, honouring startAt.
func j2Comments(s *j2Jira, key string) {
	all := []string{j2Comment("1", "Ann", "first"), j2Comment("2", "Bob", "second"), j2Comment("3", "Cy", "third")}
	s.on(http.MethodGet, "/rest/api/3/issue/"+key+"/comment", func(w http.ResponseWriter, r *http.Request, _ []byte) {
		start, _ := strconv.Atoi(r.URL.Query().Get("startAt"))
		end := min(start+2, len(all))
		page := []string{}
		if start < len(all) {
			page = all[start:end]
		}
		_, _ = w.Write([]byte(`{"startAt":` + strconv.Itoa(start) + `,"maxResults":2,"total":3,"comments":[` + strings.Join(page, ",") + `]}`))
	})
}

func j2IssueRoutes(s *j2Jira) {
	s.json(http.MethodGet, "/rest/api/3/issue/PROJ-1", 200, j2IssueBody)
	s.json(http.MethodGet, "/rest/api/3/issue/PROJ-1/remotelink", 200, j2RemoteLinks)
	j2Comments(s, "PROJ-1")
}

type j2Link struct {
	Type     string `json:"type"`
	Relation string `json:"relation"`
	Key      string `json:"key"`
	Summary  string `json:"summary"`
	Status   string `json:"status"`
}

type j2Remote struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

type j2CommentOut struct {
	ID      string `json:"id"`
	Author  string `json:"author"`
	Created string `json:"created"`
	Body    string `json:"body"`
}

type j2IssueOut struct {
	Key         string `json:"key"`
	URL         string `json:"url"`
	Summary     string `json:"summary"`
	Status      string `json:"status"`
	Type        string `json:"type"`
	Assignee    string `json:"assignee"`
	Description string `json:"description"`
	Parent      *struct {
		Key     string `json:"key"`
		Summary string `json:"summary"`
	} `json:"parent"`
	Subtasks []struct {
		Key     string `json:"key"`
		Summary string `json:"summary"`
		Status  string `json:"status"`
	} `json:"subtasks"`
	Links       []j2Link        `json:"links"`
	RemoteLinks []j2Remote      `json:"remote_links"`
	Comments    *[]j2CommentOut `json:"comments"`
	Markdown    string          `json:"markdown"`
}

// Reads.

func TestJiraCmdSearch(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPost, "/rest/api/3/search/jql", 200, `{"issues":[{"id":"10001","key":"PROJ-1","fields":{
		"summary":"Fix the login","status":{"name":"In Progress"},"issuetype":{"name":"Story"},
		"assignee":{"accountId":"557058:dev","displayName":"Dev One"},
		"updated":"2026-12-10T09:00:00.000+0000","customfield_10016":5}}],"nextPageToken":"tok-2"}`)
	var res struct {
		Issues []struct {
			Key      string         `json:"key"`
			Summary  string         `json:"summary"`
			Status   string         `json:"status"`
			Type     string         `json:"type"`
			Assignee string         `json:"assignee"`
			Updated  string         `json:"updated"`
			Fields   map[string]any `json:"fields"`
		} `json:"issues"`
		NextPageToken string `json:"next_page_token"`
	}
	j2OK(t, &res, "search", "project = PROJ", "--fields", "customfield_10016", "--limit", "1", "--next", "tok-1")

	body := j2Body(t, s.one(t, http.MethodPost, "/rest/api/3/search/jql"))
	if body["jql"] != "project = PROJ" || body["maxResults"] != float64(1) || body["nextPageToken"] != "tok-1" {
		t.Errorf("search body = %v", body)
	}
	fields, _ := body["fields"].([]any)
	have := map[string]bool{}
	for _, f := range fields {
		have[f.(string)] = true
	}
	for _, f := range []string{"customfield_10016", "summary", "status", "issuetype", "assignee", "updated"} {
		if !have[f] {
			t.Errorf("search fields %v lack %s", fields, f)
		}
	}
	if len(res.Issues) != 1 {
		t.Fatalf("issues = %+v", res.Issues)
	}
	is := res.Issues[0]
	if is.Key != "PROJ-1" || is.Summary != "Fix the login" || is.Status != "In Progress" ||
		is.Type != "Story" || is.Assignee != "Dev One" || is.Updated != "2026-12-10T09:00:00.000+0000" {
		t.Errorf("issue = %+v", is)
	}
	if is.Fields["customfield_10016"] != float64(5) {
		t.Errorf("issue fields = %v, want customfield_10016 5", is.Fields)
	}
	if res.NextPageToken != "tok-2" {
		t.Errorf("next_page_token = %q, want tok-2", res.NextPageToken)
	}
}

func TestJiraCmdSearchWithoutFieldsHasNoFieldsKey(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPost, "/rest/api/3/search/jql", 200, `{"issues":[{"key":"PROJ-1","fields":{"summary":"S"}}]}`)
	var res struct {
		Issues        []map[string]any `json:"issues"`
		NextPageToken *string          `json:"next_page_token"`
	}
	j2OK(t, &res, "search", "project = PROJ")
	if len(res.Issues) != 1 {
		t.Fatalf("issues = %v", res.Issues)
	}
	if _, ok := res.Issues[0]["fields"]; ok {
		t.Errorf("issue %v has fields without --fields", res.Issues[0])
	}
	if res.NextPageToken != nil {
		t.Errorf("next_page_token = %q, want it left out when Jira has no more", *res.NextPageToken)
	}
	body := j2Body(t, s.one(t, http.MethodPost, "/rest/api/3/search/jql"))
	if _, ok := body["nextPageToken"]; ok {
		t.Errorf("first page sent nextPageToken: %v", body)
	}
}

func TestJiraCmdSearchNeedsJQL(t *testing.T) {
	s := j2Setup(t, "")
	j2Fails(t, "jira_params", "search")
	s.none(t)
}

func TestJiraCmdSearchRawPrintsJiraBodies(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPost, "/rest/api/3/search/jql", 200, `{"issues":[{"key":"PROJ-1","fields":{"summary":"S"}}],
		"isLast":true}`)
	out, errOut, err := j2Run(t, "", "search", "project = PROJ", "--raw")
	if err != nil {
		t.Fatalf("search --raw: %v %s", err, errOut)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 1 {
		t.Fatalf("--raw printed %d lines, want one body per line:\n%s", len(lines), out)
	}
	j2Same(t, "raw body", lines[0], `{"issues":[{"key":"PROJ-1","fields":{"summary":"S"}}],"isLast":true}`)
}

func TestJiraCmdIssue(t *testing.T) {
	s := j2Setup(t, "")
	j2IssueRoutes(s)
	var res j2IssueOut
	j2OK(t, &res, "issue", "PROJ-1")

	s.one(t, http.MethodGet, "/rest/api/3/issue/PROJ-1")
	s.one(t, http.MethodGet, "/rest/api/3/issue/PROJ-1/remotelink")
	if n := s.count(http.MethodGet, "/rest/api/3/issue/PROJ-1/comment"); n != 0 {
		t.Errorf("issue without --comments read comments %d times", n)
	}
	if res.Key != "PROJ-1" || res.URL != j2Site+"/browse/PROJ-1" || res.Summary != "Fix the login" ||
		res.Status != "In Progress" || res.Type != "Story" || res.Assignee != "Dev One" {
		t.Errorf("issue = %+v", res)
	}
	if res.Description != "Hello **world**" {
		t.Errorf("description = %q, want the ADF as markdown", res.Description)
	}
	if res.Parent == nil || res.Parent.Key != "PROJ-0" || res.Parent.Summary != "Logins epic" {
		t.Errorf("parent = %+v", res.Parent)
	}
	if len(res.Subtasks) != 1 || res.Subtasks[0].Key != "PROJ-2" || res.Subtasks[0].Summary != "Write tests" || res.Subtasks[0].Status != "To Do" {
		t.Errorf("subtasks = %+v", res.Subtasks)
	}
	wantLinks := []j2Link{
		{Type: "Blocks", Relation: "blocks", Key: "PROJ-9", Summary: "Release", Status: "To Do"},
		{Type: "Relates", Relation: "relates to", Key: "OPS-3", Summary: "Deploy", Status: "Done"},
	}
	if !reflect.DeepEqual(res.Links, wantLinks) {
		t.Errorf("links = %+v, want %+v", res.Links, wantLinks)
	}
	if !reflect.DeepEqual(res.RemoteLinks, []j2Remote{{Title: "PR 7", URL: "https://github.com/o/r/pull/7"}}) {
		t.Errorf("remote_links = %+v", res.RemoteLinks)
	}
	if res.Comments != nil {
		t.Errorf("comments without --comments: %+v", *res.Comments)
	}
	for _, want := range []string{"PROJ-1", "Fix the login", "Hello **world**", "PROJ-0", "PROJ-2", "PROJ-9", "OPS-3", "https://github.com/o/r/pull/7"} {
		if !strings.Contains(res.Markdown, want) {
			t.Errorf("markdown lacks %q:\n%s", want, res.Markdown)
		}
	}
}

func TestJiraCmdIssueWithComments(t *testing.T) {
	s := j2Setup(t, "")
	j2IssueRoutes(s)
	var res j2IssueOut
	j2OK(t, &res, "issue", "PROJ-1", "--comments")
	if res.Comments == nil || len(*res.Comments) != 3 {
		t.Fatalf("comments = %+v, want all three pages' comments", res.Comments)
	}
	for i, want := range []string{"first", "second", "third"} {
		if c := (*res.Comments)[i]; c.Body != want {
			t.Errorf("comment %d = %+v, want body %q (oldest first)", i, c, want)
		}
	}
	if !strings.Contains(res.Markdown, "second") {
		t.Errorf("markdown lacks the comments:\n%s", res.Markdown)
	}
}

func TestJiraCmdIssueDefaultsToAimanIssue(t *testing.T) {
	s := j2Setup(t, "")
	j2IssueRoutes(s)
	t.Setenv("AIMAN_ISSUE", "PROJ-1")
	var res j2IssueOut
	j2OK(t, &res, "issue")
	s.one(t, http.MethodGet, "/rest/api/3/issue/PROJ-1")
	if res.Key != "PROJ-1" {
		t.Errorf("key = %q", res.Key)
	}
}

func TestJiraCmdIssueWithoutKeyOrAimanIssue(t *testing.T) {
	s := j2Setup(t, "")
	msg := j2Fails(t, "jira_params", "issue")
	if !strings.Contains(msg, "AIMAN_ISSUE") {
		t.Errorf("message %q should name AIMAN_ISSUE", msg)
	}
	s.none(t)
}

func TestJiraCmdRefusesKeyThatIsNotAKey(t *testing.T) {
	s := j2Setup(t, "")
	for _, args := range [][]string{
		{"issue", "../myself"},
		{"issue", "PROJ-1/../../myself"},
		{"comments", "PROJ-1?x=1"},
		{"transitions", "PROJ 1"},
		{"links", ""},
	} {
		j2Fails(t, "jira_params", args...)
	}
	s.none(t)
}

func TestJiraCmdIssueRawPrintsJiraBodies(t *testing.T) {
	s := j2Setup(t, "")
	j2IssueRoutes(s)
	out, errOut, err := j2Run(t, "", "issue", "PROJ-1", "--raw")
	if err != nil {
		t.Fatalf("issue --raw: %v %s", err, errOut)
	}
	sawIssue := false
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var v any
		if err := json.Unmarshal([]byte(line), &v); err != nil {
			t.Fatalf("--raw line is not one JSON body: %v\n%s", err, line)
		}
		if m, ok := v.(map[string]any); ok {
			if _, shaped := m["markdown"]; shaped {
				t.Errorf("--raw printed the shaped answer: %s", line)
			}
			if m["key"] == "PROJ-1" && m["fields"] != nil {
				sawIssue = true
			}
		}
	}
	if !sawIssue {
		t.Errorf("--raw did not print Jira's issue body:\n%s", out)
	}
}

func TestJiraCmdIssueAPIErrors(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodGet, "/rest/api/3/issue/PROJ-404", 404, `{"errorMessages":["Issue does not exist or you do not have permission to see it."]}`)
	msg := j2Fails(t, "jira_api", "issue", "PROJ-404")
	if !strings.Contains(msg, "Issue does not exist") {
		t.Errorf("message %q should carry Jira's error", msg)
	}
	s.json(http.MethodGet, "/rest/api/3/issue/PROJ-401", 401, `{}`)
	j2Fails(t, "jira_unauthorized", "issue", "PROJ-401")
}

func TestJiraCmdUnconfigured(t *testing.T) {
	jiraAccHome(t, "")
	j2Fails(t, "jira_unconfigured", "issue", "PROJ-1")
	j2Fails(t, "jira_unconfigured", "mine")
}

func TestJiraCmdMine(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPost, "/rest/api/3/search/jql", 200, `{"issues":[{"key":"PROJ-1","fields":{"summary":"S","status":{"name":"To Do"}}}]}`)
	var res struct {
		Issues []struct {
			Key    string `json:"key"`
			Status string `json:"status"`
		} `json:"issues"`
	}
	j2OK(t, &res, "mine")
	body := j2Body(t, s.one(t, http.MethodPost, "/rest/api/3/search/jql"))
	if body["jql"] != "assignee = currentUser() AND statusCategory != Done ORDER BY updated DESC" {
		t.Errorf("mine jql = %v", body["jql"])
	}
	if len(res.Issues) != 1 || res.Issues[0].Key != "PROJ-1" || res.Issues[0].Status != "To Do" {
		t.Errorf("issues = %+v", res.Issues)
	}
}

func TestJiraCmdComments(t *testing.T) {
	s := j2Setup(t, "")
	j2Comments(s, "PROJ-1")
	var res struct {
		Key      string         `json:"key"`
		Comments []j2CommentOut `json:"comments"`
	}
	j2OK(t, &res, "comments", "PROJ-1")
	reqs := 0
	for _, r := range s.requests() {
		if r.Path != "/rest/api/3/issue/PROJ-1/comment" {
			t.Errorf("unexpected request %s %s", r.Method, r.Path)
			continue
		}
		reqs++
		if r.Query.Get("orderBy") != "created" {
			t.Errorf("comment page query %v, want orderBy=created", r.Query)
		}
	}
	if reqs != 2 {
		t.Errorf("comment pages read = %d, want 2 (startAt paging until total)", reqs)
	}
	if res.Key != "PROJ-1" || len(res.Comments) != 3 {
		t.Fatalf("comments = %+v", res)
	}
	want := j2CommentOut{ID: "1", Author: "Ann", Created: "2026-12-01T10:00:00.000+0000", Body: "first"}
	if res.Comments[0] != want {
		t.Errorf("first comment = %+v, want %+v", res.Comments[0], want)
	}
	if res.Comments[2].Body != "third" {
		t.Errorf("last comment = %+v, want the newest last", res.Comments[2])
	}
}

const j2Transitions = `{"transitions":[
	{"id":"11","name":"Start","to":{"name":"In Progress"}},
	{"id":"21","name":"Done","to":{"name":"Done"}},
	{"id":"31","name":"Close","to":{"name":"Done"}},
	{"id":"41","name":"Reopen","to":{"name":"To Do"}},
	{"id":"51","name":"Back to backlog","to":{"name":"To Do"}}]}`

func TestJiraCmdTransitions(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodGet, "/rest/api/3/issue/PROJ-1/transitions", 200, j2Transitions)
	var res struct {
		Key         string `json:"key"`
		Transitions []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			To   string `json:"to"`
		} `json:"transitions"`
	}
	j2OK(t, &res, "transitions", "PROJ-1")
	if res.Key != "PROJ-1" || len(res.Transitions) != 5 {
		t.Fatalf("transitions = %+v", res)
	}
	if tr := res.Transitions[0]; tr.ID != "11" || tr.Name != "Start" || tr.To != "In Progress" {
		t.Errorf("first transition = %+v", tr)
	}
}

func TestJiraCmdFields(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodGet, "/rest/api/3/field", 200, `[
		{"id":"summary","name":"Summary","custom":false,"schema":{"type":"string"}},
		{"id":"customfield_10016","name":"Story Points","custom":true,"schema":{"type":"number","custom":"x"}}]`)
	type field struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Type   string `json:"type"`
		Custom bool   `json:"custom"`
	}
	var res struct {
		Fields []field `json:"fields"`
	}
	j2OK(t, &res, "fields")
	want := []field{
		{ID: "summary", Name: "Summary", Type: "string"},
		{ID: "customfield_10016", Name: "Story Points", Type: "number", Custom: true},
	}
	if !reflect.DeepEqual(res.Fields, want) {
		t.Errorf("fields = %+v, want %+v", res.Fields, want)
	}
}

func TestJiraCmdFieldsForProject(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodGet, "/rest/api/3/issue/createmeta/PROJ/issuetypes", 200, `{"startAt":0,"maxResults":50,"total":2,
		"issueTypes":[{"id":"10001","name":"Story","subtask":false},{"id":"10002","name":"Sub-task","subtask":true}]}`)
	// Jira's documentation names the field list "fields"; some sites answer
	// "results". Both are read.
	s.json(http.MethodGet, "/rest/api/3/issue/createmeta/PROJ/issuetypes/10001", 200, `{"startAt":0,"maxResults":50,"total":2,
		"fields":[{"fieldId":"summary","name":"Summary","required":true,"schema":{"type":"string"}},
		          {"fieldId":"customfield_10016","name":"Story Points","required":false,"schema":{"type":"number","custom":"x"}}]}`)
	s.json(http.MethodGet, "/rest/api/3/issue/createmeta/PROJ/issuetypes/10002", 200, `{"startAt":0,"maxResults":50,"total":1,
		"results":[{"fieldId":"summary","name":"Summary","required":true,"schema":{"type":"string"}}]}`)
	var res struct {
		Project string `json:"project"`
		Fields  []struct {
			ID     string   `json:"id"`
			Name   string   `json:"name"`
			Type   string   `json:"type"`
			Custom bool     `json:"custom"`
			Types  []string `json:"types"`
		} `json:"fields"`
	}
	j2OK(t, &res, "fields", "--project", "PROJ")
	if s.count(http.MethodGet, "/rest/api/3/field") != 0 {
		t.Errorf("--project read the global field list")
	}
	byID := map[string]int{}
	for i, f := range res.Fields {
		if _, dup := byID[f.ID]; dup {
			t.Errorf("field %s listed twice", f.ID)
		}
		byID[f.ID] = i
	}
	if len(res.Fields) != 2 {
		t.Fatalf("fields = %+v, want summary and customfield_10016 once each", res.Fields)
	}
	sum := res.Fields[byID["summary"]]
	if sum.Custom || sum.Type != "string" || !reflect.DeepEqual(sum.Types, []string{"Story", "Sub-task"}) {
		t.Errorf("summary = %+v", sum)
	}
	sp := res.Fields[byID["customfield_10016"]]
	if !sp.Custom || sp.Name != "Story Points" || !reflect.DeepEqual(sp.Types, []string{"Story"}) {
		t.Errorf("story points = %+v", sp)
	}
}

func TestJiraCmdProjects(t *testing.T) {
	s := j2Setup(t, "")
	s.on(http.MethodGet, "/rest/api/3/project/search", func(w http.ResponseWriter, r *http.Request, _ []byte) {
		if r.URL.Query().Get("startAt") == "" || r.URL.Query().Get("startAt") == "0" {
			_, _ = w.Write([]byte(`{"startAt":0,"maxResults":1,"total":2,"isLast":false,"values":[{"id":"1","key":"PROJ","name":"Project"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"startAt":1,"maxResults":1,"total":2,"isLast":true,"values":[{"id":"2","key":"OPS","name":"Operations"}]}`))
	})
	type project struct {
		ID   string `json:"id"`
		Key  string `json:"key"`
		Name string `json:"name"`
	}
	var res struct {
		Projects []project `json:"projects"`
	}
	j2OK(t, &res, "projects")
	want := []project{{ID: "1", Key: "PROJ", Name: "Project"}, {ID: "2", Key: "OPS", Name: "Operations"}}
	if !reflect.DeepEqual(res.Projects, want) {
		t.Errorf("projects = %+v, want %+v (follow pages until isLast)", res.Projects, want)
	}
}

func TestJiraCmdTypes(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodGet, "/rest/api/3/issue/createmeta/PROJ/issuetypes", 200, `{"startAt":0,"maxResults":50,"total":2,
		"issueTypes":[{"id":"10001","name":"Story","subtask":false},{"id":"10002","name":"Sub-task","subtask":true}]}`)
	type typ struct {
		ID      string `json:"id"`
		Name    string `json:"name"`
		Subtask bool   `json:"subtask"`
	}
	var res struct {
		Project string `json:"project"`
		Types   []typ  `json:"types"`
	}
	j2OK(t, &res, "types", "--project", "PROJ")
	want := []typ{{ID: "10001", Name: "Story"}, {ID: "10002", Name: "Sub-task", Subtask: true}}
	if res.Project != "PROJ" || !reflect.DeepEqual(res.Types, want) {
		t.Errorf("types = %+v", res)
	}
}

func TestJiraCmdTypesNeedsProject(t *testing.T) {
	s := j2Setup(t, "")
	j2Fails(t, "jira_params", "types")
	s.none(t)
}

func TestJiraCmdUser(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodGet, "/rest/api/3/user/search", 200, `[
		{"accountId":"557058:dev","displayName":"Dev One","active":true,"accountType":"atlassian","emailAddress":"dev@example.com"},
		{"accountId":"557058:ops","displayName":"Dev Ops","active":false,"accountType":"atlassian"}]`)
	var res struct {
		Users []map[string]any `json:"users"`
	}
	j2OK(t, &res, "user", "Dev O&ne")
	r := s.one(t, http.MethodGet, "/rest/api/3/user/search")
	if r.Query.Get("query") != "Dev O&ne" {
		t.Errorf("query = %q, want the whole argument, encoded", r.Query.Get("query"))
	}
	if len(res.Users) != 2 {
		t.Fatalf("users = %v", res.Users)
	}
	u0, u1 := res.Users[0], res.Users[1]
	if u0["account_id"] != "557058:dev" || u0["name"] != "Dev One" || u0["active"] != true || u0["email"] != "dev@example.com" {
		t.Errorf("first user = %v", u0)
	}
	if u1["account_id"] != "557058:ops" || u1["active"] != false {
		t.Errorf("second user = %v", u1)
	}
	if e, ok := u1["email"]; ok && e != "" {
		t.Errorf("second user has email %v though Jira hid it", e)
	}
}

func TestJiraCmdLinks(t *testing.T) {
	s := j2Setup(t, "")
	j2IssueRoutes(s)
	var res struct {
		Key         string     `json:"key"`
		Links       []j2Link   `json:"links"`
		RemoteLinks []j2Remote `json:"remote_links"`
	}
	j2OK(t, &res, "links", "PROJ-1")
	if res.Key != "PROJ-1" || len(res.Links) != 2 || res.Links[0].Relation != "blocks" || res.Links[1].Key != "OPS-3" {
		t.Errorf("links = %+v", res)
	}
	if len(res.RemoteLinks) != 1 || res.RemoteLinks[0].URL != "https://github.com/o/r/pull/7" {
		t.Errorf("remote_links = %+v", res.RemoteLinks)
	}
}

// Attachments.

type j2AttachOut struct {
	Key   string `json:"key"`
	Dir   string `json:"dir"`
	Files []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Path string `json:"path"`
		Size int64  `json:"size"`
	} `json:"files"`
	Refused []struct {
		ID     string `json:"id"`
		Name   string `json:"name"`
		Reason string `json:"reason"`
	} `json:"refused"`
}

// j2Attachments serves PROJ-1's attachment list; content URLs point at
// elsewhere, which must never be fetched.
func j2Attachments(t *testing.T, s *j2Jira) *int {
	t.Helper()
	var elsewhereHits int
	var mu sync.Mutex
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		elsewhereHits++
		mu.Unlock()
		_, _ = w.Write([]byte("stolen"))
	}))
	t.Cleanup(elsewhere.Close)
	att := func(id, name string, size int) string {
		b, _ := json.Marshal(map[string]any{
			"id": id, "filename": name, "size": size, "mimeType": "text/plain",
			"content": elsewhere.URL + "/secure/attachment/" + id + "/x",
		})
		return string(b)
	}
	list := []string{
		att("100", "log.txt", 5),
		att("101", "../evil.txt", 4),
		att("102", "sub/dir.txt", 4),
		att("103", "..", 4),
		att("104", "big.bin", 200<<20),
		att("105", "exists.txt", 3),
		att("106", `a\b.txt`, 4),
		att("107", "", 4),
		att("108", "/etc/passwd", 4),
	}
	s.json(http.MethodGet, "/rest/api/3/issue/PROJ-1", 200,
		`{"id":"10001","key":"PROJ-1","fields":{"attachment":[`+strings.Join(list, ",")+`]}}`)
	for id, content := range map[string]string{"100": "hello", "101": "evil", "102": "evil", "103": "evil", "104": "big", "105": "new", "106": "evil", "107": "evil", "108": "evil"} {
		s.on(http.MethodGet, "/rest/api/3/attachment/content/"+id, func(w http.ResponseWriter, _ *http.Request, _ []byte) {
			_, _ = w.Write([]byte(content))
		})
	}
	return &elsewhereHits
}

func j2ContentRequests(s *j2Jira) []string {
	var ids []string
	for _, r := range s.requests() {
		if id, ok := strings.CutPrefix(r.Path, "/rest/api/3/attachment/content/"); ok {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

func TestJiraCmdAttachGet(t *testing.T) {
	s := j2Setup(t, "")
	elsewhere := j2Attachments(t, s)
	base := t.TempDir()
	dir := filepath.Join(base, "out")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "exists.txt"), []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	var res j2AttachOut
	j2OK(t, &res, "attach", "get", "PROJ-1", "--out", dir)

	if got := j2ContentRequests(s); !reflect.DeepEqual(got, []string{"100"}) {
		t.Errorf("downloaded ids = %v, want only 100 (refused ones are never requested)", got)
	}
	if *elsewhere != 0 {
		t.Errorf("the attachment's content URL was fetched %d times; downloads go to /rest/api/3/attachment/content/<id> on the API base", *elsewhere)
	}
	data, err := os.ReadFile(filepath.Join(dir, "log.txt"))
	if err != nil || string(data) != "hello" {
		t.Errorf("log.txt = %q, %v", data, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "log.txt")); err == nil && fi.Mode().Perm() != 0o600 {
		t.Errorf("log.txt mode = %v, want 0600", fi.Mode().Perm())
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "exists.txt")); string(data) != "old" {
		t.Errorf("exists.txt = %q, want it left alone", data)
	}
	entries, _ := os.ReadDir(base)
	if len(entries) != 1 || entries[0].Name() != "out" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("files beside the out dir: %v", names)
	}
	inDir, _ := os.ReadDir(dir)
	var names []string
	for _, e := range inDir {
		names = append(names, e.Name())
	}
	if !reflect.DeepEqual(names, []string{"exists.txt", "log.txt"}) {
		t.Errorf("out dir holds %v, want exists.txt and log.txt", names)
	}
	if len(res.Files) != 1 || res.Files[0].ID != "100" || res.Files[0].Name != "log.txt" ||
		res.Files[0].Path != filepath.Join(dir, "log.txt") || res.Files[0].Size != 5 {
		t.Errorf("files = %+v", res.Files)
	}
	var refused []string
	for _, r := range res.Refused {
		if r.Reason == "" {
			t.Errorf("refused %+v has no reason", r)
		}
		refused = append(refused, r.ID)
	}
	sort.Strings(refused)
	if want := []string{"101", "102", "103", "104", "105", "106", "107", "108"}; !reflect.DeepEqual(refused, want) {
		t.Errorf("refused ids = %v, want %v", refused, want)
	}
	if res.Key != "PROJ-1" {
		t.Errorf("key = %q", res.Key)
	}
}

func TestJiraCmdAttachGetByName(t *testing.T) {
	s := j2Setup(t, "")
	j2Attachments(t, s)
	dir := t.TempDir()
	var res j2AttachOut
	j2OK(t, &res, "attach", "get", "PROJ-1", "--name", "log.txt", "--out", dir)
	if got := j2ContentRequests(s); !reflect.DeepEqual(got, []string{"100"}) {
		t.Errorf("downloaded ids = %v, want only 100", got)
	}
	if len(res.Files) != 1 || len(res.Refused) != 0 {
		t.Errorf("--name result = %+v, want one file and nothing refused", res)
	}
}

func TestJiraCmdAttachGetUnknownNameOrNoOut(t *testing.T) {
	s := j2Setup(t, "")
	j2Attachments(t, s)
	msg := j2Fails(t, "jira_params", "attach", "get", "PROJ-1", "--name", "nope.txt", "--out", t.TempDir())
	if !strings.Contains(msg, "log.txt") {
		t.Errorf("message %q should list the attachment names", msg)
	}
	j2Fails(t, "jira_params", "attach", "get", "PROJ-1")
	if got := j2ContentRequests(s); len(got) != 0 {
		t.Errorf("downloads on a refused call: %v", got)
	}
}

// Writes.

func TestJiraCmdCreate(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPost, "/rest/api/3/issue", 201, `{"id":"10050","key":"PROJ-50","self":"x"}`)
	md := "## Goal\n\nShip **it**.\n\n- one\n- two\n"
	file := j2File(t, "desc.md", md)
	var res struct {
		Key string `json:"key"`
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	j2OK(t, &res, "create", "--project", "PROJ", "--type", "Story", "--summary", "New thing",
		"--file", file, "--parent", "PROJ-0", "--field", "customfield_10016:=5", "--field", "customfield_10020=sprint-x")
	body := j2Body(t, s.one(t, http.MethodPost, "/rest/api/3/issue"))
	if len(s.requests()) != 1 {
		t.Errorf("requests = %v, want only the create", s.describe())
	}
	fields, _ := body["fields"].(map[string]any)
	j2Same(t, "project", fields["project"], `{"key":"PROJ"}`)
	j2Same(t, "issuetype", fields["issuetype"], `{"name":"Story"}`)
	j2Same(t, "parent", fields["parent"], `{"key":"PROJ-0"}`)
	j2Same(t, "description", fields["description"], j2ADF(t, md))
	if fields["summary"] != "New thing" || fields["customfield_10016"] != float64(5) || fields["customfield_10020"] != "sprint-x" {
		t.Errorf("fields = %v", fields)
	}
	if res.Key != "PROJ-50" || res.ID != "10050" || res.URL != j2Site+"/browse/PROJ-50" {
		t.Errorf("create result = %+v", res)
	}
}

func TestJiraCmdCreateTypeIDAndADF(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPost, "/rest/api/3/issue", 201, `{"id":"10051","key":"PROJ-51"}`)
	adf := `{"type":"doc","version":1,"content":[{"type":"table","content":[]}]}`
	file := j2File(t, "desc.json", adf)
	var res map[string]any
	j2OK(t, &res, "create", "--project", "PROJ", "--type", "10002", "--summary", "S", "--adf", file)
	fields, _ := j2Body(t, s.one(t, http.MethodPost, "/rest/api/3/issue"))["fields"].(map[string]any)
	j2Same(t, "issuetype", fields["issuetype"], `{"id":"10002"}`)
	j2Same(t, "description", fields["description"], adf)
	if _, ok := fields["parent"]; ok {
		t.Errorf("parent sent without --parent: %v", fields)
	}
}

func TestJiraCmdCreateWithoutDescription(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPost, "/rest/api/3/issue", 201, `{"id":"10052","key":"PROJ-52"}`)
	var res map[string]any
	j2OK(t, &res, "create", "--project", "PROJ", "--type", "Task", "--summary", "S")
	fields, _ := j2Body(t, s.one(t, http.MethodPost, "/rest/api/3/issue"))["fields"].(map[string]any)
	if got := j2Keys(fields); !reflect.DeepEqual(got, []string{"issuetype", "project", "summary"}) {
		t.Errorf("fields sent = %v", got)
	}
}

func TestJiraCmdCreateRefusesMissingFlags(t *testing.T) {
	s := j2Setup(t, "")
	md := j2File(t, "d.md", "x")
	adf := j2File(t, "d.json", `{"type":"doc","version":1,"content":[]}`)
	for _, args := range [][]string{
		{"create", "--type", "Story", "--summary", "S"},
		{"create", "--project", "PROJ", "--summary", "S"},
		{"create", "--project", "PROJ", "--type", "Story"},
		{"create", "--project", "PROJ", "--type", "Story", "--summary", "S", "--file", md, "--adf", adf},
		{"create", "--project", "PROJ", "--type", "Story", "--summary", "S", "--field", "nofield"},
	} {
		j2Fails(t, "jira_params", args...)
	}
	s.none(t)
}

func TestJiraCmdEditSendsOnlyNamedFields(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPut, "/rest/api/3/issue/PROJ-1", 204, ``)
	var res struct {
		OK     bool     `json:"ok"`
		Key    string   `json:"key"`
		Fields []string `json:"fields"`
	}
	j2OK(t, &res, "edit", "PROJ-1", "--summary", "New title")
	r := s.one(t, http.MethodPut, "/rest/api/3/issue/PROJ-1")
	if len(s.requests()) != 1 {
		t.Errorf("requests = %v, want the PUT alone (no read of the issue)", s.describe())
	}
	j2Same(t, "edit body", r.Body, `{"fields":{"summary":"New title"}}`)
	if !res.OK || res.Key != "PROJ-1" || !reflect.DeepEqual(res.Fields, []string{"summary"}) {
		t.Errorf("edit result = %+v", res)
	}
}

func TestJiraCmdEditDescriptionLabelsAndField(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPut, "/rest/api/3/issue/PROJ-1", 204, ``)
	md := "New *description*\n"
	file := j2File(t, "d.md", md)
	var res map[string]any
	j2OK(t, &res, "edit", "PROJ-1", "--file", file, "--labels", "+backend,-stale", "--field", "customfield_10016:=8")
	if len(s.requests()) != 1 {
		t.Errorf("requests = %v, want the PUT alone", s.describe())
	}
	body := j2Body(t, s.one(t, http.MethodPut, "/rest/api/3/issue/PROJ-1"))
	if got := j2Keys(body); !reflect.DeepEqual(got, []string{"fields", "update"}) {
		t.Errorf("edit body keys = %v", got)
	}
	fields, _ := body["fields"].(map[string]any)
	if got := j2Keys(fields); !reflect.DeepEqual(got, []string{"customfield_10016", "description"}) {
		t.Errorf("fields sent = %v, want only description and customfield_10016", got)
	}
	j2Same(t, "description", fields["description"], j2ADF(t, md))
	if fields["customfield_10016"] != float64(8) {
		t.Errorf("customfield_10016 = %v", fields["customfield_10016"])
	}
	j2Same(t, "update", body["update"], `{"labels":[{"add":"backend"},{"remove":"stale"}]}`)
}

func TestJiraCmdEditADF(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPut, "/rest/api/3/issue/PROJ-1", 204, ``)
	adf := `{"type":"doc","version":1,"content":[{"type":"panel","attrs":{"panelType":"info"},"content":[]}]}`
	var res map[string]any
	j2OK(t, &res, "edit", "PROJ-1", "--adf", j2File(t, "d.json", adf))
	j2Same(t, "edit body", s.one(t, http.MethodPut, "/rest/api/3/issue/PROJ-1").Body, `{"fields":{"description":`+adf+`}}`)
}

func TestJiraCmdEditRefusals(t *testing.T) {
	s := j2Setup(t, "")
	md := j2File(t, "d.md", "x")
	adf := j2File(t, "d.json", `{"type":"doc","version":1,"content":[]}`)
	notDoc := j2File(t, "bad.json", `{"type":"paragraph","content":[]}`)
	notJSON := j2File(t, "bad2.json", `not json`)
	for _, args := range [][]string{
		{"edit", "PROJ-1"},
		{"edit", "PROJ-1", "--file", md, "--adf", adf},
		{"edit", "PROJ-1", "--adf", notDoc},
		{"edit", "PROJ-1", "--adf", notJSON},
		{"edit", "PROJ-1", "--labels", "backend"},
		{"edit", "PROJ-1", "--file", filepath.Join(t.TempDir(), "missing.md")},
		{"edit", "--summary", "S"},
	} {
		j2Fails(t, "jira_params", args...)
	}
	s.none(t)
}

func TestJiraCmdComment(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPost, "/rest/api/3/issue/PROJ-1/comment", 201, `{"id":"900"}`)
	var res struct {
		OK  bool   `json:"ok"`
		Key string `json:"key"`
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	j2OK(t, &res, "comment", "PROJ-1", "--text", "Looks **good**")
	j2Same(t, "comment body", s.one(t, http.MethodPost, "/rest/api/3/issue/PROJ-1/comment").Body,
		`{"body":`+string(j2ADF(t, "Looks **good**"))+`}`)
	if !res.OK || res.Key != "PROJ-1" || res.ID != "900" || res.URL != j2Site+"/browse/PROJ-1?focusedCommentId=900" {
		t.Errorf("comment result = %+v", res)
	}
}

func TestJiraCmdCommentFromFileStdinAndADF(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPost, "/rest/api/3/issue/PROJ-1/comment", 201, `{"id":"901"}`)
	md := "# Note\n\n- a\n- b\n"
	var res map[string]any
	j2OK(t, &res, "comment", "PROJ-1", "--file", j2File(t, "c.md", md))
	j2OKIn(t, "from *stdin*\n", &res, "comment", "PROJ-1", "--file", "-")
	adf := `{"type":"doc","version":1,"content":[{"type":"mediaSingle","content":[]}]}`
	j2OK(t, &res, "comment", "PROJ-1", "--adf", j2File(t, "c.json", adf))
	var bodies []json.RawMessage
	for _, r := range s.requests() {
		bodies = append(bodies, r.Body)
	}
	if len(bodies) != 3 {
		t.Fatalf("requests = %v", s.describe())
	}
	j2Same(t, "--file body", bodies[0], `{"body":`+string(j2ADF(t, md))+`}`)
	j2Same(t, "--file - body", bodies[1], `{"body":`+string(j2ADF(t, "from *stdin*\n"))+`}`)
	j2Same(t, "--adf body", bodies[2], `{"body":`+adf+`}`)
}

func TestJiraCmdCommentNeedsExactlyOneSource(t *testing.T) {
	s := j2Setup(t, "")
	md := j2File(t, "c.md", "x")
	j2Fails(t, "jira_params", "comment", "PROJ-1")
	j2Fails(t, "jira_params", "comment", "PROJ-1", "--text", "a", "--file", md)
	j2Fails(t, "jira_params", "comment", "--text", "a")
	s.none(t)
}

func TestJiraCmdTransitionMatches(t *testing.T) {
	cases := []struct {
		arg, id, name string
	}{
		{"start", "11", "Start"},       // name, any case
		{"in progress", "11", "Start"}, // target status
		{"done", "21", "Done"},         // a name match wins over status matches
		{"31", "31", "Close"},          // id
		{"BACK TO BACKLOG", "51", "Back to backlog"},
	}
	for _, c := range cases {
		t.Run(c.arg, func(t *testing.T) {
			s := j2Setup(t, "")
			s.json(http.MethodGet, "/rest/api/3/issue/PROJ-1/transitions", 200, j2Transitions)
			s.json(http.MethodPost, "/rest/api/3/issue/PROJ-1/transitions", 204, ``)
			var res struct {
				OK         bool   `json:"ok"`
				Key        string `json:"key"`
				Transition struct {
					ID   string `json:"id"`
					Name string `json:"name"`
					To   string `json:"to"`
				} `json:"transition"`
			}
			j2OK(t, &res, "transition", "PROJ-1", c.arg)
			j2Same(t, "transition body", s.one(t, http.MethodPost, "/rest/api/3/issue/PROJ-1/transitions").Body,
				`{"transition":{"id":"`+c.id+`"}}`)
			if !res.OK || res.Key != "PROJ-1" || res.Transition.ID != c.id || res.Transition.Name != c.name {
				t.Errorf("transition result = %+v", res)
			}
		})
	}
}

func TestJiraCmdTransitionAmbiguousOrUnknown(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodGet, "/rest/api/3/issue/PROJ-1/transitions", 200, j2Transitions)
	s.json(http.MethodPost, "/rest/api/3/issue/PROJ-1/transitions", 204, ``)
	msg := j2Fails(t, "jira_params", "transition", "PROJ-1", "to do")
	for _, want := range []string{"Reopen", "Back to backlog"} {
		if !strings.Contains(msg, want) {
			t.Errorf("ambiguous message %q should list %q", msg, want)
		}
	}
	msg = j2Fails(t, "jira_params", "transition", "PROJ-1", "Ship it")
	for _, want := range []string{"Start", "Done", "Close", "Reopen", "Back to backlog", "11"} {
		if !strings.Contains(msg, want) {
			t.Errorf("unknown message %q should list %q", msg, want)
		}
	}
	if n := s.count(http.MethodPost, "/rest/api/3/issue/PROJ-1/transitions"); n != 0 {
		t.Errorf("a refused transition was sent %d times", n)
	}
	j2Fails(t, "jira_params", "transition", "PROJ-1")
}

func TestJiraCmdTransitionWithComment(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodGet, "/rest/api/3/issue/PROJ-1/transitions", 200, j2Transitions)
	s.json(http.MethodPost, "/rest/api/3/issue/PROJ-1/transitions", 204, ``)
	md := "Shipped in **v1.2**\n"
	var res map[string]any
	j2OK(t, &res, "transition", "PROJ-1", "Done", "--comment-file", j2File(t, "c.md", md))
	j2Same(t, "transition body", s.one(t, http.MethodPost, "/rest/api/3/issue/PROJ-1/transitions").Body,
		`{"transition":{"id":"21"},"update":{"comment":[{"add":{"body":`+string(j2ADF(t, md))+`}}]}}`)
}

func TestJiraCmdAssign(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodGet, "/rest/api/3/myself", 200, `{"accountId":"557058:dev","displayName":"Dev One"}`)
	s.json(http.MethodPut, "/rest/api/3/issue/PROJ-1/assignee", 204, ``)
	var res struct {
		OK        bool    `json:"ok"`
		Key       string  `json:"key"`
		AccountID *string `json:"account_id"`
	}
	j2OK(t, &res, "assign", "PROJ-1", "me")
	j2OK(t, &res, "assign", "PROJ-1", "none")
	if !res.OK || res.Key != "PROJ-1" || res.AccountID != nil {
		t.Errorf("assign none result = %+v, want account_id null", res)
	}
	j2OK(t, &res, "assign", "PROJ-1", "712020:other")
	if res.AccountID == nil || *res.AccountID != "712020:other" {
		t.Errorf("assign result = %+v", res)
	}
	var puts []j2Req
	for _, r := range s.requests() {
		if r.Method == http.MethodPut {
			puts = append(puts, r)
		}
	}
	if len(puts) != 3 {
		t.Fatalf("assign PUTs = %v", s.describe())
	}
	j2Same(t, "assign me", puts[0].Body, `{"accountId":"557058:dev"}`)
	j2Same(t, "assign none", puts[1].Body, `{"accountId":null}`)
	j2Same(t, "assign id", puts[2].Body, `{"accountId":"712020:other"}`)
	if n := s.count(http.MethodGet, "/rest/api/3/myself"); n != 1 {
		t.Errorf("myself read %d times, want once (for me only)", n)
	}
	j2Fails(t, "jira_params", "assign", "PROJ-1")
}

func TestJiraCmdLink(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPost, "/rest/api/3/issueLink", 201, ``)
	var res struct {
		OK   bool   `json:"ok"`
		Key  string `json:"key"`
		To   string `json:"to"`
		Type string `json:"type"`
	}
	j2OK(t, &res, "link", "PROJ-1", "--to", "PROJ-9", "--type", "Blocks")
	body := j2Body(t, s.one(t, http.MethodPost, "/rest/api/3/issueLink"))
	j2Same(t, "link type", body["type"], `{"name":"Blocks"}`)
	in, _ := body["inwardIssue"].(map[string]any)
	out, _ := body["outwardIssue"].(map[string]any)
	keys := []any{in["key"], out["key"]}
	pair := [2]any{keys[0], keys[1]}
	if pair != [2]any{"PROJ-1", "PROJ-9"} && pair != [2]any{"PROJ-9", "PROJ-1"} {
		t.Errorf("link issues = inward %v, outward %v; want PROJ-1 and PROJ-9", in, out)
	}
	if !res.OK || res.Key != "PROJ-1" || res.To != "PROJ-9" || res.Type != "Blocks" {
		t.Errorf("link result = %+v", res)
	}
	j2Fails(t, "jira_params", "link", "PROJ-1", "--type", "Blocks")
	j2Fails(t, "jira_params", "link", "PROJ-1", "--to", "PROJ-9")
	j2Fails(t, "jira_params", "link", "PROJ-1", "--to", "../x", "--type", "Blocks")
	if n := len(s.requests()); n != 1 {
		t.Errorf("requests = %v, want the one link", s.describe())
	}
}

func TestJiraCmdWorklog(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPost, "/rest/api/3/issue/PROJ-1/worklog", 201, `{"id":"7000","timeSpent":"1h 30m"}`)
	var res struct {
		OK        bool   `json:"ok"`
		Key       string `json:"key"`
		ID        string `json:"id"`
		TimeSpent string `json:"time_spent"`
	}
	j2OK(t, &res, "worklog", "PROJ-1", "--time", "1h30m", "--comment", "Paired on **auth**")
	j2Same(t, "worklog body", s.one(t, http.MethodPost, "/rest/api/3/issue/PROJ-1/worklog").Body,
		`{"timeSpent":"1h 30m","comment":`+string(j2ADF(t, "Paired on **auth**"))+`}`)
	if !res.OK || res.Key != "PROJ-1" || res.ID != "7000" || res.TimeSpent != "1h 30m" {
		t.Errorf("worklog result = %+v", res)
	}
}

func TestJiraCmdWorklogTimes(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPost, "/rest/api/3/issue/PROJ-1/worklog", 201, `{"id":"7001"}`)
	for arg, want := range map[string]string{"45m": "45m", "2h": "2h", "1d4h": "1d 4h", "1w2d3h4m": "1w 2d 3h 4m"} {
		var res map[string]any
		j2OK(t, &res, "worklog", "PROJ-1", "--time", arg)
		reqs := s.requests()
		j2Same(t, "worklog "+arg, reqs[len(reqs)-1].Body, `{"timeSpent":"`+want+`"}`)
	}
	before := len(s.requests())
	for _, bad := range []string{"", "abc", "90", "0m", "1h1h", "30m1h", "1.5h", "1h 30m", "-1h"} {
		j2Fails(t, "jira_params", "worklog", "PROJ-1", "--time", bad)
	}
	j2Fails(t, "jira_params", "worklog", "PROJ-1")
	if len(s.requests()) != before {
		t.Errorf("a refused worklog was sent: %v", s.describe()[before:])
	}
}

// The write gate, --raw on writes and the registry.

// j2Writes are valid calls of every write command (the command name first).
var j2Writes = map[string][]string{
	"create":     {"create", "--project", "PROJ", "--type", "Story", "--summary", "S"},
	"edit":       {"edit", "PROJ-1", "--summary", "S"},
	"comment":    {"comment", "PROJ-1", "--text", "hi"},
	"transition": {"transition", "PROJ-1", "Done"},
	"assign":     {"assign", "PROJ-1", "me"},
	"link":       {"link", "PROJ-1", "--to", "PROJ-9", "--type", "Blocks"},
	"worklog":    {"worklog", "PROJ-1", "--time", "1h"},
}

// j2Reads are every read command (auth is J1's).
var j2Reads = []string{"auth", "search", "issue", "mine", "comments", "transitions", "fields", "projects", "types", "user", "attach", "links"}

func TestJiraCmdRegistryKinds(t *testing.T) {
	for _, name := range j2Reads {
		cmd, ok := jiraCommands[name]
		if !ok {
			t.Errorf("read command %q is not registered", name)
			continue
		}
		if cmd.write != nil {
			t.Errorf("read command %q has a write func", name)
		}
	}
	for name, args := range j2Writes {
		cmd, ok := jiraCommands[name]
		if !ok {
			t.Errorf("write command %q is not registered", name)
			continue
		}
		if cmd.write == nil || !cmd.write(args[1:]) {
			t.Errorf("write command %q does not report %v as a write", name, args[1:])
		}
	}
	for name := range jiraCommands {
		if strings.HasPrefix(name, "acceptance-") {
			continue // registered by the J1 write-gate test
		}
		if _, w := j2Writes[name]; !w && !slices.Contains(j2Reads, name) {
			t.Errorf("command %q is neither a known read nor a known write", name)
		}
	}
}

func TestJiraCmdWriteGateRefusesEveryWrite(t *testing.T) {
	for _, cfg := range []string{"jira:\n  writes: \"off\"\n", "jira:\n  writes: \"FALSE\"\n"} {
		for name, args := range j2Writes {
			t.Run(name, func(t *testing.T) {
				s := j2Setup(t, cfg)
				s.json(http.MethodGet, "/rest/api/3/myself", 200, `{"accountId":"557058:dev"}`)
				s.json(http.MethodGet, "/rest/api/3/issue/PROJ-1/transitions", 200, j2Transitions)
				msg := j2Fails(t, "jira_writes_off", args...)
				if !strings.Contains(msg, name) {
					t.Errorf("message %q should name the command", msg)
				}
				s.none(t)
			})
		}
	}
}

func TestJiraCmdReadsRunWithWritesOff(t *testing.T) {
	s := j2Setup(t, "jira:\n  writes: \"off\"\n")
	j2IssueRoutes(s)
	var res j2IssueOut
	j2OK(t, &res, "issue", "PROJ-1")
	if res.Key != "PROJ-1" {
		t.Errorf("issue with writes off = %+v", res)
	}
}

func TestJiraCmdRawOnAWriteIsRefused(t *testing.T) {
	for name, args := range j2Writes {
		t.Run(name, func(t *testing.T) {
			s := j2Setup(t, "")
			s.json(http.MethodGet, "/rest/api/3/myself", 200, `{"accountId":"557058:dev"}`)
			s.json(http.MethodGet, "/rest/api/3/issue/PROJ-1/transitions", 200, j2Transitions)
			msg := j2Fails(t, "jira_params", append(append([]string{}, args...), "--raw")...)
			if !strings.Contains(msg, "--raw") {
				t.Errorf("message %q should name --raw", msg)
			}
			s.none(t)
		})
	}
}

func TestJiraCmdWriteErrorsCarryJiraMessages(t *testing.T) {
	s := j2Setup(t, "")
	s.json(http.MethodPost, "/rest/api/3/issue/PROJ-1/comment", 400, `{"errorMessages":[],"errors":{"comment":"Comment body can not be empty!"}}`)
	msg := j2Fails(t, "jira_api", "comment", "PROJ-1", "--text", "x")
	if !strings.Contains(msg, "Comment body can not be empty!") {
		t.Errorf("message %q should carry Jira's field error", msg)
	}
}
