package jira_test

// Acceptance tests for the jira-cli design (piece J1). Do not edit.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/infra/jira"
)

// accClient builds a classic client against srv that records every wait
// instead of sleeping.
func accClient(t *testing.T, srv *httptest.Server) (*jira.Client, *[]time.Duration) {
	t.Helper()
	c, err := jira.NewClient(accAuth(jira.KindClassic, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	waits := []time.Duration{}
	c.Sleep = func(_ context.Context, d time.Duration) error {
		mu.Lock()
		defer mu.Unlock()
		waits = append(waits, d)
		return nil
	}
	return c, &waits
}

func TestRetryAfterHonoured(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"accountId":"a1"}`))
	}))
	defer srv.Close()
	c, waits := accClient(t, srv)
	u, err := c.Myself(context.Background())
	if err != nil || u.AccountID != "a1" {
		t.Fatalf("Myself = %+v, %v", u, err)
	}
	if calls != 2 {
		t.Errorf("requests = %d, want 2", calls)
	}
	if len(*waits) != 1 || (*waits)[0] != 7*time.Second {
		t.Errorf("waits = %v, want [7s]", *waits)
	}
}

func TestRetryAfterCappedAtTwoRetries(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	c, waits := accClient(t, srv)
	_, err := c.Myself(context.Background())
	var apiErr *jira.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusTooManyRequests {
		t.Fatalf("error = %v, want *APIError status 429", err)
	}
	if calls != 3 {
		t.Errorf("requests = %d, want 3 (two retries)", calls)
	}
	if len(*waits) != 2 || (*waits)[0] != time.Second || (*waits)[1] != time.Second {
		t.Errorf("waits = %v, want [1s 1s]", *waits)
	}
}

func TestRetryAfterLongValueIsCapped(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"accountId":"a1"}`))
	}))
	defer srv.Close()
	c, waits := accClient(t, srv)
	if _, err := c.Myself(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 1 || (*waits)[0] != 60*time.Second {
		t.Errorf("waits = %v, want [60s]", *waits)
	}
}

func TestRetryAfterResendsBody(t *testing.T) {
	bodies := []string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		if len(bodies) == 1 {
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = w.Write([]byte(`{"issues":[]}`))
	}))
	defer srv.Close()
	c, _ := accClient(t, srv)
	if _, err := c.Search(context.Background(), jira.SearchOptions{JQL: "project = X"}); err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(bodies) != 2 || bodies[0] == "" || bodies[0] != bodies[1] {
		t.Fatalf("bodies = %q, want the same non-empty body twice", bodies)
	}
}

type accSearchReq struct {
	JQL           string   `json:"jql"`
	Fields        []string `json:"fields"`
	MaxResults    int      `json:"maxResults"`
	NextPageToken *string  `json:"nextPageToken"`
}

// accPager answers search/jql with pages of size issues and a token for
// the next page while page < pages (pages 0 means never ending). It records
// each request.
type accPager struct {
	t     *testing.T
	size  int
	pages int
	mu    sync.Mutex
	reqs  []accSearchReq
	seq   int
}

func (p *accPager) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.URL.Path != "/rest/api/3/search/jql" {
		p.t.Errorf("request %s %s, want POST /rest/api/3/search/jql", r.Method, r.URL.Path)
		http.NotFound(w, r)
		return
	}
	var req accSearchReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		p.t.Errorf("body is not JSON: %v", err)
	}
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	page := len(p.reqs)
	p.mu.Unlock()
	n := p.size
	if req.MaxResults > 0 && req.MaxResults < n {
		n = req.MaxResults
	}
	issues := []map[string]any{}
	for range n {
		p.seq++
		issues = append(issues, map[string]any{"key": fmt.Sprintf("X-%d", p.seq)})
	}
	resp := map[string]any{"issues": issues}
	if p.pages == 0 || page < p.pages {
		resp["nextPageToken"] = fmt.Sprintf("tok-%d", page)
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func accKeys(t *testing.T, issues []json.RawMessage) []string {
	t.Helper()
	keys := []string{}
	for _, raw := range issues {
		var v struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("issue %s: %v", raw, err)
		}
		keys = append(keys, v.Key)
	}
	return keys
}

func TestSearchJQLFollowsNextPageToken(t *testing.T) {
	p := &accPager{t: t, size: 2, pages: 3}
	srv := httptest.NewServer(p)
	defer srv.Close()
	c, _ := accClient(t, srv)
	res, err := c.Search(context.Background(), jira.SearchOptions{
		JQL: "project = X ORDER BY key", Fields: []string{"summary", "status"}, Limit: 100,
	})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(p.reqs) != 3 {
		t.Fatalf("requests = %d, want 3", len(p.reqs))
	}
	if p.reqs[0].NextPageToken != nil {
		t.Errorf("first request sent nextPageToken %q", *p.reqs[0].NextPageToken)
	}
	for i, want := range []string{"tok-1", "tok-2"} {
		got := p.reqs[i+1].NextPageToken
		if got == nil || *got != want {
			t.Errorf("request %d nextPageToken = %v, want %q", i+2, got, want)
		}
	}
	for _, r := range p.reqs {
		if r.JQL != "project = X ORDER BY key" {
			t.Errorf("jql = %q", r.JQL)
		}
		if len(r.Fields) != 2 || r.Fields[0] != "summary" || r.Fields[1] != "status" {
			t.Errorf("fields = %v", r.Fields)
		}
		if r.MaxResults < 1 || r.MaxResults > 100 {
			t.Errorf("maxResults = %d, want 1-100", r.MaxResults)
		}
	}
	if got := accKeys(t, res.Issues); len(got) != 6 || got[0] != "X-1" || got[5] != "X-6" {
		t.Errorf("issues = %v, want X-1..X-6", got)
	}
	if res.NextPageToken != "" {
		t.Errorf("NextPageToken = %q, want empty at the end", res.NextPageToken)
	}
	if res.Pages != 3 {
		t.Errorf("Pages = %d, want 3", res.Pages)
	}
}

func TestSearchJQLPageCap(t *testing.T) {
	p := &accPager{t: t, size: 2}
	srv := httptest.NewServer(p)
	defer srv.Close()
	c, _ := accClient(t, srv)
	res, err := c.Search(context.Background(), jira.SearchOptions{JQL: "project = X", Limit: 10000})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(p.reqs) != jira.MaxSearchPages || jira.MaxSearchPages != 20 {
		t.Fatalf("requests = %d, MaxSearchPages = %d; want 20", len(p.reqs), jira.MaxSearchPages)
	}
	if len(res.Issues) != 40 {
		t.Errorf("issues = %d, want 40", len(res.Issues))
	}
	if res.NextPageToken != "tok-20" {
		t.Errorf("NextPageToken = %q, want tok-20 to continue", res.NextPageToken)
	}
}

func TestSearchJQLLimitAndContinue(t *testing.T) {
	p := &accPager{t: t, size: 2}
	srv := httptest.NewServer(p)
	defer srv.Close()
	c, _ := accClient(t, srv)
	res, err := c.Search(context.Background(), jira.SearchOptions{JQL: "project = X", Limit: 3})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if got := accKeys(t, res.Issues); len(got) != 3 {
		t.Fatalf("issues = %v, want 3", got)
	}
	if len(p.reqs) != 2 || p.reqs[0].MaxResults != 3 || p.reqs[1].MaxResults != 1 {
		t.Errorf("requests = %+v, want maxResults 3 then 1", p.reqs)
	}
	if res.NextPageToken == "" {
		t.Fatalf("NextPageToken empty, want a token to continue")
	}
	next, err := c.Search(context.Background(), jira.SearchOptions{JQL: "project = X", Limit: 2, NextPageToken: res.NextPageToken})
	if err != nil {
		t.Fatal(err)
	}
	last := p.reqs[len(p.reqs)-1]
	if last.NextPageToken == nil || *last.NextPageToken != res.NextPageToken {
		t.Errorf("continued search sent token %v, want %q", last.NextPageToken, res.NextPageToken)
	}
	if len(next.Issues) != 2 {
		t.Errorf("continued issues = %d, want 2", len(next.Issues))
	}
}

func TestSearchJQLDefaults(t *testing.T) {
	p := &accPager{t: t, size: 1, pages: 1}
	srv := httptest.NewServer(p)
	defer srv.Close()
	c, _ := accClient(t, srv)
	if _, err := c.Search(context.Background(), jira.SearchOptions{JQL: "project = X"}); err != nil {
		t.Fatal(err)
	}
	r := p.reqs[0]
	if r.MaxResults != 50 {
		t.Errorf("default maxResults = %d, want 50", r.MaxResults)
	}
	want := []string{"summary", "status", "issuetype", "assignee", "updated"}
	if fmt.Sprint(r.Fields) != fmt.Sprint(want) {
		t.Errorf("default fields = %v, want %v", r.Fields, want)
	}
}
