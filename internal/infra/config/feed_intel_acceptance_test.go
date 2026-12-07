//go:build acceptance_p0

// Acceptance tests for intel-feed P0 (docs/specs/intel-feed.md §12). Do not edit: the piece's child must make them pass.

package config

import (
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestFeedConfigIntelDefaults(t *testing.T) {
	var f FeedConfig
	if got := f.RetentionOrDefault(); got != 30*24*time.Hour {
		t.Errorf("RetentionOrDefault = %v, want 30d", got)
	}
	if got := f.InsightRetentionOrDefault(); got != 365*24*time.Hour {
		t.Errorf("InsightRetentionOrDefault = %v, want 365d", got)
	}
	if !f.PushOn() {
		t.Error("PushOn is off when feed.push.enabled is unset")
	}
	if got := f.PushMinGapOrDefault(); got != 30*time.Minute {
		t.Errorf("PushMinGapOrDefault = %v, want 30m", got)
	}
}

func readFeed(t *testing.T, raw string) FeedConfig {
	t.Helper()
	var c Config
	if err := yaml.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	return c.Feed
}

func TestFeedConfigIntelValues(t *testing.T) {
	f := readFeed(t, "feed:\n  retention: 90d\n  insight_retention: 30d\n  push:\n    enabled: false\n    min_gap: 10m\n")
	if f.RetentionOrDefault() != 90*24*time.Hour || f.InsightRetentionOrDefault() != 30*24*time.Hour {
		t.Fatalf("retention %v insight_retention %v", f.RetentionOrDefault(), f.InsightRetentionOrDefault())
	}
	if f.PushOn() || f.PushMinGapOrDefault() != 10*time.Minute {
		t.Fatalf("push on %v min_gap %v", f.PushOn(), f.PushMinGapOrDefault())
	}
	if !readFeed(t, "feed:\n  push:\n    enabled: true\n").PushOn() {
		t.Fatal("push.enabled true is off")
	}
}

// feed.retention is at most 180 days: a longer value is cut to 180d.
func TestFeedConfigRetentionMax(t *testing.T) {
	if got := (FeedConfig{Retention: "365d"}).RetentionOrDefault(); got != 180*24*time.Hour {
		t.Fatalf("retention 365d = %v, want 180d", got)
	}
	if got := (FeedConfig{Retention: "180d"}).RetentionOrDefault(); got != 180*24*time.Hour {
		t.Fatalf("retention 180d = %v", got)
	}
}

func TestFeedConfigIntelPushedToServe(t *testing.T) {
	cfg := &Config{
		Remotes: []Remote{{Name: "regent0", Host: "regent0", User: "code"}},
	}
	cfg.Feed = readFeed(t, "feed:\n  enabled: true\n  retention: 60d\n  insight_retention: 200d\n  push:\n    enabled: false\n    min_gap: 45m\n  sessions:\n    groups: [wtb]\n  github:\n    repos: [o/r]\n  slack:\n    exclude: [C9]\n")
	out, err := cfg.MarshalServeConfig("regent0")
	if err != nil {
		t.Fatal(err)
	}
	var back Config
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatalf("re-read: %v\n%s", err, out)
	}
	f := back.Feed
	if f.RetentionOrDefault() != 60*24*time.Hour || f.InsightRetentionOrDefault() != 200*24*time.Hour {
		t.Fatalf("retentions lost on push:\n%s", out)
	}
	if f.PushOn() || f.PushMinGapOrDefault() != 45*time.Minute {
		t.Fatalf("feed.push lost on push:\n%s", out)
	}
	// The legacy blocks still travel, for the one-time import (§2.6).
	if len(f.Sessions.Groups) != 1 || len(f.GitHub.Repos) != 1 || len(f.Slack.Exclude) != 1 {
		t.Fatalf("feed.sessions, feed.github or feed.slack lost on push:\n%s", out)
	}
}
