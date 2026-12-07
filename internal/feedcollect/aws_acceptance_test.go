//go:build acceptance_p3 || acceptance_p3b

// Acceptance tests for intel-feed P3 (docs/specs/intel-feed.md §6.4, rows aws_stacks and aws_alarms). Do not edit: the piece's child must make them pass.

package feedcollect_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedcollect"
	"github.com/bouwerp/aiman/internal/feedsources"
	"github.com/bouwerp/aiman/internal/infra/config"
)

var aw0 = time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

// awCall is one AWSRunner call.
type awCall struct {
	Profile, Region string
	Args            []string
	Deadline        time.Duration // time left on ctx; 0 when it had none
}

func (c awCall) has(words ...string) bool {
	for _, w := range words {
		if !slices.Contains(c.Args, w) {
			return false
		}
	}
	return true
}

// arg returns the value of flag, given as "--flag v" or "--flag=v".
func (c awCall) arg(flag string) string {
	for i, a := range c.Args {
		if a == flag && i+1 < len(c.Args) {
			return c.Args[i+1]
		}
		if v, ok := strings.CutPrefix(a, flag+"="); ok {
			return v
		}
	}
	return ""
}

// awFake is the aws CLI: answer decides each call's stdout or error.
type awFake struct {
	mu     sync.Mutex
	calls  []awCall
	answer func(c awCall) ([]byte, error)
}

func (f *awFake) run(ctx context.Context, profile, region string, args ...string) ([]byte, error) {
	c := awCall{Profile: profile, Region: region, Args: append([]string(nil), args...)}
	if dl, ok := ctx.Deadline(); ok {
		c.Deadline = time.Until(dl)
	}
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
	if f.answer == nil {
		return []byte(`{}`), nil
	}
	return f.answer(c)
}

func (f *awFake) matching(words ...string) []awCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []awCall
	for _, c := range f.calls {
		if c.has(words...) {
			out = append(out, c)
		}
	}
	return out
}

func awDeps(t *testing.T, fake *awFake, now *time.Time) feedcollect.Deps {
	t.Helper()
	cfg := &config.Config{}
	cfg.AWS.Delegations = []config.ServeAWSDelegation{{Profile: "prod", Regions: []string{"eu-west-1", "us-east-1"}}}
	return feedcollect.Deps{
		Home:  t.TempDir(),
		Serve: cfg,
		AWS:   fake.run,
		Now:   func() time.Time { return *now },
		Log:   func(string, ...any) {},
	}
}

func awSub(kind domain.FeedSource, scope feedsources.Scope) feedsources.Subscription {
	return feedsources.Subscription{
		ID: string(kind) + "/prod", Kind: kind, Name: "prod", Account: "prod", Enabled: true, Scope: scope,
	}
}

func awBuild(t *testing.T, sub feedsources.Subscription, d feedcollect.Deps) feedcollect.Source {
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

func awPoll(t *testing.T, src feedcollect.Source, cursors map[string]string) ([]domain.FeedEvent, map[string]string) {
	t.Helper()
	evs, next, err := src.Poll(context.Background(), cursors)
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	return evs, next
}

func awEntity(ev domain.FeedEvent, kind domain.FeedEntityKind) []string {
	var out []string
	for _, e := range ev.Entities {
		if e.Kind == kind {
			out = append(out, e.Value)
		}
	}
	return out
}

func awJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// awTime formats t as the aws CLI prints timestamps.
func awTime(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000+00:00") }

// awParseTime reads a --start-date value: ISO 8601 or Unix seconds.
func awParseTime(s string) (time.Time, bool) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05Z", "2006-01-02T15:04:05", "2006-01-02T15:04:05.000000+00:00"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return time.Unix(n, 0), true
	}
	return time.Time{}, false
}

type awStackEvent struct {
	ID, Logical, Status, Reason string
	At                          time.Time
}

// awStackEvents renders describe-stack-events output, newest first as AWS
// returns it.
func awStackEvents(stack string, evs []awStackEvent, next string) []byte {
	rows := make([]map[string]any, 0, len(evs))
	for i := len(evs) - 1; i >= 0; i-- {
		e := evs[i]
		row := map[string]any{
			"StackId": "arn:aws:cloudformation:eu-west-1:123456789012:stack/" + stack + "/x", "EventId": e.ID,
			"StackName": stack, "LogicalResourceId": e.Logical, "PhysicalResourceId": e.Logical,
			"ResourceType": "AWS::Lambda::Function", "Timestamp": awTime(e.At), "ResourceStatus": e.Status,
		}
		if e.Logical == stack {
			row["ResourceType"] = "AWS::CloudFormation::Stack"
		}
		if e.Reason != "" {
			row["ResourceStatusReason"] = e.Reason
		}
		rows = append(rows, row)
	}
	out := map[string]any{"StackEvents": rows}
	if next != "" {
		out["NextToken"] = next
	}
	return awJSON(out)
}

func awStacks(names ...string) []byte {
	var rows []map[string]any
	for _, n := range names {
		rows = append(rows, map[string]any{"StackName": n, "StackId": "arn:aws:cloudformation:eu-west-1:123456789012:stack/" + n + "/x", "StackStatus": "UPDATE_COMPLETE", "CreationTime": awTime(aw0.Add(-90 * 24 * time.Hour))})
	}
	return awJSON(map[string]any{"Stacks": rows})
}

// awDeploy is one failed update of api-prod with an unrelated resource row.
func awDeploy() []awStackEvent {
	return []awStackEvent{
		{ID: "e1", Logical: "Bucket", Status: "UPDATE_COMPLETE", At: aw0.Add(-50 * time.Minute)},
		{ID: "e2", Logical: "api-prod", Status: "UPDATE_IN_PROGRESS", At: aw0.Add(-40 * time.Minute)},
		{ID: "e3", Logical: "Handler", Status: "UPDATE_FAILED", Reason: "Resource handler returned message: timeout waiting for Handler", At: aw0.Add(-35 * time.Minute)},
		{ID: "e4", Logical: "api-prod", Status: "UPDATE_ROLLBACK_IN_PROGRESS", Reason: "The following resource(s) failed to update: [Handler].", At: aw0.Add(-34 * time.Minute)},
		{ID: "e5", Logical: "api-prod", Status: "UPDATE_ROLLBACK_COMPLETE", At: aw0.Add(-30 * time.Minute)},
	}
}

func awStackAnswer(c awCall) ([]byte, error) {
	switch {
	case c.has("cloudformation", "describe-stacks"):
		return awStacks("api-prod", "web-prod"), nil
	case c.has("cloudformation", "describe-stack-events"):
		switch c.arg("--stack-name") {
		case "api-prod":
			return awStackEvents("api-prod", awDeploy(), ""), nil
		case "web-prod":
			return awStackEvents("web-prod", []awStackEvent{{ID: "w1", Logical: "web-prod", Status: "UPDATE_COMPLETE", At: aw0.Add(-20 * time.Minute)}}, ""), nil
		}
	}
	return nil, fmt.Errorf("unexpected aws call %v", c.Args)
}

func TestAWSStacksEvents(t *testing.T) {
	fake := &awFake{answer: awStackAnswer}
	now := aw0
	src := awBuild(t, awSub(domain.FeedKindAWSStacks, feedsources.Scope{
		Regions: []string{"eu-west-1"},
		Stacks:  []feedsources.StackMap{{Glob: "api-*", Repo: "acme/api"}},
	}), awDeps(t, fake, &now))
	evs, _ := awPoll(t, src, map[string]string{})

	for _, c := range fake.calls {
		if c.Profile != "prod" || c.Region != "eu-west-1" {
			t.Errorf("call %v ran as %s/%s, want prod/eu-west-1", c.Args, c.Profile, c.Region)
		}
	}
	if n := len(fake.matching("describe-stack-events")); n == 0 {
		t.Fatal("no describe-stack-events call")
	}
	for _, c := range fake.matching("describe-stack-events") {
		if c.arg("--stack-name") != "api-prod" {
			t.Errorf("describe-stack-events for %q, which matches no Stacks glob", c.arg("--stack-name"))
		}
	}

	byID := map[string]domain.FeedEvent{}
	for _, ev := range evs {
		byID[ev.ExternalID] = ev
	}
	if len(evs) != 3 {
		t.Fatalf("%d events %v, want the 3 stack rows (resource rows make none)", len(evs), byID)
	}
	want := map[string]string{
		"prod/eu-west-1/e2": "stack.UPDATE_IN_PROGRESS",
		"prod/eu-west-1/e4": "stack.UPDATE_ROLLBACK_IN_PROGRESS",
		"prod/eu-west-1/e5": "stack.UPDATE_ROLLBACK_COMPLETE",
	}
	for ext, kind := range want {
		ev, ok := byID[ext]
		if !ok {
			t.Errorf("no event %s", ext)
			continue
		}
		status := strings.TrimPrefix(kind, "stack.")
		if ev.Kind != kind || ev.Title != "api-prod "+status {
			t.Errorf("%s: kind %q title %q, want %q %q", ext, ev.Kind, ev.Title, kind, "api-prod "+status)
		}
		if ev.Source != domain.FeedKindAWSStacks || ev.Sub != "aws_stacks/prod" || ev.Account != "prod" {
			t.Errorf("%s: source %q sub %q account %q", ext, ev.Source, ev.Sub, ev.Account)
		}
		if ev.ThreadKey != "stack:prod/eu-west-1/api-prod" {
			t.Errorf("%s: thread key %q", ext, ev.ThreadKey)
		}
		if got := awEntity(ev, domain.FeedEntityStack); !slices.Equal(got, []string{"prod/eu-west-1/api-prod"}) {
			t.Errorf("%s: stack entities %v", ext, got)
		}
		if got := awEntity(ev, domain.FeedEntityRepo); !slices.Equal(got, []string{"acme/api"}) {
			t.Errorf("%s: repo entities %v, want acme/api from the StackMap", ext, got)
		}
		if ev.Class != "direct" || ev.Urgent {
			t.Errorf("%s: class %q urgent %v", ext, ev.Class, ev.Urgent)
		}
	}
	if b := byID["prod/eu-west-1/e4"].Body; !strings.Contains(b, "timeout waiting for Handler") {
		t.Errorf("rollback row body %q lacks the failed resource's reason", b)
	}
}

func TestAWSStacksAllWhenNoGlob(t *testing.T) {
	fake := &awFake{answer: awStackAnswer}
	now := aw0
	src := awBuild(t, awSub(domain.FeedKindAWSStacks, feedsources.Scope{Regions: []string{"eu-west-1"}}), awDeps(t, fake, &now))
	evs, _ := awPoll(t, src, map[string]string{})
	stacks := map[string]bool{}
	for _, ev := range evs {
		for _, s := range awEntity(ev, domain.FeedEntityStack) {
			stacks[s] = true
		}
		if r := awEntity(ev, domain.FeedEntityRepo); len(r) != 0 {
			t.Errorf("%s: repo %v with no StackMap", ev.ExternalID, r)
		}
	}
	if !stacks["prod/eu-west-1/api-prod"] || !stacks["prod/eu-west-1/web-prod"] {
		t.Errorf("stacks %v, want both api-prod and web-prod", stacks)
	}
}

func TestAWSStacksCursorResumes(t *testing.T) {
	fake := &awFake{answer: awStackAnswer}
	now := aw0
	src := awBuild(t, awSub(domain.FeedKindAWSStacks, feedsources.Scope{Regions: []string{"eu-west-1"}}), awDeps(t, fake, &now))
	first, next := awPoll(t, src, map[string]string{})
	if len(first) == 0 {
		t.Fatal("first poll returned nothing")
	}
	seen := map[string]bool{}
	for _, ev := range first {
		seen[ev.ExternalID] = true
	}
	now = now.Add(5 * time.Minute)
	again, _ := awPoll(t, src, next)
	for _, ev := range again {
		if seen[ev.ExternalID] {
			t.Errorf("event %s returned again with the cursors of the first poll", ev.ExternalID)
		}
	}
}

func TestAWSStacksRegions(t *testing.T) {
	fake := &awFake{answer: awStackAnswer}
	now := aw0
	src := awBuild(t, awSub(domain.FeedKindAWSStacks, feedsources.Scope{Regions: []string{"eu-west-1", "us-east-1"}}), awDeps(t, fake, &now))
	awPoll(t, src, map[string]string{})
	regions := map[string]bool{}
	for _, c := range fake.matching("cloudformation", "describe-stacks") {
		regions[c.Region] = true
	}
	if !regions["eu-west-1"] || !regions["us-east-1"] {
		t.Errorf("describe-stacks ran in %v, want both scope regions", regions)
	}

	// A region outside the profile's delegation regions fails the factory.
	sub := awSub(domain.FeedKindAWSStacks, feedsources.Scope{Regions: []string{"ap-south-1"}})
	srcs, errs := feedcollect.SourcesFromConfig([]feedsources.Subscription{sub}, awDeps(t, fake, &now))
	if errs[sub.ID] == nil || len(srcs) != 0 {
		t.Errorf("region ap-south-1: sources %d err %v, want a factory error", len(srcs), errs[sub.ID])
	}
}

func TestAWSStacksErrors(t *testing.T) {
	tests := []struct {
		name, stderr string
		want         error
	}{
		{"denied", "An error occurred (AccessDenied) when calling the DescribeStacks operation: User: arn:aws:sts::123456789012:assumed-role/aiman-delegated/x is not authorized to perform: cloudformation:DescribeStacks", feedcollect.ErrNeedsPermission},
		{"expired", "An error occurred (ExpiredToken) when calling the DescribeStacks operation: The security token included in the request is expired", feedcollect.ErrNeedsAuth},
		{"invalid key", "An error occurred (InvalidClientTokenId) when calling the DescribeStacks operation: The security token included in the request is invalid.", feedcollect.ErrNeedsAuth},
		{"no profile", "The config profile (prod) could not be found", feedcollect.ErrNeedsAuth},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fake := &awFake{answer: func(awCall) ([]byte, error) { return nil, errors.New(tt.stderr) }}
			now := aw0
			src := awBuild(t, awSub(domain.FeedKindAWSStacks, feedsources.Scope{Regions: []string{"eu-west-1"}}), awDeps(t, fake, &now))
			_, _, err := src.Poll(context.Background(), map[string]string{})
			if !errors.Is(err, tt.want) {
				t.Fatalf("poll error %v, want %v", err, tt.want)
			}
			if tt.want == feedcollect.ErrNeedsPermission && !strings.Contains(err.Error(), "cloudformation:DescribeStacks") {
				t.Errorf("error %q does not name the action", err)
			}
		})
	}
}

func TestAWSStacksTester(t *testing.T) {
	awTesterCheck(t, domain.FeedKindAWSStacks, "cloudformation:DescribeStacks", "DescribeStacks", awStackAnswer)
}

func TestAWSAlarmsTester(t *testing.T) {
	awTesterCheck(t, domain.FeedKindAWSAlarms, "cloudwatch:DescribeAlarmHistory", "DescribeAlarmHistory", awAlarmAnswer(nil))
}

// awTesterCheck runs Test once with a working CLI and once with one that
// refuses the first read action.
func awTesterCheck(t *testing.T, kind domain.FeedSource, action, op string, ok func(awCall) ([]byte, error)) {
	t.Helper()
	now := aw0
	scope := feedsources.Scope{Regions: []string{"eu-west-1"}}
	fake := &awFake{answer: ok}
	tester, isTester := awBuild(t, awSub(kind, scope), awDeps(t, fake, &now)).(feedcollect.Tester)
	if !isTester {
		t.Fatalf("%s source does not implement Tester", kind)
	}
	checks, err := tester.Test(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(checks) == 0 || checks[0].Name != action || !checks[0].OK {
		t.Fatalf("checks %+v, want %s ok", checks, action)
	}

	denied := &awFake{answer: func(awCall) ([]byte, error) {
		return nil, fmt.Errorf("An error occurred (AccessDenied) when calling the %s operation: User: x is not authorized to perform: %s", op, action)
	}}
	tester = awBuild(t, awSub(kind, scope), awDeps(t, denied, &now)).(feedcollect.Tester)
	checks, err = tester.Test(context.Background())
	if err != nil && !errors.Is(err, feedcollect.ErrNeedsPermission) {
		t.Fatalf("denied test error %v, want nil or ErrNeedsPermission", err)
	}
	if len(checks) == 0 || checks[0].Name != action || checks[0].OK || checks[0].Permission != action {
		t.Fatalf("denied checks %+v, want %s failed naming the permission", checks, action)
	}
	if n := len(denied.calls); n != 1 {
		t.Errorf("test made %d aws calls, want the first read action once", n)
	}
}

type awAlarmItem struct {
	Name, Old, New string
	At             time.Time
}

func awAlarmHistory(items []awAlarmItem, next string) []byte {
	rows := make([]map[string]any, 0, len(items))
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		data := awJSON(map[string]any{
			"version":  "1.0",
			"oldState": map[string]any{"stateValue": it.Old, "stateReason": "was " + it.Old},
			"newState": map[string]any{"stateValue": it.New, "stateReason": "Threshold Crossed: 1 datapoint [12.0] was greater than the threshold (5.0)."},
		})
		rows = append(rows, map[string]any{
			"AlarmName": it.Name, "AlarmType": "MetricAlarm", "Timestamp": awTime(it.At),
			"HistoryItemType": "StateUpdate", "HistorySummary": fmt.Sprintf("Alarm updated from %s to %s", it.Old, it.New),
			"HistoryData": string(data),
		})
	}
	out := map[string]any{"AlarmHistoryItems": rows}
	if next != "" {
		out["NextToken"] = next
	}
	return awJSON(out)
}

func awAlarmItems() []awAlarmItem {
	return []awAlarmItem{
		{"api-5xx", "OK", "ALARM", aw0.Add(-50 * time.Minute)},
		{"api-latency", "OK", "INSUFFICIENT_DATA", aw0.Add(-40 * time.Minute)},
		{"db-cpu", "OK", "ALARM", aw0.Add(-30 * time.Minute)},
		{"api-5xx", "ALARM", "OK", aw0.Add(-20 * time.Minute)},
	}
}

func awAlarmAnswer(items []awAlarmItem) func(awCall) ([]byte, error) {
	if items == nil {
		items = awAlarmItems()
	}
	return func(c awCall) ([]byte, error) {
		if !c.has("cloudwatch", "describe-alarm-history") {
			return nil, fmt.Errorf("unexpected aws call %v", c.Args)
		}
		since, _ := awParseTime(c.arg("--start-date"))
		var keep []awAlarmItem
		for _, it := range items {
			if !it.At.Before(since) {
				keep = append(keep, it)
			}
		}
		return awAlarmHistory(keep, ""), nil
	}
}

func TestAWSAlarmsHistory(t *testing.T) {
	fake := &awFake{answer: awAlarmAnswer(nil)}
	now := aw0
	src := awBuild(t, awSub(domain.FeedKindAWSAlarms, feedsources.Scope{
		Regions: []string{"eu-west-1"},
		Alarms:  []feedsources.AlarmMap{{Prefix: "api-", Repo: "acme/api"}, {Prefix: "api-5xx", Repo: "acme/edge"}},
	}), awDeps(t, fake, &now))
	evs, _ := awPoll(t, src, map[string]string{})

	calls := fake.matching("cloudwatch", "describe-alarm-history")
	if len(calls) == 0 {
		t.Fatal("no describe-alarm-history call")
	}
	if calls[0].arg("--history-item-type") != "StateUpdate" {
		t.Errorf("history item type %q, want StateUpdate", calls[0].arg("--history-item-type"))
	}
	start, ok := awParseTime(calls[0].arg("--start-date"))
	if !ok || start.Before(aw0.Add(-feedcollect.FirstPollWindow-time.Minute)) || start.After(aw0) {
		t.Errorf("first --start-date %q, want within the first-poll window", calls[0].arg("--start-date"))
	}

	type want struct{ kind, title, repo string }
	wants := []want{
		{"alarm.ALARM", "api-5xx OK → ALARM", "acme/edge"},
		{"alarm.INSUFFICIENT_DATA", "api-latency OK → INSUFFICIENT_DATA", "acme/api"},
		{"alarm.OK", "api-5xx ALARM → OK", "acme/edge"},
	}
	if len(evs) != len(wants) {
		t.Fatalf("%d events, want %d (db-cpu matches no AlarmMap prefix)", len(evs), len(wants))
	}
	slices.SortFunc(evs, func(a, b domain.FeedEvent) int { return a.At.Compare(b.At) })
	exts := map[string]bool{}
	for i, w := range wants {
		ev := evs[i]
		name := strings.Fields(w.title)[0]
		if ev.Kind != w.kind || ev.Title != w.title {
			t.Errorf("event %d: kind %q title %q, want %q %q", i, ev.Kind, ev.Title, w.kind, w.title)
		}
		if got := awEntity(ev, domain.FeedEntityRepo); !slices.Equal(got, []string{w.repo}) {
			t.Errorf("event %d: repo %v, want %s (longest prefix)", i, got, w.repo)
		}
		if got := awEntity(ev, domain.FeedEntityAlarm); !slices.Equal(got, []string{"prod/eu-west-1/" + name}) {
			t.Errorf("event %d: alarm entities %v", i, got)
		}
		if !strings.HasPrefix(ev.ExternalID, "prod/eu-west-1/"+name+"/") || exts[ev.ExternalID] {
			t.Errorf("event %d: external id %q, want a distinct prod/eu-west-1/%s/<Timestamp>", i, ev.ExternalID, name)
		}
		exts[ev.ExternalID] = true
		if ev.ThreadKey != "alarm:prod/eu-west-1/"+name {
			t.Errorf("event %d: thread key %q", i, ev.ThreadKey)
		}
		if ev.Source != domain.FeedKindAWSAlarms || ev.Sub != "aws_alarms/prod" || ev.Account != "prod" || ev.Class != "direct" || ev.Urgent {
			t.Errorf("event %d: %+v", i, ev)
		}
	}
}

func TestAWSAlarmsAllWhenNoMap(t *testing.T) {
	fake := &awFake{answer: awAlarmAnswer(nil)}
	now := aw0
	src := awBuild(t, awSub(domain.FeedKindAWSAlarms, feedsources.Scope{Regions: []string{"eu-west-1"}}), awDeps(t, fake, &now))
	evs, _ := awPoll(t, src, map[string]string{})
	if len(evs) != 4 {
		t.Fatalf("%d events, want all 4 history items with no Alarms map", len(evs))
	}
	for _, ev := range evs {
		if r := awEntity(ev, domain.FeedEntityRepo); len(r) != 0 {
			t.Errorf("%s: repo %v with no Alarms map", ev.ExternalID, r)
		}
	}
}

func TestAWSAlarmsCursor(t *testing.T) {
	fake := &awFake{answer: awAlarmAnswer(nil)}
	now := aw0
	src := awBuild(t, awSub(domain.FeedKindAWSAlarms, feedsources.Scope{Regions: []string{"eu-west-1"}}), awDeps(t, fake, &now))
	first, next := awPoll(t, src, map[string]string{})
	seen := map[string]bool{}
	for _, ev := range first {
		seen[ev.ExternalID] = true
	}
	now = now.Add(5 * time.Minute)
	again, _ := awPoll(t, src, next)
	calls := fake.matching("describe-alarm-history")
	start, ok := awParseTime(calls[len(calls)-1].arg("--start-date"))
	newest := aw0.Add(-20 * time.Minute)
	if !ok || start.Before(newest.Truncate(time.Second)) {
		t.Errorf("second --start-date %q, want the cursor at the newest item (%s)", calls[len(calls)-1].arg("--start-date"), newest)
	}
	for _, ev := range again {
		if seen[ev.ExternalID] {
			t.Errorf("event %s returned again", ev.ExternalID)
		}
	}
}

// Every page answers with a NextToken: a poll reads at most 5 pages per
// scope item, returns what it has, runs under a 20 s deadline, and fails
// nothing.
func TestAWSPollCap(t *testing.T) {
	var (
		mu    sync.Mutex
		pages = map[string]int{}
	)
	fake := &awFake{answer: func(c awCall) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case c.has("cloudformation", "describe-stacks"):
			pages["stacks"]++
			return awJSON(map[string]any{"Stacks": []map[string]any{{"StackName": fmt.Sprintf("api-%d", pages["stacks"]), "StackStatus": "UPDATE_COMPLETE"}}, "NextToken": "more"}), nil
		case c.has("cloudformation", "describe-stack-events"):
			name := c.arg("--stack-name")
			pages[name]++
			n := pages[name]
			at := aw0.Add(-time.Duration(n) * time.Hour)
			return awStackEvents(name, []awStackEvent{{ID: fmt.Sprintf("%s-%d", name, n), Logical: name, Status: "UPDATE_COMPLETE", At: at}}, "more"), nil
		case c.has("cloudwatch", "describe-alarm-history"):
			pages["alarms"]++
			n := pages["alarms"]
			return awAlarmHistory([]awAlarmItem{{fmt.Sprintf("a-%d", n), "OK", "ALARM", aw0.Add(-time.Duration(n) * time.Hour)}}, "more"), nil
		}
		return nil, fmt.Errorf("unexpected aws call %v", c.Args)
	}}
	now := aw0
	for _, kind := range []domain.FeedSource{domain.FeedKindAWSStacks, domain.FeedKindAWSAlarms} {
		src := awBuild(t, awSub(kind, feedsources.Scope{Regions: []string{"eu-west-1"}}), awDeps(t, fake, &now))
		evs, _, err := src.Poll(context.Background(), map[string]string{})
		if err != nil {
			t.Fatalf("%s: poll error %v, want what it read", kind, err)
		}
		if len(evs) == 0 {
			t.Errorf("%s: no events from the pages it read", kind)
		}
	}
	mu.Lock()
	for item, n := range pages {
		if n > 5 {
			t.Errorf("%s: %d pages in one poll, want at most 5", item, n)
		}
	}
	mu.Unlock()
	for _, c := range fake.calls {
		if c.Deadline <= 0 || c.Deadline > 21*time.Second {
			t.Errorf("call %v had %v left on its context, want a deadline of at most 20 s", c.Args, c.Deadline)
		}
	}
}
