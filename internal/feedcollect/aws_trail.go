package feedcollect

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedsources"
	"github.com/bouwerp/aiman/internal/redact"
)

const (
	awsTrailEvery  = 5 * time.Minute
	awsTrailAction = "cloudtrail:LookupEvents"
	// awsTrailSignin is the console sign-in user aiman creates; its calls
	// are aiman's own.
	awsTrailSignin = "aiman-signin"
)

var awsKeyIDRe = regexp.MustCompile(`\b(?:AKIA|ASIA|AROA|AIDA|ANPA|ANVA|AGPA)[A-Z0-9]{16}\b`)

func init() {
	RegisterKind(domain.FeedKindAWSTrail, func(sub feedsources.Subscription, d Deps) (Source, error) {
		b, err := newAWSBase(sub, d)
		if err != nil {
			return nil, err
		}
		if len(sub.Scope.Trail.Sources) == 0 {
			return nil, fmt.Errorf("%s: no trail sources", sub.ID)
		}
		return &awsTrailSource{awsBase: b}, nil
	})
}

// awsTrailSource reads CloudTrail management writes of the allowed event
// sources. Its cursor per region is the time of the newest event read
// (RFC 3339); events at or before it are never returned again.
type awsTrailSource struct{ *awsBase }

func (s *awsTrailSource) Sub() feedsources.Subscription { return s.sub }
func (s *awsTrailSource) Every() time.Duration          { return everyOr(s.sub, awsTrailEvery) }

type trailRow struct {
	EventID     string `json:"EventId"`
	EventName   string `json:"EventName"`
	EventTime   string `json:"EventTime"`
	EventSource string `json:"EventSource"`
	Username    string `json:"Username"`
	Resources   []struct {
		ResourceType string `json:"ResourceType"`
		ResourceName string `json:"ResourceName"`
	} `json:"Resources"`
}

func (s *awsTrailSource) lookupArgs(since time.Time, token string, max string) []string {
	args := []string{"cloudtrail", "lookup-events",
		"--lookup-attributes", "AttributeKey=ReadOnly,AttributeValue=false",
		"--start-time", since.UTC().Format(time.RFC3339), "--max-results", max, "--no-paginate"}
	if token != "" {
		args = append(args, "--next-token", token)
	}
	return args
}

func (s *awsTrailSource) Test(ctx context.Context) ([]TestCheck, error) {
	return s.test(ctx, awsTrailAction, s.lookupArgs(s.now().Add(-time.Hour), "", "1")...)
}

// rows reads at most awsMaxPages pages of rows at or after since, newest first.
func (s *awsTrailSource) rows(ctx context.Context, region string, since time.Time, visit func(trailRow, time.Time)) error {
	token := ""
	for page := 0; page < awsMaxPages; page++ {
		raw, err := s.call(ctx, region, awsTrailAction, s.lookupArgs(since, token, "50")...)
		if err != nil {
			return err
		}
		var resp struct {
			Events    []trailRow `json:"Events"`
			NextToken string     `json:"NextToken"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return fmt.Errorf("%s: %w", awsTrailAction, err)
		}
		for _, r := range resp.Events {
			if at, ok := awsParseTime(r.EventTime); ok {
				visit(r, at)
			}
		}
		if resp.NextToken == "" {
			return nil
		}
		token = resp.NextToken
	}
	return nil
}

func (s *awsTrailSource) DryRun(ctx context.Context, since time.Time) (map[string]int, error) {
	ctx, cancel := context.WithTimeout(ctx, awsPollTimeout)
	defer cancel()
	counts := map[string]int{}
	for _, region := range s.regions {
		err := s.rows(ctx, region, since, func(r trailRow, at time.Time) {
			if !at.Before(since) {
				counts[r.EventSource+"/"+r.EventName]++
			}
		})
		if err != nil && !awsStopped(ctx) {
			return nil, err
		}
	}
	return counts, nil
}

func (s *awsTrailSource) Poll(ctx context.Context, cursors map[string]string) ([]domain.FeedEvent, map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, awsPollTimeout)
	defer cancel()
	next := make(map[string]string, len(s.regions))
	for _, r := range s.regions {
		if v := cursors[r]; v != "" {
			next[r] = v
		}
	}
	var out []domain.FeedEvent
	for _, region := range s.regions {
		since := s.now().Add(-FirstPollWindow)
		if at, err := time.Parse(time.RFC3339Nano, cursors[region]); err == nil {
			since = at
		}
		newest := since
		var evs []domain.FeedEvent
		err := s.rows(ctx, region, since, func(r trailRow, at time.Time) {
			if !at.After(since) {
				return
			}
			if at.After(newest) {
				newest = at
			}
			if s.allowed(r) {
				evs = append(evs, s.event(region, r, at))
			}
		})
		if err != nil {
			if awsStopped(ctx) {
				return out, next, nil
			}
			return nil, nil, err
		}
		slices.SortFunc(evs, func(a, b domain.FeedEvent) int { return a.At.Compare(b.At) })
		out = append(out, evs...)
		if newest.After(since) {
			next[region] = newest.UTC().Format(time.RFC3339Nano)
		}
	}
	return out, next, nil
}

// allowed applies the allow list and drops aiman's own sign-in user and
// every AssumeRole call.
func (s *awsTrailSource) allowed(r trailRow) bool {
	if r.Username == awsTrailSignin || strings.HasPrefix(r.EventName, "AssumeRole") {
		return false
	}
	t := s.sub.Scope.Trail
	if !slices.Contains(t.Sources, r.EventSource) {
		return false
	}
	return len(t.Names) == 0 || slices.Contains(t.Names, r.EventName)
}

// event never reads CloudTrailEvent, which carries access key ids and
// request parameters.
func (s *awsTrailSource) event(region string, r trailRow, at time.Time) domain.FeedEvent {
	svc := strings.TrimSuffix(r.EventSource, ".amazonaws.com")
	user := r.Username
	if user == "" {
		user = "unknown"
	}
	var res []string
	for _, x := range r.Resources {
		res = append(res, strings.TrimSpace(x.ResourceType+" "+x.ResourceName))
	}
	body, _ := redact.Line(awsKeyIDRe.ReplaceAllString(oneLine(strings.Join(res, "; ")), "[redacted]"), nil)
	ev := domain.FeedEvent{
		Source:     s.sub.Kind,
		Sub:        s.sub.ID,
		Account:    s.sub.Account,
		ExternalID: s.profile + "/" + region + "/" + r.EventID,
		At:         at,
		Kind:       "trail." + r.EventName,
		Title:      oneLine(fmt.Sprintf("%s %s on %s", user, r.EventName, svc)),
		Body:       cut(body, 1024),
		URL:        awsConsole(region) + "/cloudtrail/home?region=" + region + "#/events/" + r.EventID,
		ThreadKey:  "trail:" + s.profile + "/" + region,
		Class:      "ambient",
	}
	if r.Username != "" {
		ev.Entities = []domain.FeedEntity{{Kind: domain.FeedEntityPerson, Value: "aws:" + r.Username}}
	}
	return ev
}
