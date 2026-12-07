//go:build acceptance_p3b

// Acceptance tests for intel-feed P3b (docs/specs/intel-feed.md §6.4, rows aws_logs and aws_trail). Do not edit: the piece's child must make them pass.

package feedcollect_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedcollect"
	"github.com/bouwerp/aiman/internal/feedsources"
)

// This file uses the aws CLI fake of aws_acceptance_test.go (awFake,
// awCall, awDeps, awSub, awBuild, awPoll, awEntity, awJSON, awTime).

// alLogs answers logs start-query and get-query-results. counts is the
// error count per log group; the first get-query-results of each query
// answers Running.
type alLogs struct {
	mu      sync.Mutex
	counts  map[string]int
	queries map[string]string // query id → group
	polled  map[string]bool
}

func newALLogs(counts map[string]int) *alLogs {
	return &alLogs{counts: counts, queries: map[string]string{}, polled: map[string]bool{}}
}

func (l *alLogs) answer(c awCall) ([]byte, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case c.has("logs", "start-query"):
		group := c.arg("--log-group-name")
		if group == "" {
			group = c.arg("--log-group-names")
		}
		id := fmt.Sprintf("q%d", len(l.queries)+1)
		l.queries[id] = group
		return awJSON(map[string]any{"queryId": id}), nil
	case c.has("logs", "get-query-results"):
		id := c.arg("--query-id")
		group, ok := l.queries[id]
		if !ok {
			return nil, fmt.Errorf("unknown query %q", id)
		}
		if !l.polled[id] {
			l.polled[id] = true
			return awJSON(map[string]any{"status": "Running", "results": []any{}}), nil
		}
		n := l.counts[group]
		return awJSON(map[string]any{
			"status":  "Complete",
			"results": [][]map[string]any{{{"field": "count()", "value": strconv.Itoa(n)}}},
		}), nil
	}
	return nil, fmt.Errorf("unexpected aws call %v", c.Args)
}

// alWindows returns the [start, end] Unix seconds of every start-query for
// group, in call order.
func alWindows(fake *awFake, group string) [][2]int64 {
	var out [][2]int64
	for _, c := range fake.matching("logs", "start-query") {
		g := c.arg("--log-group-name")
		if g == "" {
			g = c.arg("--log-group-names")
		}
		if g != group {
			continue
		}
		s, _ := strconv.ParseInt(c.arg("--start-time"), 10, 64)
		e, _ := strconv.ParseInt(c.arg("--end-time"), 10, 64)
		out = append(out, [2]int64{s, e})
	}
	return out
}

func alLogsScope() feedsources.Scope {
	return feedsources.Scope{
		Regions:   []string{"eu-west-1"},
		LogGroups: []feedsources.LogGroupMap{{Name: "/aws/lambda/api", Repo: "acme/api"}, {Name: "/aws/lambda/quiet", Repo: "acme/quiet"}},
	}
}

func TestAWSLogsErrors(t *testing.T) {
	logs := newALLogs(map[string]int{"/aws/lambda/api": 7, "/aws/lambda/quiet": 0})
	fake := &awFake{answer: logs.answer}
	now := time.Date(2026, 12, 7, 9, 2, 30, 0, time.UTC)
	src := awBuild(t, awSub(domain.FeedKindAWSLogs, alLogsScope()), awDeps(t, fake, &now))
	evs, _ := awPoll(t, src, map[string]string{})

	end := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC).Unix()
	if got := alWindows(fake, "/aws/lambda/api"); !slices.Equal(got, [][2]int64{{end - 300, end}}) {
		t.Errorf("first poll windows %v, want the last full 5-minute window [%d, %d]", got, end-300, end)
	}
	for _, c := range fake.matching("logs", "start-query") {
		if q := c.arg("--query-string"); !strings.Contains(q, "filter @message like /ERROR|Task timed out/ | stats count()") {
			t.Errorf("query %q", q)
		}
	}
	if len(evs) != 1 {
		t.Fatalf("%d events, want one for the group with errors and none for a count of 0", len(evs))
	}
	ev := evs[0]
	if ev.Kind != "logs.errors" || ev.Title != "/aws/lambda/api: 7 errors in 5 min" {
		t.Errorf("kind %q title %q", ev.Kind, ev.Title)
	}
	if want := fmt.Sprintf("prod/eu-west-1//aws/lambda/api/%d", end); ev.ExternalID != want {
		t.Errorf("external id %q, want %q", ev.ExternalID, want)
	}
	if got := awEntity(ev, domain.FeedEntityRepo); !slices.Equal(got, []string{"acme/api"}) {
		t.Errorf("repo %v, want acme/api from the LogGroupMap", got)
	}
	if ev.ThreadKey != "repo:acme/api" {
		t.Errorf("thread key %q, want repo:acme/api", ev.ThreadKey)
	}
	if ev.Source != domain.FeedKindAWSLogs || ev.Sub != "aws_logs/prod" || ev.Account != "prod" || ev.Class != "direct" || ev.Urgent {
		t.Errorf("event %+v", ev)
	}
}

func TestAWSLogsWindowsResume(t *testing.T) {
	logs := newALLogs(map[string]int{"/aws/lambda/api": 2})
	fake := &awFake{answer: logs.answer}
	now := time.Date(2026, 12, 7, 9, 2, 30, 0, time.UTC)
	scope := alLogsScope()
	scope.LogGroups = scope.LogGroups[:1]
	src := awBuild(t, awSub(domain.FeedKindAWSLogs, scope), awDeps(t, fake, &now))
	_, cursors := awPoll(t, src, map[string]string{})

	// Ten minutes later: the two windows that ended since, oldest first.
	now = time.Date(2026, 12, 7, 9, 12, 30, 0, time.UTC)
	evs, cursors := awPoll(t, src, cursors)
	at := func(h, m int) int64 { return time.Date(2026, 12, 7, h, m, 0, 0, time.UTC).Unix() }
	got := alWindows(fake, "/aws/lambda/api")[1:]
	want := [][2]int64{{at(9, 0), at(9, 5)}, {at(9, 5), at(9, 10)}}
	if !slices.Equal(got, want) {
		t.Errorf("second poll windows %v, want %v", got, want)
	}
	if len(evs) != 2 {
		t.Errorf("%d events, want one per window", len(evs))
	}

	// Two hours later: at most 5 windows per group, oldest first, and the
	// next poll goes on from the last one read.
	now = time.Date(2026, 12, 7, 11, 12, 30, 0, time.UTC)
	before := len(alWindows(fake, "/aws/lambda/api"))
	_, cursors = awPoll(t, src, cursors)
	got = alWindows(fake, "/aws/lambda/api")[before:]
	if len(got) != 5 || got[0] != [2]int64{at(9, 10), at(9, 15)} || got[4] != [2]int64{at(9, 30), at(9, 35)} {
		t.Fatalf("catch-up windows %v, want the 5 oldest from 09:10", got)
	}
	before = len(alWindows(fake, "/aws/lambda/api"))
	awPoll(t, src, cursors)
	got = alWindows(fake, "/aws/lambda/api")[before:]
	if len(got) == 0 || got[0] != [2]int64{at(9, 35), at(9, 40)} {
		t.Errorf("next poll windows %v, want to resume at 09:35", got)
	}
}

func TestAWSLogsTester(t *testing.T) {
	logs := newALLogs(map[string]int{})
	fake := &awFake{answer: logs.answer}
	now := aw0
	tester, ok := awBuild(t, awSub(domain.FeedKindAWSLogs, alLogsScope()), awDeps(t, fake, &now)).(feedcollect.Tester)
	if !ok {
		t.Fatal("aws_logs source does not implement Tester")
	}
	checks, err := tester.Test(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) == 0 || checks[0].Name != "logs:StartQuery" || !checks[0].OK {
		t.Fatalf("checks %+v, want logs:StartQuery ok", checks)
	}
	denied := &awFake{answer: func(awCall) ([]byte, error) {
		return nil, fmt.Errorf("An error occurred (AccessDeniedException) when calling the StartQuery operation: User: x is not authorized to perform: logs:StartQuery")
	}}
	tester = awBuild(t, awSub(domain.FeedKindAWSLogs, alLogsScope()), awDeps(t, denied, &now)).(feedcollect.Tester)
	checks, _ = tester.Test(context.Background())
	if len(checks) == 0 || checks[0].OK || checks[0].Permission != "logs:StartQuery" {
		t.Fatalf("denied checks %+v, want logs:StartQuery failed naming the permission", checks)
	}
}

type alTrailEvent struct {
	ID, Source, Name, User string
	At                     time.Time
}

func alTrail(evs []alTrailEvent) func(awCall) ([]byte, error) {
	return func(c awCall) ([]byte, error) {
		if !c.has("cloudtrail", "lookup-events") {
			return nil, fmt.Errorf("unexpected aws call %v", c.Args)
		}
		since, _ := awParseTime(c.arg("--start-time"))
		var rows []map[string]any
		for i := len(evs) - 1; i >= 0; i-- { // newest first
			e := evs[i]
			if e.At.Before(since) {
				continue
			}
			detail := awJSON(map[string]any{
				"eventVersion": "1.09", "eventSource": e.Source, "eventName": e.Name,
				"userIdentity":      map[string]any{"type": "IAMUser", "userName": e.User, "accessKeyId": "AKIAABCDEFGHIJKLMNOP"},
				"requestParameters": map[string]any{"roleName": "deployer"},
			})
			rows = append(rows, map[string]any{
				"EventId": e.ID, "EventName": e.Name, "ReadOnly": "false", "AccessKeyId": "AKIAABCDEFGHIJKLMNOP",
				"EventTime": awTime(e.At), "EventSource": e.Source, "Username": e.User,
				"Resources":       []map[string]any{{"ResourceType": "AWS::IAM::Role", "ResourceName": "deployer"}},
				"CloudTrailEvent": string(detail),
			})
		}
		return awJSON(map[string]any{"Events": rows}), nil
	}
}

func alTrailEvents() []alTrailEvent {
	return []alTrailEvent{
		{"t1", "iam.amazonaws.com", "CreateRole", "ana", aw0.Add(-50 * time.Minute)},
		{"t2", "iam.amazonaws.com", "DeleteRole", "ana", aw0.Add(-40 * time.Minute)},
		{"t3", "sts.amazonaws.com", "AssumeRoleWithSAML", "ana", aw0.Add(-35 * time.Minute)},
		{"t4", "iam.amazonaws.com", "CreateRole", "aiman-signin", aw0.Add(-30 * time.Minute)},
		{"t5", "s3.amazonaws.com", "PutBucketPolicy", "ana", aw0.Add(-20 * time.Minute)},
	}
}

func alTrailScope(names ...string) feedsources.Scope {
	return feedsources.Scope{
		Regions: []string{"eu-west-1"},
		Trail:   feedsources.TrailScope{Sources: []string{"iam.amazonaws.com", "sts.amazonaws.com"}, Names: names},
	}
}

func TestAWSTrailEvents(t *testing.T) {
	fake := &awFake{answer: alTrail(alTrailEvents())}
	now := aw0
	src := awBuild(t, awSub(domain.FeedKindAWSTrail, alTrailScope()), awDeps(t, fake, &now))
	evs, _ := awPoll(t, src, map[string]string{})

	calls := fake.matching("cloudtrail", "lookup-events")
	if len(calls) == 0 {
		t.Fatal("no lookup-events call")
	}
	if args := strings.Join(calls[0].Args, " "); !strings.Contains(args, "AttributeKey=ReadOnly,AttributeValue=false") {
		t.Errorf("lookup-events %q does not ask for writes only", args)
	}
	got := map[string]domain.FeedEvent{}
	for _, ev := range evs {
		got[ev.ExternalID] = ev
	}
	if len(evs) != 2 {
		t.Fatalf("events %v, want t1 and t2 (AssumeRole*, aiman-signin and unlisted sources dropped)", slices.Collect(maps.Keys(got)))
	}
	for ext, kind := range map[string]string{"prod/eu-west-1/t1": "trail.CreateRole", "prod/eu-west-1/t2": "trail.DeleteRole"} {
		ev, ok := got[ext]
		if !ok {
			t.Errorf("no event %s", ext)
			continue
		}
		if ev.Kind != kind {
			t.Errorf("%s: kind %q, want %q", ext, ev.Kind, kind)
		}
		if p := awEntity(ev, domain.FeedEntityPerson); !slices.Equal(p, []string{"aws:ana"}) {
			t.Errorf("%s: person %v, want aws:ana", ext, p)
		}
		if ev.Source != domain.FeedKindAWSTrail || ev.Sub != "aws_trail/prod" || ev.Account != "prod" || ev.Class != "ambient" || ev.Urgent {
			t.Errorf("%s: %+v", ext, ev)
		}
		if ev.Title == "" || strings.ContainsAny(ev.Title, "\r\n") {
			t.Errorf("%s: title %q is not one line", ext, ev.Title)
		}
		if strings.Contains(ev.Body+ev.Title+ev.Enrichment, "AKIAABCDEFGHIJKLMNOP") {
			t.Errorf("%s: an access key id reached the event", ext)
		}
	}
}

func TestAWSTrailNames(t *testing.T) {
	fake := &awFake{answer: alTrail(alTrailEvents())}
	now := aw0
	src := awBuild(t, awSub(domain.FeedKindAWSTrail, alTrailScope("CreateRole")), awDeps(t, fake, &now))
	evs, _ := awPoll(t, src, map[string]string{})
	if len(evs) != 1 || evs[0].ExternalID != "prod/eu-west-1/t1" {
		t.Fatalf("events %+v, want only t1 with names [CreateRole]", evs)
	}
}

func TestAWSTrailCursor(t *testing.T) {
	fake := &awFake{answer: alTrail(alTrailEvents())}
	now := aw0
	src := awBuild(t, awSub(domain.FeedKindAWSTrail, alTrailScope()), awDeps(t, fake, &now))
	first, next := awPoll(t, src, map[string]string{})
	seen := map[string]bool{}
	for _, ev := range first {
		seen[ev.ExternalID] = true
	}
	now = now.Add(15 * time.Minute)
	again, _ := awPoll(t, src, next)
	for _, ev := range again {
		if seen[ev.ExternalID] {
			t.Errorf("event %s returned again", ev.ExternalID)
		}
	}
}

func TestAWSTrailDryRun(t *testing.T) {
	data := []alTrailEvent{
		{"d1", "iam.amazonaws.com", "CreateRole", "ana", aw0.Add(-5 * time.Hour)},
		{"d2", "iam.amazonaws.com", "CreateRole", "bo", aw0.Add(-4 * time.Hour)},
		{"d3", "iam.amazonaws.com", "DeleteRole", "ana", aw0.Add(-3 * time.Hour)},
		{"d4", "s3.amazonaws.com", "PutBucketPolicy", "ana", aw0.Add(-2 * time.Hour)},
		{"d5", "iam.amazonaws.com", "CreateRole", "ana", aw0.Add(-30 * time.Hour)}, // before the window
	}
	fake := &awFake{answer: alTrail(data)}
	now := aw0
	src := awBuild(t, awSub(domain.FeedKindAWSTrail, alTrailScope("CreateRole")), awDeps(t, fake, &now))
	dr, ok := src.(feedcollect.DryRunner)
	if !ok {
		t.Fatal("aws_trail source does not implement DryRunner")
	}
	counts, err := dr.DryRun(context.Background(), aw0.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{
		"iam.amazonaws.com/CreateRole":     2,
		"iam.amazonaws.com/DeleteRole":     1,
		"s3.amazonaws.com/PutBucketPolicy": 1,
	}
	if !maps.Equal(counts, want) {
		t.Errorf("counts %v, want %v (every source and name in the window, no allow list)", counts, want)
	}
}

func TestAWSTrailTester(t *testing.T) {
	fake := &awFake{answer: alTrail(nil)}
	now := aw0
	tester, ok := awBuild(t, awSub(domain.FeedKindAWSTrail, alTrailScope()), awDeps(t, fake, &now)).(feedcollect.Tester)
	if !ok {
		t.Fatal("aws_trail source does not implement Tester")
	}
	checks, err := tester.Test(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) == 0 || checks[0].Name != "cloudtrail:LookupEvents" || !checks[0].OK {
		t.Fatalf("checks %+v, want cloudtrail:LookupEvents ok", checks)
	}
}
