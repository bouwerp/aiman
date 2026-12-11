package feedcollect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedsources"
)

const (
	awsAlarmsEvery  = 2 * time.Minute
	awsAlarmsAction = "cloudwatch:DescribeAlarmHistory"
)

func init() {
	RegisterKind(domain.FeedKindAWSAlarms, func(sub feedsources.Subscription, d Deps) (Source, error) {
		b, err := newAWSBase(sub, d)
		if err != nil {
			return nil, err
		}
		return &awsAlarmsSource{awsBase: b}, nil
	})
}

// awsAlarmsSource reads CloudWatch alarm state changes. Its cursor per
// region is the timestamp of the newest history item read (RFC 3339); items
// at or before it are never returned again.
type awsAlarmsSource struct{ *awsBase }

func (s *awsAlarmsSource) Sub() feedsources.Subscription { return s.sub }
func (s *awsAlarmsSource) Every() time.Duration          { return everyOr(s.sub, awsAlarmsEvery) }

func (s *awsAlarmsSource) Test(ctx context.Context) ([]TestCheck, error) {
	start := s.now().Add(-time.Hour).UTC().Format(time.RFC3339)
	return s.test(ctx, awsAlarmsAction, "cloudwatch", "describe-alarm-history",
		"--history-item-type", "StateUpdate", "--start-date", start, "--max-records", "1", "--no-paginate")
}

type cwHistoryItem struct {
	AlarmName      string `json:"AlarmName"`
	Timestamp      string `json:"Timestamp"`
	HistorySummary string `json:"HistorySummary"`
	HistoryData    string `json:"HistoryData"`
}

type cwHistoryData struct {
	OldState struct {
		StateValue string `json:"stateValue"`
	} `json:"oldState"`
	NewState struct {
		StateValue  string `json:"stateValue"`
		StateReason string `json:"stateReason"`
	} `json:"newState"`
}

var cwSummaryRe = regexp.MustCompile(`from (\S+) to (\S+)`)

func (s *awsAlarmsSource) Poll(ctx context.Context, cursors map[string]string) ([]domain.FeedEvent, map[string]string, error) {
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
		evs, cur, err := s.pollRegion(ctx, region, cursors[region])
		if err != nil {
			if awsStopped(ctx) {
				return out, next, nil
			}
			return nil, nil, err
		}
		out = append(out, evs...)
		if cur != "" {
			next[region] = cur
		}
	}
	return out, next, nil
}

// pollRegion reads at most awsMaxPages pages of history newer than cursor
// and returns the kept events and the new cursor.
func (s *awsAlarmsSource) pollRegion(ctx context.Context, region, cursor string) ([]domain.FeedEvent, string, error) {
	since := s.now().Add(-FirstPollWindow)
	if at, err := time.Parse(time.RFC3339Nano, cursor); err == nil {
		since = at
	}
	newest := since
	var out []domain.FeedEvent
	token := ""
	for page := 0; page < awsMaxPages; page++ {
		args := []string{"cloudwatch", "describe-alarm-history", "--history-item-type", "StateUpdate",
			"--alarm-types", "MetricAlarm", "CompositeAlarm",
			"--start-date", since.UTC().Format(time.RFC3339Nano), "--no-paginate"}
		if token != "" {
			args = append(args, "--next-token", token)
		}
		raw, err := s.call(ctx, region, awsAlarmsAction, args...)
		if err != nil {
			return nil, "", err
		}
		var resp struct {
			Items     []cwHistoryItem `json:"AlarmHistoryItems"`
			NextToken string          `json:"NextToken"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, "", fmt.Errorf("%s: %w", awsAlarmsAction, err)
		}
		for _, it := range resp.Items {
			at, ok := awsParseTime(it.Timestamp)
			if !ok || !at.After(since) {
				continue
			}
			if at.After(newest) {
				newest = at
			}
			repo, keep := s.alarmRepo(it.AlarmName)
			if !keep {
				continue
			}
			if ev, ok := s.alarmEvent(region, it, at, repo); ok {
				out = append(out, ev)
			}
		}
		if resp.NextToken == "" {
			break
		}
		token = resp.NextToken
	}
	if !newest.After(since) {
		return out, cursor, nil
	}
	return out, newest.UTC().Format(time.RFC3339Nano), nil
}

// alarmRepo is the repo of the longest AlarmMap prefix the name starts
// with. With no map every alarm is kept with no repo.
func (s *awsAlarmsSource) alarmRepo(name string) (string, bool) {
	if len(s.sub.Scope.Alarms) == 0 {
		return "", true
	}
	best, repo := -1, ""
	for _, m := range s.sub.Scope.Alarms {
		if strings.HasPrefix(name, m.Prefix) && len(m.Prefix) > best {
			best, repo = len(m.Prefix), m.Repo
		}
	}
	return repo, best >= 0
}

func (s *awsAlarmsSource) alarmEvent(region string, it cwHistoryItem, at time.Time, repo string) (domain.FeedEvent, bool) {
	var data cwHistoryData
	_ = json.Unmarshal([]byte(it.HistoryData), &data)
	old, nu := data.OldState.StateValue, data.NewState.StateValue
	if nu == "" {
		m := cwSummaryRe.FindStringSubmatch(it.HistorySummary)
		if m == nil {
			return domain.FeedEvent{}, false
		}
		old, nu = m[1], m[2]
	}
	ref := s.profile + "/" + region + "/" + it.AlarmName
	ev := domain.FeedEvent{
		Source:     s.sub.Kind,
		Sub:        s.sub.ID,
		Account:    s.sub.Account,
		ExternalID: ref + "/" + it.Timestamp,
		At:         at,
		Kind:       "alarm." + nu,
		Title:      it.AlarmName + " " + old + " → " + nu,
		Body:       data.NewState.StateReason,
		URL:        awsConsole(region) + "/cloudwatch/home?region=" + region + "#alarmsV2:alarm/" + url.PathEscape(it.AlarmName),
		ThreadKey:  "alarm:" + ref,
		Class:      "direct",
		Entities:   []domain.FeedEntity{{Kind: domain.FeedEntityAlarm, Value: ref}},
	}
	if repo != "" {
		ev.Entities = append(ev.Entities, domain.FeedEntity{Kind: domain.FeedEntityRepo, Value: strings.ToLower(repo)})
	}
	return ev, true
}
