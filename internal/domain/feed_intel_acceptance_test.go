//go:build acceptance_p1

// Acceptance tests for intel-feed P1 (docs/specs/intel-feed.md §1). Do not edit: the piece's child must make them pass.

package domain_test

import (
	"slices"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

func TestEntitiesFeedKinds(t *testing.T) {
	want := []domain.FeedSource{"aiman", "slack", "github", "jira", "aws_stacks", "aws_alarms", "aws_logs", "aws_trail", "meet"}
	if got := domain.FeedKinds(); !slices.Equal(got, want) {
		t.Fatalf("FeedKinds() = %v, want %v", got, want)
	}
	if domain.FeedKindAWSStacks != "aws_stacks" || domain.FeedKindMeet != "meet" {
		t.Fatal("kind constants changed")
	}
}

func TestEntitiesTopicRoundTrip(t *testing.T) {
	for in, want := range map[string]domain.FeedEntity{
		"repo:Realfi-Co/API":            {Kind: domain.FeedEntityRepo, Value: "realfi-co/api"},
		"pr:Realfi-Co/API#42":           {Kind: domain.FeedEntityPR, Value: "realfi-co/api#42"},
		"issue:proj-12":                 {Kind: domain.FeedEntityIssue, Value: "PROJ-12"},
		"stack:prod/eu-west-1/Api":      {Kind: domain.FeedEntityStack, Value: "prod/eu-west-1/Api"},
		"alarm:prod/eu-west-1/5xx":      {Kind: domain.FeedEntityAlarm, Value: "prod/eu-west-1/5xx"},
		"meeting:conferenceRecords/abc": {Kind: domain.FeedEntityMeeting, Value: "conferenceRecords/abc"},
		"person:github:octocat":         {Kind: domain.FeedEntityPerson, Value: "github:octocat"},
	} {
		got, err := domain.ParseFeedTopic(in)
		if err != nil {
			t.Errorf("ParseFeedTopic(%q): %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("ParseFeedTopic(%q) = %+v, want %+v", in, got, want)
		}
		if got.Topic() != string(want.Kind)+":"+want.Value {
			t.Errorf("Topic() = %q", got.Topic())
		}
	}
	for _, bad := range []string{"", "issue", "issue:", "fax:1", ":PROJ-1", "repo:no-slash", "pr:owner/name", "issue:12"} {
		if _, err := domain.ParseFeedTopic(bad); err == nil {
			t.Errorf("ParseFeedTopic(%q) accepted", bad)
		}
	}
}

func TestEntitiesNormalize(t *testing.T) {
	got, ok := domain.NormalizeFeedEntity(domain.FeedEntity{Kind: domain.FeedEntityIssue, Value: "abc-7"})
	if !ok || got.Value != "ABC-7" {
		t.Fatalf("issue normalise = %+v, %v", got, ok)
	}
	got, ok = domain.NormalizeFeedEntity(domain.FeedEntity{Kind: domain.FeedEntityPR, Value: "Owner/Name#3"})
	if !ok || got.Value != "owner/name#3" {
		t.Fatalf("pr normalise = %+v, %v", got, ok)
	}
	for _, bad := range []domain.FeedEntity{
		{Kind: domain.FeedEntityRepo, Value: "justname"},
		{Kind: domain.FeedEntityPR, Value: "owner/name#x"},
		{Kind: domain.FeedEntityIssue, Value: "not an issue"},
		{Kind: "fax", Value: "1"},
		{Kind: domain.FeedEntityRepo, Value: ""},
	} {
		if _, ok := domain.NormalizeFeedEntity(bad); ok {
			t.Errorf("NormalizeFeedEntity(%+v) accepted", bad)
		}
	}
}

func TestInsightsDailyTopic(t *testing.T) {
	day := time.Date(2026, 12, 7, 12, 0, 0, 0, time.Local)
	if got := domain.DailyTopic("realfi", day); got != "daily:realfi:2026-12-07" {
		t.Fatalf("DailyTopic(realfi) = %q", got)
	}
	if got := domain.DailyTopic("", day); got != "daily:all:2026-12-07" {
		t.Fatalf("DailyTopic(\"\") = %q", got)
	}
}
