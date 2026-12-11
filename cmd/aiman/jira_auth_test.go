package main

import (
	"testing"
	"time"
)

func TestJiraDaysLeftCountsCalendarDays(t *testing.T) {
	now := time.Date(2026, 12, 11, 23, 30, 0, 0, time.UTC)
	if got := jiraDaysLeft(time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC), now); got != 10 {
		t.Errorf("days left = %d, want 10", got)
	}
}

func TestParseJiraSetRefusesPastExpiry(t *testing.T) {
	if _, err := parseJiraSet([]string{"--site", "e.atlassian.net", "--email", "a@b", "--expires", "2001-01-01"}); err == nil {
		t.Error("past --expires accepted")
	}
	if _, err := parseJiraSet([]string{"--site", "e.atlassian.net", "--email", "a@b", "--expires", "31-01-2099"}); err == nil {
		t.Error("bad --expires accepted")
	}
}
