package feedcollect

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedsources"
)

// JiraEvery is how often the JIRA source polls.
const JiraEvery = 5 * time.Minute

const (
	jiraUpdatedCursor = "updated"
	jiraStatePrefix   = "state:"
	jiraPageSize      = 100
	jiraMaxPages      = 5
	jiraStateKeep     = 30 * 24 * time.Hour
	jiraTitleRunes    = 120
	jiraFields        = "summary,status,assignee,updated,created,issuetype"
	jiraTimeLayout    = "2006-01-02T15:04:05.000-0700"
)

type jiraSource struct {
	sub   feedsources.Subscription
	site  string // base URL, no trailing slash
	host  string
	email string
	token string
	http  *http.Client
	now   func() time.Time
}

func init() { RegisterKind(domain.FeedKindJira, newJiraFromSub) }

func newJiraFromSub(sub feedsources.Subscription, d Deps) (Source, error) {
	var site, email, token string
	if sub.Account == "" || sub.Account == "default" {
		if d.Serve != nil {
			j := d.Serve.Integrations.Jira
			site, email, token = j.URL, j.Email, j.APIToken
		}
	} else {
		accts, err := feedsources.LoadAccounts(d.Home)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", sub.ID, err)
		}
		for _, a := range accts.Jira {
			if a.Name == sub.Account {
				site, email, token = a.URL, a.Email, a.Token
				break
			}
		}
	}
	site = strings.TrimRight(strings.TrimSpace(site), "/")
	if site == "" || email == "" || token == "" {
		return nil, fmt.Errorf("%s: no JIRA login for account %q: %w", sub.ID, sub.Account, ErrNeedsAuth)
	}
	u, err := url.Parse(site)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%s: bad JIRA url: %w", sub.ID, ErrNeedsAuth)
	}
	hc := d.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	now := d.Now
	if now == nil {
		now = time.Now
	}
	return &jiraSource{sub: sub, site: site, host: u.Host, email: email, token: token, http: hc, now: now}, nil
}

func (j *jiraSource) Sub() feedsources.Subscription { return j.sub }
func (j *jiraSource) Every() time.Duration          { return everyOr(j.sub, JiraEvery) }

type jiraIssue struct {
	Key    string `json:"key"`
	Fields struct {
		Summary string `json:"summary"`
		Status  struct {
			Name string `json:"name"`
		} `json:"status"`
		Assignee *struct {
			AccountID   string `json:"accountId"`
			DisplayName string `json:"displayName"`
		} `json:"assignee"`
		Updated string `json:"updated"`
		Created string `json:"created"`
	} `json:"fields"`
}

type jiraPage struct {
	Issues        []jiraIssue `json:"issues"`
	NextPageToken string      `json:"nextPageToken"`
	IsLast        *bool       `json:"isLast"`
}

func (j *jiraSource) jql(from time.Time) string {
	var scope string
	if q := strings.TrimSpace(j.sub.Scope.JQL); q != "" {
		scope = "(" + q + ")"
	} else if len(j.sub.Scope.Projects) > 0 {
		scope = "project in (" + strings.Join(j.sub.Scope.Projects, ", ") + ")"
	}
	clause := `updated >= "` + from.UTC().Format("2006/01/02 15:04") + `"`
	if scope != "" {
		clause = scope + " AND " + clause
	}
	return clause + " ORDER BY updated ASC"
}

// search runs one search request. The login is sent only as basic auth.
func (j *jiraSource) search(ctx context.Context, jql string, max int, token string) (jiraPage, error) {
	var page jiraPage
	q := url.Values{}
	q.Set("jql", jql)
	q.Set("maxResults", strconv.Itoa(max))
	q.Set("fields", jiraFields)
	if token != "" {
		q.Set("nextPageToken", token)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, j.site+"/rest/api/3/search/jql?"+q.Encode(), nil)
	if err != nil {
		return page, err
	}
	req.SetBasicAuth(j.email, j.token)
	req.Header.Set("Accept", "application/json")
	resp, err := j.http.Do(req)
	if err != nil {
		return page, fmt.Errorf("jira search: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	switch {
	case resp.StatusCode == http.StatusUnauthorized:
		return page, fmt.Errorf("jira search: HTTP 401: %w", ErrNeedsAuth)
	case resp.StatusCode == http.StatusForbidden:
		return page, fmt.Errorf("jira search: HTTP 403 (Browse projects): %w", ErrNeedsPermission)
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		return page, fmt.Errorf("jira search: HTTP %d", resp.StatusCode)
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return page, fmt.Errorf("jira search: decode: %w", err)
	}
	return page, nil
}

func parseJiraTime(s string) (time.Time, bool) {
	for _, l := range []string{jiraTimeLayout, "2006-01-02T15:04:05.000Z07:00", time.RFC3339} {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// splitState reads "<status>|<assignee id>|<last seen unix ms>".
func splitState(v string) (status, assignee string, seen int64) {
	parts := strings.Split(v, "|")
	if len(parts) >= 3 {
		seen, _ = strconv.ParseInt(parts[len(parts)-1], 10, 64)
		return strings.Join(parts[:len(parts)-2], "|"), parts[len(parts)-2], seen
	}
	return v, "", 0
}

func (j *jiraSource) Poll(ctx context.Context, cursors map[string]string) ([]domain.FeedEvent, map[string]string, error) {
	now := j.now()
	from := now.Add(-FirstPollWindow)
	var cursorAt time.Time
	if c, err := time.Parse(time.RFC3339, cursors[jiraUpdatedCursor]); err == nil {
		cursorAt = c
		from = c.Add(-time.Minute)
	}
	jql := j.jql(from)

	next := map[string]string{}
	for k, v := range cursors {
		if !strings.HasPrefix(k, jiraStatePrefix) {
			next[k] = v
			continue
		}
		if _, _, seen := splitState(v); seen > 0 && now.Sub(time.UnixMilli(seen)) > jiraStateKeep {
			continue
		}
		next[k] = v
	}

	var evs []domain.FeedEvent
	newest := cursorAt
	token := ""
	for p := 0; p < jiraMaxPages; p++ {
		page, err := j.search(ctx, jql, jiraPageSize, token)
		if err != nil {
			return nil, nil, err
		}
		for _, is := range page.Issues {
			upd, ok := parseJiraTime(is.Fields.Updated)
			if !ok || is.Key == "" {
				continue
			}
			stateKey := jiraStatePrefix + is.Key
			assigneeID := ""
			if a := is.Fields.Assignee; a != nil {
				assigneeID = a.AccountID
			}
			next[stateKey] = fmt.Sprintf("%s|%s|%d", is.Fields.Status.Name, assigneeID, upd.UnixMilli())
			if upd.After(newest) {
				newest = upd
			}
			old, had := cursors[stateKey]
			oldStatus, oldAssignee, seen := splitState(old)
			if had && upd.UnixMilli() <= seen {
				continue // read by an earlier poll
			}
			evs = append(evs, j.event(is, upd, from, had, oldStatus, oldAssignee))
		}
		if page.NextPageToken == "" || (page.IsLast != nil && *page.IsLast) {
			break
		}
		token = page.NextPageToken
	}
	if !newest.IsZero() {
		next[jiraUpdatedCursor] = newest.UTC().Format(time.RFC3339)
	}
	return evs, next, nil
}

func (j *jiraSource) event(is jiraIssue, upd, window time.Time, had bool, oldStatus, oldAssignee string) domain.FeedEvent {
	f := is.Fields
	summary := truncRunes(oneLine(f.Summary), jiraTitleRunes)
	ev := domain.FeedEvent{
		ExternalID: fmt.Sprintf("%s/%s/%d", j.host, is.Key, upd.UnixMilli()),
		At:         upd,
		Kind:       "issue.updated",
		Title:      is.Key + " updated: " + summary,
		URL:        j.site + "/browse/" + is.Key,
		ThreadKey:  "issue:" + is.Key,
		Class:      "direct",
		Entities:   []domain.FeedEntity{{Kind: domain.FeedEntityIssue, Value: is.Key}},
	}
	assigneeID, assigneeName := "", ""
	if f.Assignee != nil {
		assigneeID, assigneeName = f.Assignee.AccountID, f.Assignee.DisplayName
	}
	created, cok := parseJiraTime(f.Created)
	switch {
	case !had:
		if cok && !created.Before(window) {
			ev.Kind, ev.Title = "issue.created", is.Key+" created: "+summary
		}
	case f.Status.Name != oldStatus:
		ev.Kind, ev.Title = "issue.status", is.Key+" "+oldStatus+" → "+f.Status.Name
	case assigneeID != oldAssignee:
		who := assigneeName
		if assigneeID == "" || who == "" {
			who = "nobody"
		}
		ev.Kind, ev.Title = "issue.assignee", is.Key+" assigned to "+who
		if assigneeID != "" {
			ev.Entities = append(ev.Entities, domain.FeedEntity{Kind: domain.FeedEntityPerson, Value: "jira:" + assigneeID})
			ev.Actor = "jira:" + assigneeID
		}
	}
	return finish(ev, j.sub)
}

func truncRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// Test runs one search with maxResults=1.
func (j *jiraSource) Test(ctx context.Context) ([]TestCheck, error) {
	c := TestCheck{Name: "jira:search"}
	_, err := j.search(ctx, j.jql(j.now().Add(-24*time.Hour)), 1, "")
	if err == nil {
		c.OK = true
		return []TestCheck{c}, nil
	}
	c.Error = oneLine(redactText(err.Error()))
	if errors.Is(err, ErrNeedsPermission) {
		c.Permission = "Browse projects"
	}
	return []TestCheck{c}, err
}
