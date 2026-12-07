//go:build acceptance_p5

// Acceptance tests for intel-feed P5 (docs/specs/intel-feed.md §6.2). Do not edit: the piece's child must make them pass.

package feedcollect_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedcollect"
	"github.com/bouwerp/aiman/internal/feedsources"
)

var gp0 = time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

// gpPR is a pull request as the fake gh answers it.
type gpPR struct {
	State    string // open, closed
	MergedAt string // RFC 3339, empty when not merged
	Author   string
	Reviews  []gpReview
	Fail     bool // every read of this PR fails
}

type gpReview struct {
	ID          int
	User, State string
	At          time.Time
}

// gpGH is the host's gh: notifications (gh api --include), and each PR's
// read, files and reviews. Any other call fails.
type gpGH struct {
	mu    sync.Mutex
	notes []map[string]any
	prs   map[string]*gpPR // "owner/name#n", lower case
	calls []string
}

func (g *gpGH) run(_ context.Context, args ...string) ([]byte, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	joined := strings.Join(args, " ")
	g.calls = append(g.calls, joined)
	if strings.Contains(joined, "notifications") {
		b, _ := json.Marshal(g.notes)
		return []byte("HTTP/2.0 200 OK\r\nContent-Type: application/json\r\nEtag: W/\"n1\"\r\n\r\n" + string(b)), nil
	}
	low := strings.ToLower(joined)
	for key, pr := range g.prs {
		repo, num, _ := strings.Cut(key, "#")
		base := "repos/" + repo + "/pulls/" + num
		if !strings.Contains(low, base) {
			continue
		}
		if pr.Fail {
			return nil, fmt.Errorf("gh: HTTP 502")
		}
		switch {
		case strings.Contains(low, base+"/reviews"):
			var rows []map[string]any
			for _, r := range pr.Reviews {
				rows = append(rows, map[string]any{"id": r.ID, "user": map[string]any{"login": r.User}, "state": r.State, "submitted_at": r.At.Format(time.RFC3339)})
			}
			b, _ := json.Marshal(rows)
			if rows == nil {
				b = []byte("[]")
			}
			return b, nil
		case strings.Contains(low, base+"/files"):
			return []byte(`[{"filename":"cmd/main.go"}]`), nil
		default:
			var merged any
			if pr.MergedAt != "" {
				merged = pr.MergedAt
			}
			b, _ := json.Marshal(map[string]any{
				"title": "Settler threshold", "body": "Moves the redemption threshold.", "state": pr.State,
				"merged_at": merged, "user": map[string]any{"login": pr.Author},
				"html_url": "https://github.com/" + repo + "/pull/" + num,
			})
			return b, nil
		}
	}
	return nil, fmt.Errorf("unexpected gh call %q", joined)
}

func (g *gpGH) setNotes(notes ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.notes = notes
}

func (g *gpGH) saw(part string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, c := range g.calls {
		if strings.Contains(strings.ToLower(c), part) {
			return true
		}
	}
	return false
}

func gpNote(id, reason, repo string, number int, updated time.Time) map[string]any {
	return map[string]any{
		"id": id, "unread": true, "reason": reason, "updated_at": updated.Format(time.RFC3339),
		"subject": map[string]any{
			"title": "Settler threshold", "type": "PullRequest",
			"url": fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d", repo, number),
		},
		"repository": map[string]any{"full_name": repo, "html_url": "https://github.com/" + repo},
	}
}

func gpSub(repos ...string) feedsources.Subscription {
	return feedsources.Subscription{
		ID: "github/notifications", Kind: domain.FeedKindGitHub, Name: "notifications", Account: "github.com",
		Enabled: true, Scope: feedsources.Scope{Repos: repos},
	}
}

func gpBuild(t *testing.T, gh *gpGH, sub feedsources.Subscription) feedcollect.Source {
	t.Helper()
	now := gp0.Add(time.Hour)
	d := feedcollect.Deps{
		Home: t.TempDir(),
		GH:   gh.run,
		Now:  func() time.Time { return now },
		Log:  func(string, ...any) {},
	}
	srcs, errs := feedcollect.SourcesFromConfig([]feedsources.Subscription{sub}, d)
	if err := errs[sub.ID]; err != nil {
		t.Fatalf("build: %v", err)
	}
	if len(srcs) != 1 {
		t.Fatalf("built %d sources, want 1", len(srcs))
	}
	return srcs[0]
}

func gpPoll(t *testing.T, src feedcollect.Source, cursors map[string]string) ([]domain.FeedEvent, map[string]string) {
	t.Helper()
	evs, next, err := src.Poll(context.Background(), cursors)
	if err != nil {
		t.Fatalf("poll: %v", err)
	}
	if next == nil {
		next = map[string]string{}
	}
	return evs, next
}

func gpOne(t *testing.T, evs []domain.FeedEvent) domain.FeedEvent {
	t.Helper()
	if len(evs) != 1 {
		t.Fatalf("%d events, want 1", len(evs))
	}
	return evs[0]
}

func gpHas(ev domain.FeedEvent, kind domain.FeedEntityKind, value string) bool {
	return slices.Contains(ev.Entities, domain.FeedEntity{Kind: kind, Value: value})
}

func TestGitHubEnrichFields(t *testing.T) {
	gh := &gpGH{prs: map[string]*gpPR{"acme/widgets#42": {State: "open", Author: "ana"}}}
	gh.setNotes(gpNote("901", "review_requested", "Acme/Widgets", 42, gp0))
	evs, _ := gpPoll(t, gpBuild(t, gh, gpSub()), map[string]string{})
	ev := gpOne(t, evs)

	if ev.Kind != "review_requested" {
		t.Errorf("kind %q, want the notification reason", ev.Kind)
	}
	if ev.ExternalID != "901@"+gp0.Format(time.RFC3339) {
		t.Errorf("external id %q", ev.ExternalID)
	}
	if ev.Source != domain.FeedKindGitHub || ev.Sub != "github/notifications" || ev.Account != "github.com" {
		t.Errorf("source %q sub %q account %q", ev.Source, ev.Sub, ev.Account)
	}
	if !gpHas(ev, domain.FeedEntityPR, "acme/widgets#42") || !gpHas(ev, domain.FeedEntityRepo, "acme/widgets") {
		t.Errorf("entities %v, want pr acme/widgets#42 and repo acme/widgets (lower case)", ev.Entities)
	}
	if ev.Actor == "" || !gpHas(ev, domain.FeedEntityPerson, "github:"+ev.Actor) {
		t.Errorf("actor %q entities %v, want a person github:<actor>", ev.Actor, ev.Entities)
	}
	if !strings.Contains(ev.Enrichment, "Moves the redemption threshold.") {
		t.Errorf("enrichment %q lacks the PR body", ev.Enrichment)
	}
	if !gh.saw("repos/acme/widgets/pulls/42/reviews") {
		t.Error("enrichment did not read the PR's reviews")
	}
}

func TestGitHubEnrichReviewKinds(t *testing.T) {
	pr := &gpPR{State: "open", Author: "ana", Reviews: []gpReview{{ID: 1, User: "bo", State: "APPROVED", At: gp0.Add(-5 * time.Minute)}}}
	gh := &gpGH{prs: map[string]*gpPR{"acme/widgets#42": pr}}
	src := gpBuild(t, gh, gpSub())

	gh.setNotes(gpNote("901", "review_requested", "acme/widgets", 42, gp0))
	evs, cursors := gpPoll(t, src, map[string]string{})
	if ev := gpOne(t, evs); ev.Kind != "pr.review.approved" {
		t.Errorf("newest review APPROVED: kind %q, want pr.review.approved", ev.Kind)
	}

	// A later comment: the same approval is not newer than the last event.
	gh.setNotes(gpNote("902", "comment", "acme/widgets", 42, gp0.Add(30*time.Minute)))
	evs, cursors = gpPoll(t, src, cursors)
	if ev := gpOne(t, evs); ev.Kind != "comment" {
		t.Errorf("old approval: kind %q, want the reason comment", ev.Kind)
	}

	pr.Reviews = append(pr.Reviews, gpReview{ID: 2, User: "cy", State: "CHANGES_REQUESTED", At: gp0.Add(45 * time.Minute)})
	gh.setNotes(gpNote("903", "comment", "acme/widgets", 42, gp0.Add(50*time.Minute)))
	evs, _ = gpPoll(t, src, cursors)
	if ev := gpOne(t, evs); ev.Kind != "pr.review.changes_requested" {
		t.Errorf("newest review CHANGES_REQUESTED: kind %q, want pr.review.changes_requested", ev.Kind)
	}
}

func TestGitHubEnrichStateKinds(t *testing.T) {
	merged := &gpPR{State: "closed", MergedAt: gp0.Add(-time.Minute).Format(time.RFC3339), Author: "ana"}
	closed := &gpPR{State: "closed", Author: "ana"}
	gh := &gpGH{prs: map[string]*gpPR{"acme/widgets#43": merged, "acme/widgets#44": closed}}
	src := gpBuild(t, gh, gpSub())

	gh.setNotes(gpNote("911", "comment", "acme/widgets", 43, gp0), gpNote("912", "comment", "acme/widgets", 44, gp0.Add(time.Second)))
	evs, cursors := gpPoll(t, src, map[string]string{})
	kinds := map[string]string{}
	for _, ev := range evs {
		for _, e := range ev.Entities {
			if e.Kind == domain.FeedEntityPR {
				kinds[e.Value] = ev.Kind
			}
		}
	}
	if kinds["acme/widgets#43"] != "pr.merged" || kinds["acme/widgets#44"] != "pr.closed" {
		t.Fatalf("kinds %v, want #43 pr.merged and #44 pr.closed", kinds)
	}

	closed.State = "open"
	gh.setNotes(gpNote("913", "comment", "acme/widgets", 44, gp0.Add(20*time.Minute)))
	evs, cursors = gpPoll(t, src, cursors)
	if ev := gpOne(t, evs); ev.Kind != "pr.reopened" {
		t.Errorf("open after a closed event: kind %q, want pr.reopened", ev.Kind)
	}

	gh.setNotes(gpNote("914", "comment", "acme/widgets", 44, gp0.Add(40*time.Minute)))
	evs, _ = gpPoll(t, src, cursors)
	if ev := gpOne(t, evs); ev.Kind != "comment" {
		t.Errorf("still open: kind %q, want the reason comment", ev.Kind)
	}
}

func TestGitHubEnrichRepoAllowList(t *testing.T) {
	gh := &gpGH{prs: map[string]*gpPR{
		"acme/widgets#42": {State: "open", Author: "ana"},
		"other/thing#5":   {State: "open", Author: "ana"},
	}}
	gh.setNotes(gpNote("921", "mention", "acme/widgets", 42, gp0), gpNote("922", "mention", "other/thing", 5, gp0.Add(time.Second)))

	evs, _ := gpPoll(t, gpBuild(t, gh, gpSub("Acme/Widgets")), map[string]string{})
	if ev := gpOne(t, evs); !gpHas(ev, domain.FeedEntityRepo, "acme/widgets") {
		t.Errorf("allow list acme/widgets kept %v", ev.Entities)
	}
	evs, _ = gpPoll(t, gpBuild(t, gh, gpSub()), map[string]string{})
	if len(evs) != 2 {
		t.Errorf("no allow list: %d events, want both", len(evs))
	}
}

// Enrichment is best effort: a failed PR read keeps the event with the
// notification reason.
func TestGitHubEnrichFailedRead(t *testing.T) {
	gh := &gpGH{prs: map[string]*gpPR{"acme/widgets#42": {Fail: true}}}
	gh.setNotes(gpNote("931", "review_requested", "acme/widgets", 42, gp0))
	evs, _ := gpPoll(t, gpBuild(t, gh, gpSub()), map[string]string{})
	ev := gpOne(t, evs)
	if ev.Kind != "review_requested" || !gpHas(ev, domain.FeedEntityPR, "acme/widgets#42") {
		t.Errorf("event %+v, want the reason and the pr entity", ev)
	}
}
