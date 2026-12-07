//go:build acceptance_p7

// Acceptance tests for intel-feed P7 (docs/specs/intel-feed.md §10). Do not edit: the piece's child must make them pass.

package feedpush_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedpush"
)

var pushT0 = time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

func pushEv(id int64, kind, sub, title string, ents ...domain.FeedEntity) domain.FeedEvent {
	return domain.FeedEvent{
		ID: id, Source: domain.FeedSource(strings.SplitN(sub, "/", 2)[0]), Sub: sub, ExternalID: fmt.Sprint(id),
		At: pushT0.Add(time.Duration(id) * time.Minute), Kind: kind, Title: title, Entities: ents,
	}
}

func ent(kind domain.FeedEntityKind, v string) domain.FeedEntity {
	return domain.FeedEntity{Kind: kind, Value: v}
}

func allOn(string) bool { return true }

func hitIDs(hits []feedpush.Hit, session string) []int64 {
	var out []int64
	for _, h := range hits {
		if h.SessionID == session {
			out = append(out, h.Event.ID)
		}
	}
	slices.Sort(out)
	return out
}

func TestPushMatchRules(t *testing.T) {
	target := feedpush.Target{SessionID: "s1", IssueKey: "proj-12", PR: "acme/api#42", Repos: []string{"acme/api", "acme/web"}}
	cases := []struct {
		name string
		ev   domain.FeedEvent
		hit  bool
	}{
		{"issue status, key case differs", pushEv(1, "issue.status", "jira/wave", "PROJ-12 In Progress → Blocked", ent(domain.FeedEntityIssue, "PROJ-12")), true},
		{"issue assignee", pushEv(2, "issue.assignee", "jira/wave", "PROJ-12 assigned to Ann", ent(domain.FeedEntityIssue, "PROJ-12")), true},
		{"issue updated does not push", pushEv(3, "issue.updated", "jira/wave", "PROJ-12 updated: x", ent(domain.FeedEntityIssue, "PROJ-12")), false},
		{"issue created does not push", pushEv(4, "issue.created", "jira/wave", "PROJ-12 created: x", ent(domain.FeedEntityIssue, "PROJ-12")), false},
		{"other issue", pushEv(5, "issue.status", "jira/wave", "PROJ-13 To Do → Done", ent(domain.FeedEntityIssue, "PROJ-13")), false},
		{"pr approved", pushEv(6, "pr.review.approved", "github/notifications", "acme/api#42 approved", ent(domain.FeedEntityPR, "acme/api#42"), ent(domain.FeedEntityRepo, "acme/api")), true},
		{"pr changes requested", pushEv(7, "pr.review.changes_requested", "github/notifications", "changes", ent(domain.FeedEntityPR, "acme/api#42")), true},
		{"pr merged", pushEv(8, "pr.merged", "github/notifications", "merged", ent(domain.FeedEntityPR, "acme/api#42")), true},
		{"pr closed", pushEv(9, "pr.closed", "github/notifications", "closed", ent(domain.FeedEntityPR, "acme/api#42")), true},
		{"pr comment does not push", pushEv(10, "comment", "github/notifications", "comment", ent(domain.FeedEntityPR, "acme/api#42")), false},
		{"pr reopened does not push", pushEv(11, "pr.reopened", "github/notifications", "reopened", ent(domain.FeedEntityPR, "acme/api#42")), false},
		{"another pr", pushEv(12, "pr.merged", "github/notifications", "merged", ent(domain.FeedEntityPR, "acme/api#43")), false},
		{"stack rollback complete", pushEv(13, "stack.UPDATE_ROLLBACK_COMPLETE", "aws_stacks/prod", "api UPDATE_ROLLBACK_COMPLETE", ent(domain.FeedEntityStack, "prod/eu-west-1/api"), ent(domain.FeedEntityRepo, "acme/api")), true},
		{"stack create failed", pushEv(14, "stack.CREATE_FAILED", "aws_stacks/prod", "web CREATE_FAILED", ent(domain.FeedEntityRepo, "acme/web")), true},
		{"stack rollback failed", pushEv(15, "stack.UPDATE_ROLLBACK_FAILED", "aws_stacks/prod", "api UPDATE_ROLLBACK_FAILED", ent(domain.FeedEntityRepo, "acme/api")), true},
		{"stack update complete does not push", pushEv(16, "stack.UPDATE_COMPLETE", "aws_stacks/prod", "api UPDATE_COMPLETE", ent(domain.FeedEntityRepo, "acme/api")), false},
		{"stack failure on another repo", pushEv(17, "stack.CREATE_FAILED", "aws_stacks/prod", "x CREATE_FAILED", ent(domain.FeedEntityRepo, "acme/other")), false},
		{"alarm to ALARM", pushEv(18, "alarm.ALARM", "aws_alarms/prod", "api-5xx OK → ALARM", ent(domain.FeedEntityAlarm, "prod/eu-west-1/api-5xx"), ent(domain.FeedEntityRepo, "acme/api")), true},
		{"alarm to OK does not push", pushEv(19, "alarm.OK", "aws_alarms/prod", "api-5xx ALARM → OK", ent(domain.FeedEntityRepo, "acme/api")), false},
		{"meeting transcript never pushes", pushEv(20, "meeting.transcript", "meet/work", "Sprint sync transcript, 41 min", ent(domain.FeedEntityMeeting, "conferenceRecords/abc"), ent(domain.FeedEntityIssue, "PROJ-12")), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			hits := feedpush.Match([]domain.FeedEvent{c.ev}, []feedpush.Target{target}, allOn)
			if got := len(hits) == 1; got != c.hit {
				t.Fatalf("hits = %+v, want hit %v", hits, c.hit)
			}
			if c.hit && (hits[0].SessionID != "s1" || hits[0].Event.ID != c.ev.ID) {
				t.Fatalf("hit = %+v", hits[0])
			}
		})
	}
}

func TestPushMatchSkipsHiddenEndedAndPushOff(t *testing.T) {
	evs := []domain.FeedEvent{
		pushEv(1, "issue.status", "jira/wave", "PROJ-12 To Do → In Progress", ent(domain.FeedEntityIssue, "PROJ-12")),
		pushEv(2, "issue.status", "jira/quiet", "PROJ-12 In Progress → Blocked", ent(domain.FeedEntityIssue, "PROJ-12")),
	}
	targets := []feedpush.Target{
		{SessionID: "live", IssueKey: "PROJ-12"},
		{SessionID: "hidden", IssueKey: "PROJ-12", Hidden: true},
		{SessionID: "ended", IssueKey: "PROJ-12", Ended: true},
		{SessionID: "other", IssueKey: "PROJ-99"},
	}
	pushOn := func(sub string) bool { return sub != "jira/quiet" }
	hits := feedpush.Match(evs, targets, pushOn)
	if got := hitIDs(hits, "live"); !slices.Equal(got, []int64{1}) {
		t.Errorf("live hits = %v, want [1] (jira/quiet has push off)", got)
	}
	for _, s := range []string{"hidden", "ended", "other"} {
		if got := hitIDs(hits, s); len(got) != 0 {
			t.Errorf("%s got hits %v, want none", s, got)
		}
	}
}

func TestPushMatchOneEventManyTargets(t *testing.T) {
	ev := pushEv(7, "alarm.ALARM", "aws_alarms/prod", "api-5xx OK → ALARM", ent(domain.FeedEntityRepo, "acme/api"))
	targets := []feedpush.Target{{SessionID: "a", Repos: []string{"acme/api"}}, {SessionID: "b", Repos: []string{"acme/web", "acme/api"}}}
	hits := feedpush.Match([]domain.FeedEvent{ev}, targets, allOn)
	if len(hitIDs(hits, "a")) != 1 || len(hitIDs(hits, "b")) != 1 || len(hits) != 2 {
		t.Fatalf("hits = %+v, want one per target", hits)
	}
}

func hitsFor(session string, evs ...domain.FeedEvent) []feedpush.Hit {
	var out []feedpush.Hit
	for _, e := range evs {
		out = append(out, feedpush.Hit{SessionID: session, Event: e})
	}
	return out
}

func TestPushNoteVerbatim(t *testing.T) {
	hits := hitsFor("s1",
		pushEv(910, "issue.status", "jira/wave", "PROJ-12 To Do → In Progress"),
		pushEv(912, "issue.status", "jira/wave", "PROJ-12 In Progress → Blocked"),
		pushEv(911, "pr.review.approved", "github/notifications", "acme/api#42 approved by bob"),
	)
	want := "[aiman] feed: PROJ-12 In Progress → Blocked; acme/api#42 approved by bob; PROJ-12 To Do → In Progress. Details: aiman feed show 912, 911, 910."
	if got := feedpush.Note(hits); got != want {
		t.Fatalf("Note =\n%q\nwant\n%q", got, want)
	}
}

func TestPushNoteCapsFiveLines(t *testing.T) {
	var evs []domain.FeedEvent
	for i := int64(1); i <= 7; i++ {
		evs = append(evs, pushEv(i, "alarm.ALARM", "aws_alarms/prod", fmt.Sprintf("alarm-%d OK → ALARM", i)))
	}
	want := "[aiman] feed: alarm-7 OK → ALARM; alarm-6 OK → ALARM; alarm-5 OK → ALARM; alarm-4 OK → ALARM; alarm-3 OK → ALARM; and 2 more. Details: aiman feed show 7, 6, 5, 4, 3."
	if got := feedpush.Note(hitsFor("s1", evs...)); got != want {
		t.Fatalf("Note =\n%q\nwant\n%q", got, want)
	}
}

func TestPushNoteCleansTitles(t *testing.T) {
	dirty := pushEv(1, "issue.status", "jira/wave", "PROJ-12\x07  moved​   to\x1b Blocked")
	got := feedpush.Note(hitsFor("s1", dirty))
	if want := "[aiman] feed: PROJ-12 moved to Blocked. Details: aiman feed show 1."; got != want {
		t.Errorf("Note = %q, want %q", got, want)
	}

	long := pushEv(2, "issue.status", "jira/wave", strings.Repeat("é", 300))
	got = feedpush.Note(hitsFor("s1", long))
	line := strings.TrimSuffix(strings.TrimPrefix(got, "[aiman] feed: "), ". Details: aiman feed show 2.")
	if line == got || utf8.RuneCountInString(line) > 120 || !strings.HasPrefix(line, strings.Repeat("é", 100)) {
		t.Errorf("long title line = %q (%d runes), want at most 120 runes of the title", line, utf8.RuneCountInString(line))
	}
	if !utf8.ValidString(got) {
		t.Error("note is not valid UTF-8")
	}
}

type sendRec struct {
	session, text string
}

type pushRig struct {
	now   time.Time
	sent  []sendRec
	fail  error
	path  string
	recor []struct {
		session string
		ids     []int64
	}
}

func (r *pushRig) pusher() *feedpush.Pusher {
	return &feedpush.Pusher{
		Path:   r.path,
		MinGap: 30 * time.Minute,
		Send: func(_ context.Context, session, text string) error {
			if r.fail != nil {
				return r.fail
			}
			r.sent = append(r.sent, sendRec{session, text})
			return nil
		},
		Record: func(_ context.Context, session string, ids []int64) error {
			r.recor = append(r.recor, struct {
				session string
				ids     []int64
			}{session, ids})
			return nil
		},
		Now: func() time.Time { return r.now },
	}
}

func newPushRig(t *testing.T) *pushRig {
	return &pushRig{now: pushT0, path: filepath.Join(t.TempDir(), "push.json")}
}

func TestPushStepJoinsHitsIntoOneNote(t *testing.T) {
	r := newPushRig(t)
	p := r.pusher()
	hits := append(hitsFor("s1",
		pushEv(1, "issue.status", "jira/wave", "PROJ-12 To Do → In Progress"),
		pushEv(2, "pr.merged", "github/notifications", "acme/api#42 merged")),
		hitsFor("s2", pushEv(3, "alarm.ALARM", "aws_alarms/prod", "api-5xx OK → ALARM"))...)
	n, err := p.Step(context.Background(), hits)
	if err != nil || n != 2 {
		t.Fatalf("Step = %d, %v; want 2 notes", n, err)
	}
	bySession := map[string]string{}
	for _, s := range r.sent {
		if _, dup := bySession[s.session]; dup {
			t.Fatalf("two notes for %s in one step", s.session)
		}
		bySession[s.session] = s.text
	}
	if want := "[aiman] feed: acme/api#42 merged; PROJ-12 To Do → In Progress. Details: aiman feed show 2, 1."; bySession["s1"] != want {
		t.Errorf("s1 note = %q, want %q", bySession["s1"], want)
	}
	if !strings.Contains(bySession["s2"], "api-5xx OK → ALARM") {
		t.Errorf("s2 note = %q", bySession["s2"])
	}
	var s1IDs []int64
	for _, rec := range r.recor {
		if rec.session == "s1" {
			s1IDs = append(s1IDs, rec.ids...)
		}
	}
	slices.Sort(s1IDs)
	if !slices.Equal(s1IDs, []int64{1, 2}) {
		t.Errorf("recorded ids for s1 = %v, want [1 2]", s1IDs)
	}
}

func TestPushStepRateLimitKeepsHits(t *testing.T) {
	r := newPushRig(t)
	ctx := context.Background()
	if n, err := r.pusher().Step(ctx, hitsFor("s1", pushEv(1, "issue.status", "jira/wave", "first"))); err != nil || n != 1 {
		t.Fatalf("first step = %d, %v", n, err)
	}

	// Ten minutes later a new hit waits: the last note is under MinGap old.
	// A new Pusher reads last_sent from Path.
	r.now = pushT0.Add(10 * time.Minute)
	p := r.pusher()
	if n, err := p.Step(ctx, hitsFor("s1", pushEv(2, "issue.status", "jira/wave", "second"))); err != nil || n != 0 {
		t.Fatalf("step inside the gap = %d, %v; want 0", n, err)
	}
	r.now = pushT0.Add(20 * time.Minute)
	if n, _ := p.Step(ctx, hitsFor("s1", pushEv(3, "issue.status", "jira/wave", "third"))); n != 0 {
		t.Fatalf("second step inside the gap sent %d", n)
	}

	// Past the gap the kept hits go out as one note, with no new hit.
	r.now = pushT0.Add(31 * time.Minute)
	if n, err := p.Step(ctx, nil); err != nil || n != 1 {
		t.Fatalf("step past the gap = %d, %v; want 1", n, err)
	}
	last := r.sent[len(r.sent)-1].text
	if want := "[aiman] feed: third; second. Details: aiman feed show 3, 2."; last != want {
		t.Errorf("joined note = %q, want %q", last, want)
	}
	if len(r.sent) != 2 {
		t.Errorf("sent %d notes, want 2", len(r.sent))
	}
}

func TestPushStatePersistsLastSent(t *testing.T) {
	r := newPushRig(t)
	if _, err := r.pusher().Step(context.Background(), hitsFor("s1", pushEv(1, "issue.status", "jira/wave", "x"))); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	var st struct {
		HighWater int64             `json:"high_water"`
		LastSent  map[string]string `json:"last_sent"`
	}
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatalf("push.json %s: %v", raw, err)
	}
	at, err := time.Parse(time.RFC3339, st.LastSent["s1"])
	if err != nil || !at.Equal(pushT0) {
		t.Fatalf("last_sent[s1] = %q, want %s in RFC 3339", st.LastSent["s1"], pushT0.Format(time.RFC3339))
	}
}

func TestPushStepSendFailureRetries(t *testing.T) {
	r := newPushRig(t)
	p := r.pusher()
	r.fail = errors.New("steerer down")
	if n, _ := p.Step(context.Background(), hitsFor("s1", pushEv(1, "issue.status", "jira/wave", "x"))); n != 0 {
		t.Fatalf("a failed send counted %d", n)
	}
	if len(r.recor) != 0 {
		t.Fatal("a failed send was recorded on the ledger")
	}
	r.fail = nil
	r.now = pushT0.Add(time.Minute)
	if n, err := p.Step(context.Background(), nil); err != nil || n != 1 {
		t.Fatalf("retry = %d, %v; want the kept hit sent, not held by MinGap", n, err)
	}
}
