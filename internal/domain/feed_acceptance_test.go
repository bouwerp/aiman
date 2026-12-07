package domain_test

import (
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

func TestFeedThreadKeys(t *testing.T) {
	for _, tc := range []struct {
		name string
		got  string
		want string
	}{
		{"slack thread reply", domain.FeedThreadKeySlack("C123", "1700000000.000100", "1700000050.000200"), "slack:C123/1700000000.000100"},
		{"slack top-level message", domain.FeedThreadKeySlack("D9", "", "1700000050.000200"), "slack:D9/1700000050.000200"},
		{"github pull request", domain.FeedThreadKeyGitHub("bouwerp/aiman", 217, "998877"), "gh:bouwerp/aiman#217"},
		{"github without a number", domain.FeedThreadKeyGitHub("bouwerp/aiman", 0, "998877"), "gh:998877"},
		{"github without a repo", domain.FeedThreadKeyGitHub("", 5, "998877"), "gh:998877"},
		{"aiman session", domain.FeedThreadKeySession("sess-1"), "aiman:sess-1"},
		{"drive file", domain.FeedThreadKeyDrive("1AbC"), "drive:1AbC"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: key = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
}
