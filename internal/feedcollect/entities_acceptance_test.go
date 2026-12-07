//go:build acceptance_p5

// Acceptance tests for intel-feed P5 (docs/specs/intel-feed.md §5). Do not edit: the piece's child must make them pass.

package feedcollect_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedcollect"
)

// exTopics returns the sorted topics of the entities.
func exTopics(es []domain.FeedEntity) []string {
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, e.Topic())
	}
	slices.Sort(out)
	return out
}

func exOfKind(es []domain.FeedEntity, kind domain.FeedEntityKind) []string {
	var out []string
	for _, e := range es {
		if e.Kind == kind {
			out = append(out, e.Value)
		}
	}
	slices.Sort(out)
	return out
}

func TestExtractPRAndRepo(t *testing.T) {
	ev := domain.FeedEvent{
		Source: domain.FeedKindSlack, Kind: "message",
		Body: "see https://github.com/Acme/Widgets/pull/7 and acme/tools#9 please",
	}
	got := feedcollect.ExtractEntities(ev)
	if prs := exOfKind(got, domain.FeedEntityPR); !slices.Equal(prs, []string{"acme/tools#9", "acme/widgets#7"}) {
		t.Errorf("prs %v", prs)
	}
	if repos := exOfKind(got, domain.FeedEntityRepo); !slices.Equal(repos, []string{"acme/tools", "acme/widgets"}) {
		t.Errorf("repos %v, want each PR's repo too", repos)
	}
}

func TestExtractRepoURLs(t *testing.T) {
	ev := domain.FeedEvent{
		Source: domain.FeedKindSlack, Kind: "message",
		Body: "code at https://github.com/acme/api/blob/main/x.go; not https://github.com/orgs/acme/teams/core, " +
			"https://github.com/settings/tokens or https://github.com/notifications?query=reason",
	}
	if repos := exOfKind(feedcollect.ExtractEntities(ev), domain.FeedEntityRepo); !slices.Equal(repos, []string{"acme/api"}) {
		t.Errorf("repos %v, want only acme/api", repos)
	}
}

func TestExtractIssues(t *testing.T) {
	ev := domain.FeedEvent{
		Source: domain.FeedKindSlack, Kind: "message",
		Body: "PROJ-12 blocks AB-3. Not issues: UTF-8, SHA-256, ISO-8601, RFC-3339, CVE-2024-1234, HTTP-2, " +
			"TLS-13, AES-256, UTC-5, GMT-8, proj-5, PROJ-0, A-1, ABCDEFGHIJK-1",
	}
	if issues := exOfKind(feedcollect.ExtractEntities(ev), domain.FeedEntityIssue); !slices.Equal(issues, []string{"AB-3", "PROJ-12"}) {
		t.Errorf("issues %v, want [AB-3 PROJ-12]", issues)
	}
}

func TestExtractPersonFromActorOnly(t *testing.T) {
	tests := []struct {
		ev   domain.FeedEvent
		want []string
	}{
		{domain.FeedEvent{Source: domain.FeedKindSlack, Actor: "U07ABC", Body: "cc @octocat"}, []string{"slack:U07ABC"}},
		{domain.FeedEvent{Source: domain.FeedKindAiman, Actor: "3f2a9c1e-session", Title: "child landed"}, []string{"aiman:3f2a9c1e-session"}},
		{domain.FeedEvent{Source: domain.FeedKindGitHub, Actor: "octocat", Title: "review requested"}, []string{"github:octocat"}},
		{domain.FeedEvent{Source: domain.FeedKindSlack, Body: "@ana said hi"}, nil},
	}
	for _, tt := range tests {
		if got := exOfKind(feedcollect.ExtractEntities(tt.ev), domain.FeedEntityPerson); !slices.Equal(got, tt.want) {
			t.Errorf("%s actor %q: persons %v, want %v", tt.ev.Source, tt.ev.Actor, got, tt.want)
		}
	}
}

func TestExtractReadsTitleBodyEnrichmentURL(t *testing.T) {
	ev := domain.FeedEvent{
		Source:     domain.FeedKindAiman,
		Kind:       "child.landed",
		Title:      "OPS-1 landed",
		Body:       "child finished PROJ-2",
		Enrichment: "Title: fix\nCloses DATA-3",
		URL:        "https://github.com/acme/api/pull/55",
	}
	got := exTopics(feedcollect.ExtractEntities(ev))
	for _, want := range []string{"issue:OPS-1", "issue:PROJ-2", "issue:DATA-3", "pr:acme/api#55", "repo:acme/api"} {
		if !slices.Contains(got, want) {
			t.Errorf("topics %v lack %s", got, want)
		}
	}
}

func TestExtractDedupCapAndNormalized(t *testing.T) {
	var keys []string
	for i := 1; i <= 40; i++ {
		keys = append(keys, fmt.Sprintf("KEY-%d", i))
	}
	ev := domain.FeedEvent{
		Source: domain.FeedKindSlack, Actor: "U1",
		Title: "PROJ-12 and PROJ-12 again, Acme/Widgets#3",
		Body:  "PROJ-12 " + strings.Join(keys, " "),
	}
	got := feedcollect.ExtractEntities(ev)
	if len(got) > 32 {
		t.Errorf("%d entities, want at most 32", len(got))
	}
	seen := map[string]bool{}
	for _, e := range got {
		if seen[e.Topic()] {
			t.Errorf("entity %s twice", e.Topic())
		}
		seen[e.Topic()] = true
		n, ok := domain.NormalizeFeedEntity(e)
		if !ok || n != e {
			t.Errorf("entity %+v is not normalised (%+v, %v)", e, n, ok)
		}
	}

	small := domain.FeedEvent{Source: domain.FeedKindSlack, Title: "PROJ-12 and PROJ-12 again, Acme/Widgets#3"}
	if topics := exTopics(feedcollect.ExtractEntities(small)); !slices.Equal(topics, []string{"issue:PROJ-12", "pr:acme/widgets#3", "repo:acme/widgets"}) {
		t.Errorf("topics %v", topics)
	}
}
