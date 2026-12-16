//go:build acceptance_fs4

// Acceptance tests for feed-stats P4 (docs/specs/feed-stats.md §7). Do not edit: the piece's child must make them pass.

package feedpush_test

import (
	"context"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedpush"
)

var qT0 = time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)

type quietRig struct {
	p        *feedpush.Pusher
	now      time.Time
	outcomes []feedpush.RuleOutcome
	sent     []string
	quieted  []string
}

func newQuietRig(t *testing.T, path string) *quietRig {
	t.Helper()
	if path == "" {
		path = filepath.Join(t.TempDir(), "push.json")
	}
	r := &quietRig{now: qT0}
	r.p = &feedpush.Pusher{
		Path: path,
		Now:  func() time.Time { return r.now },
		Send: func(_ context.Context, sessionID, text string) error {
			r.sent = append(r.sent, sessionID+": "+text)
			return nil
		},
		Outcomes: func(_ context.Context, since time.Time) ([]feedpush.RuleOutcome, error) {
			var out []feedpush.RuleOutcome
			for _, o := range r.outcomes {
				if !o.At.Before(since) {
					out = append(out, o)
				}
			}
			return out, nil
		},
		OnQuiet: func(_ context.Context, sub, rule string, rated int) {
			r.quieted = append(r.quieted, sub+"|"+rule+"|"+strconv.Itoa(rated))
		},
	}
	return r
}

func (r *quietRig) add(n int, sub, rule, outcome string, at time.Time) {
	for range n {
		r.outcomes = append(r.outcomes, feedpush.RuleOutcome{Sub: sub, Rule: rule, At: at, Outcome: outcome})
	}
}

var issueTarget = feedpush.Target{SessionID: "s1", IssueKey: "PROJ-12", PR: "acme/api#42"}

func issueHit(id int64) []feedpush.Hit {
	return feedpush.Match([]domain.FeedEvent{pushEv(id, "issue.status", "jira/wave", "PROJ-12 To Do → Blocked", ent(domain.FeedEntityIssue, "PROJ-12"))}, []feedpush.Target{issueTarget}, allOn)
}

func prHit(id int64) []feedpush.Hit {
	return feedpush.Match([]domain.FeedEvent{pushEv(id, "pr.merged", "github/notifications", "acme/api#42 merged", ent(domain.FeedEntityPR, "acme/api#42"))}, []feedpush.Target{issueTarget}, allOn)
}

func TestPushQuietAfterTenIgnored(t *testing.T) {
	r := newQuietRig(t, "")
	r.add(10, "jira/wave", "issue.status", feedpush.OutcomeIgnored, qT0.Add(-24*time.Hour))
	n, err := r.p.Step(context.Background(), append(issueHit(100), prHit(101)...))
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || len(r.sent) != 1 {
		t.Fatalf("sent = %q, want one note", r.sent)
	}
	if want := "aiman feed show 101."; !strings.Contains(r.sent[0], want) || strings.Contains(r.sent[0], "100") {
		t.Errorf("note = %q, want only the live rule's event", r.sent[0])
	}
	if !slices.Equal(r.quieted, []string{"jira/wave|issue.status|10"}) {
		t.Errorf("OnQuiet calls = %v", r.quieted)
	}
	if got := r.p.Quiet(); !slices.Equal(got, []string{"jira/wave|issue.status"}) {
		t.Errorf("Quiet() = %v", got)
	}
	r.now = r.now.Add(time.Hour)
	if _, err := r.p.Step(context.Background(), issueHit(102)); err != nil {
		t.Fatal(err)
	}
	if len(r.sent) != 1 || len(r.quieted) != 1 {
		t.Errorf("after a second step: sent %q, quieted %v; want nothing new", r.sent, r.quieted)
	}
}

func TestPushQuietThresholds(t *testing.T) {
	day := 24 * time.Hour
	cases := []struct {
		name  string
		setup func(r *quietRig)
		quiet bool
	}{
		{"nine ignored", func(r *quietRig) { r.add(9, "jira/wave", "issue.status", feedpush.OutcomeIgnored, qT0.Add(-day)) }, false},
		{"ten referenced", func(r *quietRig) { r.add(10, "jira/wave", "issue.status", feedpush.OutcomeReferenced, qT0.Add(-day)) }, true},
		{"ten rated, one opened", func(r *quietRig) {
			r.add(9, "jira/wave", "issue.status", feedpush.OutcomeIgnored, qT0.Add(-day))
			r.add(1, "jira/wave", "issue.status", feedpush.OutcomeOpened, qT0.Add(-day))
		}, false},
		{"unknown and undelivered are not rated", func(r *quietRig) {
			r.add(9, "jira/wave", "issue.status", feedpush.OutcomeIgnored, qT0.Add(-day))
			r.add(5, "jira/wave", "issue.status", feedpush.OutcomeUnknown, qT0.Add(-day))
			r.add(5, "jira/wave", "issue.status", feedpush.OutcomeUndelivered, qT0.Add(-day))
		}, false},
		{"older than fourteen days do not count", func(r *quietRig) {
			r.add(6, "jira/wave", "issue.status", feedpush.OutcomeIgnored, qT0.Add(-day))
			r.add(6, "jira/wave", "issue.status", feedpush.OutcomeIgnored, qT0.Add(-15*day))
		}, false},
		{"another rule's ignores do not count", func(r *quietRig) {
			r.add(9, "jira/wave", "issue.status", feedpush.OutcomeIgnored, qT0.Add(-day))
			r.add(9, "jira/wave", "issue.assignee", feedpush.OutcomeIgnored, qT0.Add(-day))
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newQuietRig(t, "")
			c.setup(r)
			if _, err := r.p.Step(context.Background(), issueHit(100)); err != nil {
				t.Fatal(err)
			}
			if quiet := len(r.sent) == 0; quiet != c.quiet {
				t.Errorf("sent %q, quiet %v; want quiet %v", r.sent, quiet, c.quiet)
			}
		})
	}
	if feedpush.QuietMinRated != 10 || feedpush.QuietWindow != 14*day {
		t.Errorf("thresholds = %d, %v", feedpush.QuietMinRated, feedpush.QuietWindow)
	}
}

// A quiet rule pushes again after fourteen days, and the pushes before its
// quiet do not quiet it again.
func TestPushQuietExpires(t *testing.T) {
	r := newQuietRig(t, "")
	r.add(10, "jira/wave", "issue.status", feedpush.OutcomeIgnored, qT0.Add(-time.Hour))
	if _, err := r.p.Step(context.Background(), issueHit(100)); err != nil {
		t.Fatal(err)
	}
	if len(r.sent) != 0 {
		t.Fatalf("sent %q while quiet", r.sent)
	}
	// Rows of pushes from before the quiet ended never count again.
	r.now = qT0.Add(feedpush.QuietWindow - time.Hour)
	r.add(10, "jira/wave", "issue.status", feedpush.OutcomeIgnored, qT0.Add(time.Hour))
	if _, err := r.p.Step(context.Background(), issueHit(101)); err != nil {
		t.Fatal(err)
	}
	if len(r.sent) != 0 {
		t.Fatalf("sent %q before fourteen days", r.sent)
	}
	r.now = qT0.Add(feedpush.QuietWindow + time.Minute)
	if _, err := r.p.Step(context.Background(), issueHit(102)); err != nil {
		t.Fatal(err)
	}
	if len(r.sent) != 1 || len(r.p.Quiet()) != 0 || len(r.quieted) != 1 {
		t.Errorf("after fourteen days: sent %q, quiet %v, OnQuiet %v; want it pushing again", r.sent, r.p.Quiet(), r.quieted)
	}
}

// Unquiet ends a subscription's quiet rules at once and resets their count.
func TestPushQuietUnquiet(t *testing.T) {
	r := newQuietRig(t, "")
	r.add(10, "jira/wave", "issue.status", feedpush.OutcomeIgnored, qT0.Add(-time.Hour))
	if _, err := r.p.Step(context.Background(), issueHit(100)); err != nil {
		t.Fatal(err)
	}
	if err := r.p.Unquiet("jira/wave"); err != nil {
		t.Fatal(err)
	}
	if got := r.p.Quiet(); len(got) != 0 {
		t.Fatalf("Quiet() after Unquiet = %v", got)
	}
	r.now = r.now.Add(time.Minute)
	if _, err := r.p.Step(context.Background(), issueHit(101)); err != nil {
		t.Fatal(err)
	}
	if len(r.sent) != 1 || len(r.quieted) != 1 {
		t.Errorf("after Unquiet: sent %q, OnQuiet %v; want a push and no new quiet", r.sent, r.quieted)
	}
}

// Quiet state survives a restart through push.json.
func TestPushQuietPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "push.json")
	r := newQuietRig(t, path)
	r.add(10, "jira/wave", "issue.status", feedpush.OutcomeIgnored, qT0.Add(-time.Hour))
	if _, err := r.p.Step(context.Background(), issueHit(100)); err != nil {
		t.Fatal(err)
	}
	r2 := newQuietRig(t, path)
	r2.now = qT0.Add(time.Hour)
	if got := r2.p.Quiet(); !slices.Equal(got, []string{"jira/wave|issue.status"}) {
		t.Fatalf("Quiet() after a restart = %v", got)
	}
	if _, err := r2.p.Step(context.Background(), issueHit(101)); err != nil {
		t.Fatal(err)
	}
	if len(r2.sent) != 0 {
		t.Errorf("sent %q after a restart while quiet", r2.sent)
	}
}

// Without Outcomes nothing is ever quiet.
func TestPushQuietOffWithoutOutcomes(t *testing.T) {
	r := newQuietRig(t, "")
	r.p.Outcomes = nil
	r.add(20, "jira/wave", "issue.status", feedpush.OutcomeIgnored, qT0.Add(-time.Hour))
	if _, err := r.p.Step(context.Background(), issueHit(100)); err != nil {
		t.Fatal(err)
	}
	if len(r.sent) != 1 {
		t.Errorf("sent %q, want a push with quiet off", r.sent)
	}
}
