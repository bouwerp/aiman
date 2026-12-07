package feedsources

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

var (
	nameRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)
	requestIDRe = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

// scopeField is one Scope field: its yaml name, whether it is set, and the
// kinds that may set it.
type scopeField struct {
	name  string
	set   bool
	kinds []domain.FeedSource
}

var awsKinds = []domain.FeedSource{domain.FeedKindAWSStacks, domain.FeedKindAWSAlarms, domain.FeedKindAWSLogs, domain.FeedKindAWSTrail}

func (sc Scope) fields() []scopeField {
	return []scopeField{
		{"groups", len(sc.Groups) > 0, []domain.FeedSource{domain.FeedKindAiman}},
		{"exclude", len(sc.Exclude) > 0, []domain.FeedSource{domain.FeedKindSlack}},
		{"bots", len(sc.Bots) > 0, []domain.FeedSource{domain.FeedKindSlack}},
		{"dms", sc.DMs != nil, []domain.FeedSource{domain.FeedKindSlack}},
		{"repos", len(sc.Repos) > 0, []domain.FeedSource{domain.FeedKindGitHub}},
		{"projects", len(sc.Projects) > 0, []domain.FeedSource{domain.FeedKindJira}},
		{"jql", sc.JQL != "", []domain.FeedSource{domain.FeedKindJira}},
		{"regions", len(sc.Regions) > 0, awsKinds},
		{"stacks", len(sc.Stacks) > 0, []domain.FeedSource{domain.FeedKindAWSStacks}},
		{"alarms", len(sc.Alarms) > 0, []domain.FeedSource{domain.FeedKindAWSAlarms}},
		{"log_groups", len(sc.LogGroups) > 0, []domain.FeedSource{domain.FeedKindAWSLogs}},
		{"trail", len(sc.Trail.Sources) > 0 || len(sc.Trail.Names) > 0, []domain.FeedSource{domain.FeedKindAWSTrail}},
		{"folder", sc.Folder != "", []domain.FeedSource{domain.FeedKindMeet}},
	}
}

// Validate checks the id shape, kind, name, interval, retention and the scope
// fields this kind takes. A scope field another kind owns is an error.
func (s Subscription) Validate() error {
	if !slices.Contains(domain.FeedKinds(), s.Kind) {
		return fmt.Errorf("subscription %q: unknown kind %q", s.ID, s.Kind)
	}
	if !nameRe.MatchString(s.Name) {
		return fmt.Errorf("subscription %q: name %q must match %s", s.ID, s.Name, nameRe)
	}
	if s.ID != string(s.Kind)+"/"+s.Name {
		return fmt.Errorf("subscription %q: id must be %s/%s", s.ID, s.Kind, s.Name)
	}
	if strings.TrimSpace(s.Account) == "" {
		return fmt.Errorf("subscription %s: no account", s.ID)
	}
	if s.Interval != "" {
		if _, ok := parseInterval(s.Interval); !ok {
			return fmt.Errorf("subscription %s: interval %q is not a Go duration in 1m..60m", s.ID, s.Interval)
		}
	}
	if s.Retention != "" {
		if d, ok := config.ParseFeedDuration(s.Retention); !ok || d <= 0 {
			return fmt.Errorf("subscription %s: retention %q is not a day count (90d) or a Go duration", s.ID, s.Retention)
		}
	}
	for _, f := range s.Scope.fields() {
		if f.set && !slices.Contains(f.kinds, s.Kind) {
			return fmt.Errorf("subscription %s: scope field %s does not apply to %s", s.ID, f.name, s.Kind)
		}
	}
	return s.validateScope()
}

func (s Subscription) validateScope() error {
	sc := s.Scope
	switch s.Kind {
	case domain.FeedKindGitHub:
		for _, r := range sc.Repos {
			if owner, name, ok := strings.Cut(r, "/"); !ok || owner == "" || name == "" || strings.Contains(name, "/") {
				return fmt.Errorf("subscription %s: repo %q is not owner/name", s.ID, r)
			}
		}
	case domain.FeedKindJira:
		if (len(sc.Projects) > 0) == (sc.JQL != "") {
			return fmt.Errorf("subscription %s: jira needs exactly one of projects and jql", s.ID)
		}
	case domain.FeedKindAWSStacks, domain.FeedKindAWSAlarms, domain.FeedKindAWSLogs, domain.FeedKindAWSTrail:
		if len(sc.Regions) == 0 {
			return fmt.Errorf("subscription %s: %s needs regions", s.ID, s.Kind)
		}
		if s.Enabled && s.Kind == domain.FeedKindAWSLogs && len(sc.LogGroups) == 0 {
			return fmt.Errorf("subscription %s: aws_logs needs log_groups to be enabled", s.ID)
		}
		if s.Enabled && s.Kind == domain.FeedKindAWSTrail && len(sc.Trail.Sources) == 0 {
			return fmt.Errorf("subscription %s: aws_trail needs trail.sources to be enabled", s.ID)
		}
	}
	return nil
}

// Validate checks a request's id, op and the bounds of its op's fields.
func (r Request) Validate() error {
	if !requestIDRe.MatchString(r.ID) {
		return fmt.Errorf("request %q: id must be 16 hex characters", r.ID)
	}
	if r.Sub == "" {
		return fmt.Errorf("request %s: no subscription", r.ID)
	}
	switch r.Op {
	case RequestTest, RequestPurge:
	case RequestBackfill:
		if r.Days < 1 || r.Days > 30 {
			return fmt.Errorf("request %s: backfill days must be 1..30", r.ID)
		}
	case RequestDryRun:
		if r.Hours < 1 || r.Hours > 72 {
			return fmt.Errorf("request %s: dryrun hours must be 1..72", r.ID)
		}
	default:
		return fmt.Errorf("request %s: unknown op %q", r.ID, r.Op)
	}
	return nil
}

// validate checks every subscription and request and refuses duplicate ids.
func (f File) validate() error {
	var errs []error
	ids := map[string]bool{}
	for _, s := range f.Subscriptions {
		if ids[s.ID] {
			errs = append(errs, fmt.Errorf("subscription %s is listed twice", s.ID))
		}
		ids[s.ID] = true
		if err := s.Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	reqs := map[string]bool{}
	for _, r := range f.Requests {
		if reqs[r.ID] {
			errs = append(errs, fmt.Errorf("request %s is listed twice", r.ID))
		}
		reqs[r.ID] = true
		if err := r.Validate(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
