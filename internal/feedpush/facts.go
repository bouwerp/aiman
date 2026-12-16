package feedpush

import (
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/domain"
)

// minFactRunes is the shortest new value kept as a fact.
const minFactRunes = 3

// Pushed is what one sent note carried.
type Pushed struct {
	Note   int64
	Events []int64
	Subs   []string // distinct, sorted
	Rules  []string // distinct, sorted
	Topics []string // the events' entity topics, distinct, sorted
	Facts  []string
}

// pushedOf describes a sent note from the hits it shows.
func pushedOf(note int64, shown []Hit) Pushed {
	p := Pushed{Note: note, Events: make([]int64, 0, len(shown))}
	events := make([]domain.FeedEvent, 0, len(shown))
	for _, h := range shown {
		p.Events = append(p.Events, h.Event.ID)
		events = append(events, h.Event)
		p.Subs = append(p.Subs, h.Event.Sub)
		rule := h.Rule
		if rule == "" {
			rule = RuleOf(h.Event)
		}
		p.Rules = append(p.Rules, rule)
		for _, e := range h.Event.Entities {
			p.Topics = append(p.Topics, e.Topic())
		}
	}
	p.Subs, p.Rules, p.Topics = sortedSet(p.Subs), sortedSet(p.Rules), sortedSet(p.Topics)
	p.Facts = NoteFacts(events)
	return p
}

func sortedSet(in []string) []string {
	out := slices.DeleteFunc(slices.Clone(in), func(s string) bool { return s == "" })
	slices.Sort(out)
	return slices.Compact(out)
}

// NoteFacts are the facts new in a note: each event id in decimal, then each
// event's new value (deduplicated, order kept). Entity values (issue key, PR,
// repo) are never facts.
func NoteFacts(events []domain.FeedEvent) []string {
	var out []string
	add := func(s string) {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, ev := range events {
		add(strconv.FormatInt(ev.ID, 10))
	}
	for _, ev := range events {
		if v := newValue(ev); utf8.RuneCountInString(v) >= minFactRunes {
			add(v)
		}
	}
	return out
}

// newValue is the value an event changed to, read from its kind and title.
func newValue(ev domain.FeedEvent) string {
	switch {
	case ev.Kind == "issue.status", strings.HasPrefix(ev.Kind, "alarm."):
		if i := strings.LastIndex(ev.Title, "→"); i >= 0 {
			return strings.TrimSpace(ev.Title[i+len("→"):])
		}
	case ev.Kind == "issue.assignee":
		if i := strings.Index(ev.Title, "assigned to "); i >= 0 {
			return strings.TrimSpace(ev.Title[i+len("assigned to "):])
		}
	case ev.Kind == "pr.review.approved":
		return "approved"
	case ev.Kind == "pr.review.changes_requested":
		return "changes requested"
	case ev.Kind == "pr.merged":
		return "merged"
	case ev.Kind == "pr.closed":
		return "closed"
	case strings.HasPrefix(ev.Kind, "stack."):
		return strings.TrimPrefix(ev.Kind, "stack.")
	}
	return ""
}
