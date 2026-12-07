package feedcollect

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedsources"
	"github.com/bouwerp/aiman/internal/redact"
)

const (
	// MaxBodyBytes bounds an event body after redaction.
	MaxBodyBytes = 4 << 10
	// MaxEnrichmentBytes bounds an event's enrichment after redaction.
	MaxEnrichmentBytes = 8 << 10
	// maxTitleBytes bounds an event title.
	maxTitleBytes = 512
)

// finish is the last pipeline step every event passes before it is stored,
// whichever source made it: the kind, subscription id and account are the
// subscription's, and every free text field is redacted and cut.
func finish(ev domain.FeedEvent, sub feedsources.Subscription) domain.FeedEvent {
	ev.Source = sub.Kind
	ev.Sub = sub.ID
	ev.Account = sub.Account
	ev.Title = cut(oneLine(redactText(ev.Title)), maxTitleBytes)
	ev.Body = cut(redactText(ev.Body), MaxBodyBytes)
	ev.Enrichment = cut(redactText(ev.Enrichment), MaxEnrichmentBytes)
	return ev
}

// redactText runs redact.Lines over s line by line.
func redactText(s string) string {
	if s == "" {
		return s
	}
	lines, _ := redact.Lines(strings.Split(s, "\n"), nil)
	return strings.Join(lines, "\n")
}

// cut shortens s to at most n bytes on a rune boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for i := n; i > 0 && n-i < utf8.UTFMax; i-- {
		if utf8.RuneStart(s[i]) {
			return s[:i]
		}
	}
	return s[:n]
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// mergeEntities adds extra to the event's entities, skipping duplicates.
func mergeEntities(ev domain.FeedEvent, extra []domain.FeedEntity) domain.FeedEvent {
	if len(extra) == 0 {
		return ev
	}
	seen := make(map[domain.FeedEntity]bool, len(ev.Entities)+len(extra))
	out := make([]domain.FeedEntity, 0, len(ev.Entities)+len(extra))
	for _, e := range append(slices.Clone(ev.Entities), extra...) {
		if !seen[e] {
			seen[e] = true
			out = append(out, e)
		}
	}
	ev.Entities = out
	return ev
}
