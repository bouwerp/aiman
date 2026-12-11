package feedsources

import (
	"path/filepath"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

const (
	fileName     = "feed-sources.yaml"
	accountsName = "feed-accounts.yaml"
	// FileVersion is the version a store file is written with.
	FileVersion = 1
)

// Path is ~/.aiman/feed-sources.yaml under home.
func Path(home string) string { return filepath.Join(home, config.DirName, fileName) }

// AccountsPath is ~/.aiman/feed-accounts.yaml under home.
func AccountsPath(home string) string { return filepath.Join(home, config.DirName, accountsName) }

// File is the store: every subscription and the requests serve queued for
// the collector.
type File struct {
	Version       int            `yaml:"version"`
	Imported      bool           `yaml:"imported"` // the legacy feed.* blocks were imported once
	Subscriptions []Subscription `yaml:"subscriptions"`
	Requests      []Request      `yaml:"requests,omitempty"`
}

// Subscription is one kind bound to one account.
type Subscription struct {
	ID          string            `yaml:"id"` // "<kind>/<name>"
	Kind        domain.FeedSource `yaml:"kind"`
	Name        string            `yaml:"name"`
	Account     string            `yaml:"account"`
	Enabled     bool              `yaml:"enabled"`
	PausedUntil time.Time         `yaml:"paused_until,omitempty"`
	Interval    string            `yaml:"interval,omitempty"`  // Go duration, 1m..60m; empty is the kind default
	Retention   string            `yaml:"retention,omitempty"` // "<n>d" or a Go duration; empty is feed.retention
	Condense    *bool             `yaml:"condense,omitempty"`
	Push        *bool             `yaml:"push,omitempty"`
	Scope       Scope             `yaml:"scope,omitempty"`
}

// Scope narrows what a subscription reads. Each field belongs to the kinds
// named beside it; Validate refuses a field another kind owns.
type Scope struct {
	// aiman
	Groups []string `yaml:"groups,omitempty"`
	// slack
	Exclude []string `yaml:"exclude,omitempty"` // channel ids or names
	Bots    []string `yaml:"bots,omitempty"`
	DMs     *bool    `yaml:"dms,omitempty"` // nil is on
	// github
	Repos []string `yaml:"repos,omitempty"` // "owner/name"; empty is every notification
	// jira
	Projects []string `yaml:"projects,omitempty"`
	JQL      string   `yaml:"jql,omitempty"` // exclusive with Projects
	// aws_*
	Regions   []string      `yaml:"regions,omitempty"`
	Stacks    []StackMap    `yaml:"stacks,omitempty"`     // aws_stacks
	Alarms    []AlarmMap    `yaml:"alarms,omitempty"`     // aws_alarms
	LogGroups []LogGroupMap `yaml:"log_groups,omitempty"` // aws_logs
	Trail     TrailScope    `yaml:"trail,omitempty"`      // aws_trail
	// meet
	Folder string `yaml:"folder,omitempty"` // Drive folder id; empty uses the Meet API
}

// StackMap maps CloudFormation stacks matching Glob to a repository.
type StackMap struct {
	Glob string `yaml:"glob"`
	Repo string `yaml:"repo,omitempty"`
}

// AlarmMap maps CloudWatch alarms starting with Prefix to a repository.
type AlarmMap struct {
	Prefix string `yaml:"prefix"`
	Repo   string `yaml:"repo,omitempty"`
}

// LogGroupMap maps a CloudWatch log group to a repository.
type LogGroupMap struct {
	Name string `yaml:"name"`
	Repo string `yaml:"repo,omitempty"`
}

// TrailScope is the CloudTrail allow list.
type TrailScope struct {
	Sources []string `yaml:"sources,omitempty"` // eventSource, "iam.amazonaws.com"
	Names   []string `yaml:"names,omitempty"`   // eventName; empty is every name of the listed sources
}

// Request is one operator request the collector runs once.
type Request struct {
	ID     string    `yaml:"id"` // 16 hex characters
	Sub    string    `yaml:"sub"`
	Op     RequestOp `yaml:"op"`
	Days   int       `yaml:"days,omitempty"`   // backfill: 1..30
	Hours  int       `yaml:"hours,omitempty"`  // dryrun: 1..72
	Before time.Time `yaml:"before,omitempty"` // purge; zero is everything
	At     time.Time `yaml:"at"`
}

// RequestOp is what a request asks the collector to do.
type RequestOp string

const (
	RequestTest     RequestOp = "test"
	RequestBackfill RequestOp = "backfill"
	RequestPurge    RequestOp = "purge"
	RequestDryRun   RequestOp = "dryrun"
)

// Defaults are a kind's values for unset subscription fields.
type Defaults struct {
	Interval                time.Duration
	Enabled, Condense, Push bool
}

var kindDefaults = map[domain.FeedSource]Defaults{
	domain.FeedKindAiman:     {time.Minute, true, true, false},
	domain.FeedKindSlack:     {time.Minute, true, true, false},
	domain.FeedKindGitHub:    {2 * time.Minute, true, true, true},
	domain.FeedKindJira:      {5 * time.Minute, true, true, true},
	domain.FeedKindAWSStacks: {5 * time.Minute, true, true, true},
	domain.FeedKindAWSAlarms: {5 * time.Minute, true, true, true},
	domain.FeedKindAWSLogs:   {5 * time.Minute, false, true, true},
	domain.FeedKindAWSTrail:  {15 * time.Minute, false, false, false},
	domain.FeedKindMeet:      {15 * time.Minute, true, true, false},
}

// fallbackDefaults is what a kind outside the table gets.
var fallbackDefaults = Defaults{Interval: 5 * time.Minute, Enabled: true, Condense: true}

// KindDefaults is the table of docs/specs/intel-feed.md §2.3.
func KindDefaults(k domain.FeedSource) Defaults {
	if d, ok := kindDefaults[k]; ok {
		return d
	}
	return fallbackDefaults
}

const (
	minInterval  = time.Minute
	maxInterval  = time.Hour
	minRetention = 24 * time.Hour
)

// IntervalOrDefault is the subscription's interval, else the kind default.
func (s Subscription) IntervalOrDefault() time.Duration {
	if d, ok := parseInterval(s.Interval); ok {
		return d
	}
	return KindDefaults(s.Kind).Interval
}

// RetentionOr is the subscription's retention, else def, clamped to 1d..180d.
func (s Subscription) RetentionOr(def time.Duration) time.Duration {
	d := def
	if v, ok := config.ParseFeedDuration(s.Retention); ok && v > 0 {
		d = v
	}
	return min(max(d, minRetention), config.MaxFeedRetention)
}

// CondenseOn reports whether the subscription's events are condensed.
func (s Subscription) CondenseOn() bool {
	if s.Condense != nil {
		return *s.Condense
	}
	return KindDefaults(s.Kind).Condense
}

// PushOn reports whether the subscription's events may be pushed to sessions.
func (s Subscription) PushOn() bool {
	if s.Push != nil {
		return *s.Push
	}
	return KindDefaults(s.Kind).Push
}

// Paused reports whether the subscription is paused at now.
func (s Subscription) Paused(now time.Time) bool {
	return !s.PausedUntil.IsZero() && now.Before(s.PausedUntil)
}

// parseInterval reads a Go duration inside 1m..60m.
func parseInterval(v string) (time.Duration, bool) {
	if v == "" {
		return 0, false
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < minInterval || d > maxInterval {
		return 0, false
	}
	return d, true
}
