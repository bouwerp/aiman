package feedcollect

import (
	"regexp"
	"strings"

	"github.com/bouwerp/aiman/internal/domain"
)

// maxEntitiesPerEvent bounds what ExtractEntities returns.
const maxEntitiesPerEvent = 32

var (
	entPRURLRe   = regexp.MustCompile(`github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)/pull/([0-9]+)`)
	entPRShortRe = regexp.MustCompile(`(?:^|[^A-Za-z0-9_./-])([A-Za-z0-9][A-Za-z0-9_.-]*)/([A-Za-z0-9_.-]+)#([0-9]+)`)
	entRepoURLRe = regexp.MustCompile(`github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)`)
	entIssueRe   = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}-[1-9][0-9]{0,6}\b`)
)

// entNotRepoOwner are github.com path roots that are not an owner.
var entNotRepoOwner = map[string]bool{
	"orgs": true, "settings": true, "notifications": true, "marketplace": true,
	"topics": true, "sponsors": true, "features": true, "login": true, "new": true,
	"explore": true, "pulls": true, "issues": true, "search": true, "users": true,
}

// entNotIssuePrefix are prefixes that look like issue keys but are not.
var entNotIssuePrefix = map[string]bool{
	"UTF": true, "SHA": true, "ISO": true, "RFC": true, "CVE": true,
	"HTTP": true, "TLS": true, "AES": true, "UTC": true, "GMT": true,
}

func init() { RegisterExtractor(ExtractEntities) }

// ExtractEntities finds entities in an event's title, body, enrichment and
// URL: pull requests and their repos, repos, issue keys, and the actor as a
// person. At most 32, deduplicated and normalised; people come only from
// Actor, never from text.
func ExtractEntities(e domain.FeedEvent) []domain.FeedEntity {
	var out []domain.FeedEntity
	seen := map[domain.FeedEntity]bool{}
	add := func(kind domain.FeedEntityKind, value string) {
		if len(out) >= maxEntitiesPerEvent {
			return
		}
		n, ok := domain.NormalizeFeedEntity(domain.FeedEntity{Kind: kind, Value: value})
		if !ok || seen[n] {
			return
		}
		seen[n] = true
		out = append(out, n)
	}
	if a := strings.TrimSpace(e.Actor); a != "" && e.Source != "" {
		add(domain.FeedEntityPerson, string(e.Source)+":"+a)
	}
	text := strings.Join([]string{e.Title, e.Body, e.Enrichment, e.URL}, "\n")

	addPR := func(owner, repo, num string) {
		repo = strings.TrimRight(repo, ".")
		add(domain.FeedEntityPR, owner+"/"+repo+"#"+num)
		add(domain.FeedEntityRepo, owner+"/"+repo)
	}
	for _, m := range entPRURLRe.FindAllStringSubmatch(text, -1) {
		addPR(m[1], m[2], m[3])
	}
	for _, m := range entPRShortRe.FindAllStringSubmatch(text, -1) {
		addPR(m[1], m[2], m[3])
	}
	for _, m := range entRepoURLRe.FindAllStringSubmatch(text, -1) {
		if entNotRepoOwner[strings.ToLower(m[1])] {
			continue
		}
		add(domain.FeedEntityRepo, m[1]+"/"+strings.TrimRight(m[2], "."))
	}
	for _, k := range entIssueRe.FindAllString(text, -1) {
		prefix, _, _ := strings.Cut(k, "-")
		if entNotIssuePrefix[prefix] {
			continue
		}
		add(domain.FeedEntityIssue, k)
	}
	return out
}
