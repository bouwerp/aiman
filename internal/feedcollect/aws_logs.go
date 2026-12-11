package feedcollect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedsources"
)

const (
	awsLogsEvery  = 5 * time.Minute
	awsLogsAction = "logs:StartQuery"
	// awsLogsWindow is the width of one counted window; windows end on
	// multiples of it.
	awsLogsWindow = 5 * time.Minute
	// awsLogsMaxWindows bounds the windows read per group per poll.
	awsLogsMaxWindows = 5
	awsLogsQuery      = "filter @message like /ERROR|Task timed out/ | stats count()"
)

// awsLogsQueryWait is the pause between get-query-results calls.
var awsLogsQueryWait = 250 * time.Millisecond

func init() {
	RegisterKind(domain.FeedKindAWSLogs, func(sub feedsources.Subscription, d Deps) (Source, error) {
		b, err := newAWSBase(sub, d)
		if err != nil {
			return nil, err
		}
		if len(sub.Scope.LogGroups) == 0 {
			return nil, fmt.Errorf("%s: no log groups", sub.ID)
		}
		return &awsLogsSource{awsBase: b}, nil
	})
}

// awsLogsSource counts error lines of each listed log group per 5-minute
// window. Its cursor per region and group, "<region>|<group>", is the Unix
// end of the newest window read.
type awsLogsSource struct{ *awsBase }

func (s *awsLogsSource) Sub() feedsources.Subscription { return s.sub }
func (s *awsLogsSource) Every() time.Duration          { return everyOr(s.sub, awsLogsEvery) }

// windowEnd is the end of the newest full window at t.
func awsWindowEnd(t time.Time) int64 {
	w := int64(awsLogsWindow / time.Second)
	return t.Unix() / w * w
}

func (s *awsLogsSource) Test(ctx context.Context) ([]TestCheck, error) {
	end := awsWindowEnd(s.now())
	start := end - int64(awsLogsWindow/time.Second)
	return s.test(ctx, awsLogsAction, s.queryArgs(s.sub.Scope.LogGroups[0].Name, start, end)...)
}

func (s *awsLogsSource) queryArgs(group string, start, end int64) []string {
	return []string{"logs", "start-query", "--log-group-name", group,
		"--start-time", strconv.FormatInt(start, 10), "--end-time", strconv.FormatInt(end, 10),
		"--query-string", awsLogsQuery}
}

func (s *awsLogsSource) Poll(ctx context.Context, cursors map[string]string) ([]domain.FeedEvent, map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, awsPollTimeout)
	defer cancel()
	next := make(map[string]string, len(cursors))
	for _, region := range s.regions {
		for _, g := range s.sub.Scope.LogGroups {
			k := awsLogsKey(region, g.Name)
			if v := cursors[k]; v != "" {
				next[k] = v
			}
		}
	}
	var out []domain.FeedEvent
	for _, region := range s.regions {
		for _, g := range s.sub.Scope.LogGroups {
			k := awsLogsKey(region, g.Name)
			evs, cur, err := s.pollGroup(ctx, region, g, cursors[k])
			out = append(out, evs...)
			if cur != "" {
				next[k] = cur
			}
			if err != nil {
				if awsStopped(ctx) {
					return out, next, nil
				}
				return nil, nil, err
			}
		}
	}
	return out, next, nil
}

func awsLogsKey(region, group string) string { return region + "|" + group }

// pollGroup reads the windows that ended after cursor, oldest first, at most
// awsLogsMaxWindows. With no cursor it reads only the last full window. It
// returns the events and the cursor after the last window it finished.
func (s *awsLogsSource) pollGroup(ctx context.Context, region string, g feedsources.LogGroupMap, cursor string) ([]domain.FeedEvent, string, error) {
	w := int64(awsLogsWindow / time.Second)
	end := awsWindowEnd(s.now())
	from := end - w
	if c, err := strconv.ParseInt(cursor, 10, 64); err == nil && c > 0 {
		from = c
	}
	var out []domain.FeedEvent
	done := cursor
	for n := 0; from+w <= end && n < awsLogsMaxWindows; n, from = n+1, from+w {
		count, err := s.countWindow(ctx, region, g.Name, from, from+w)
		if err != nil {
			return out, done, err
		}
		done = strconv.FormatInt(from+w, 10)
		if count > 0 {
			out = append(out, s.event(region, g, count, from+w))
		}
	}
	return out, done, nil
}

// countWindow runs the error query over [start, end) and waits for it.
func (s *awsLogsSource) countWindow(ctx context.Context, region, group string, start, end int64) (int, error) {
	raw, err := s.call(ctx, region, awsLogsAction, s.queryArgs(group, start, end)...)
	if err != nil {
		return 0, err
	}
	var q struct {
		QueryID string `json:"queryId"`
	}
	if err := json.Unmarshal(raw, &q); err != nil || q.QueryID == "" {
		return 0, fmt.Errorf("%s: no query id", awsLogsAction)
	}
	for {
		raw, err := s.call(ctx, region, "logs:GetQueryResults", "logs", "get-query-results", "--query-id", q.QueryID)
		if err != nil {
			return 0, err
		}
		var res struct {
			Status  string `json:"status"`
			Results [][]struct {
				Field string `json:"field"`
				Value string `json:"value"`
			} `json:"results"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return 0, fmt.Errorf("logs:GetQueryResults: %w", err)
		}
		switch res.Status {
		case "Complete":
			total := 0
			for _, row := range res.Results {
				for _, f := range row {
					if f.Field == "count()" {
						n, _ := strconv.Atoi(f.Value)
						total += n
					}
				}
			}
			return total, nil
		case "Failed", "Cancelled", "Timeout":
			return 0, fmt.Errorf("logs:GetQueryResults: query %s", strings.ToLower(res.Status))
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(awsLogsQueryWait):
		}
	}
}

func (s *awsLogsSource) event(region string, g feedsources.LogGroupMap, count int, end int64) domain.FeedEvent {
	ev := domain.FeedEvent{
		Source:     s.sub.Kind,
		Sub:        s.sub.ID,
		Account:    s.sub.Account,
		ExternalID: fmt.Sprintf("%s/%s/%s/%d", s.profile, region, g.Name, end),
		At:         time.Unix(end, 0).UTC(),
		Kind:       "logs.errors",
		Title:      fmt.Sprintf("%s: %d errors in 5 min", g.Name, count),
		URL:        awsConsole(region) + "/cloudwatch/home?region=" + region + "#logsV2:log-groups/log-group/" + url.PathEscape(url.PathEscape(g.Name)),
		Class:      "direct",
	}
	if g.Repo != "" {
		repo := strings.ToLower(g.Repo)
		ev.ThreadKey = "repo:" + g.Repo
		ev.Entities = []domain.FeedEntity{{Kind: domain.FeedEntityRepo, Value: repo}}
	}
	return ev
}
