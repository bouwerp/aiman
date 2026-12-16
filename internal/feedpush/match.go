package feedpush

import (
	"slices"
	"strings"

	"github.com/bouwerp/aiman/internal/domain"
)

// Target is a session an event may concern.
type Target struct {
	SessionID string
	IssueKey  string
	PR        string   // "owner/name#n" from ciwatch, empty when none
	Repos     []string // RepoName and workspace members, lower case
	Hidden    bool
	Ended     bool
}

// Hit is one event that concerns one session.
type Hit struct {
	SessionID string
	Event     domain.FeedEvent
	Rule      string // the match rule, RuleOf(Event)
}

// RuleOf names the match rule an event hit: its kind, except every pushed
// stack.* kind is "stack.failed".
func RuleOf(ev domain.FeedEvent) string {
	if strings.HasPrefix(ev.Kind, "stack.") {
		return "stack.failed"
	}
	return ev.Kind
}

// Match returns the hits of events for targets. pushOn reports a
// subscription's push switch. It reads only kinds and entities, never text.
func Match(events []domain.FeedEvent, targets []Target, pushOn func(sub string) bool) []Hit {
	var hits []Hit
	for _, ev := range events {
		if pushOn != nil && !pushOn(ev.Sub) {
			continue
		}
		for _, t := range targets {
			if t.Hidden || t.Ended {
				continue
			}
			if matches(ev, t) {
				hits = append(hits, Hit{SessionID: t.SessionID, Event: ev, Rule: RuleOf(ev)})
			}
		}
	}
	return hits
}

func matches(ev domain.FeedEvent, t Target) bool {
	switch {
	case ev.Kind == "issue.status" || ev.Kind == "issue.assignee":
		return t.IssueKey != "" && hasEntity(ev, domain.FeedEntityIssue, func(v string) bool { return strings.EqualFold(v, t.IssueKey) })
	case ev.Kind == "pr.review.approved", ev.Kind == "pr.review.changes_requested", ev.Kind == "pr.merged", ev.Kind == "pr.closed":
		return t.PR != "" && hasEntity(ev, domain.FeedEntityPR, func(v string) bool { return strings.EqualFold(v, t.PR) })
	case strings.HasPrefix(ev.Kind, "stack."):
		status := strings.TrimPrefix(ev.Kind, "stack.")
		if !strings.HasSuffix(status, "_FAILED") && !strings.HasSuffix(status, "ROLLBACK_COMPLETE") {
			return false
		}
		return repoIn(ev, t)
	case ev.Kind == "alarm.ALARM":
		return repoIn(ev, t)
	}
	return false
}

func repoIn(ev domain.FeedEvent, t Target) bool {
	return hasEntity(ev, domain.FeedEntityRepo, func(v string) bool {
		return slices.Contains(t.Repos, strings.ToLower(v))
	})
}

func hasEntity(ev domain.FeedEvent, kind domain.FeedEntityKind, ok func(string) bool) bool {
	for _, e := range ev.Entities {
		if e.Kind == kind && ok(e.Value) {
			return true
		}
	}
	return false
}
