package feedcollect

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedsources"
)

const (
	awsStacksEvery  = 5 * time.Minute
	awsStacksAction = "cloudformation:DescribeStacks"
	awsEventsAction = "cloudformation:DescribeStackEvents"
)

func init() {
	RegisterKind(domain.FeedKindAWSStacks, func(sub feedsources.Subscription, d Deps) (Source, error) {
		b, err := newAWSBase(sub, d)
		if err != nil {
			return nil, err
		}
		return &awsStacksSource{awsBase: b}, nil
	})
}

// awsStacksSource reads CloudFormation stack status changes. Per stack it
// keeps two cursors: "ev:<region>/<stack>" (the newest event read, "<time>
// <event id>") and "sig:<region>/<stack>" (status and last update as listed),
// so a stack whose listing did not change costs no events call.
type awsStacksSource struct{ *awsBase }

func (s *awsStacksSource) Sub() feedsources.Subscription { return s.sub }
func (s *awsStacksSource) Every() time.Duration          { return everyOr(s.sub, awsStacksEvery) }

func (s *awsStacksSource) Test(ctx context.Context) ([]TestCheck, error) {
	return s.test(ctx, awsStacksAction, "cloudformation", "describe-stacks", "--no-paginate")
}

type cfnStack struct {
	StackName       string `json:"StackName"`
	StackID         string `json:"StackId"`
	StackStatus     string `json:"StackStatus"`
	LastUpdatedTime string `json:"LastUpdatedTime"`
	CreationTime    string `json:"CreationTime"`
}

type cfnStackEvent struct {
	EventID              string `json:"EventId"`
	StackID              string `json:"StackId"`
	StackName            string `json:"StackName"`
	LogicalResourceID    string `json:"LogicalResourceId"`
	ResourceStatus       string `json:"ResourceStatus"`
	ResourceStatusReason string `json:"ResourceStatusReason"`
	Timestamp            string `json:"Timestamp"`
}

func (s *awsStacksSource) Poll(ctx context.Context, cursors map[string]string) ([]domain.FeedEvent, map[string]string, error) {
	ctx, cancel := context.WithTimeout(ctx, awsPollTimeout)
	defer cancel()
	next := make(map[string]string, len(cursors))
	for k, v := range cursors {
		next[k] = v
	}
	var out []domain.FeedEvent
	for _, region := range s.regions {
		stacks, complete, err := s.listStacks(ctx, region)
		if err != nil {
			if awsStopped(ctx) {
				return out, next, nil
			}
			return nil, nil, err
		}
		if complete {
			dropStaleStackCursors(next, region, stacks)
		}
		for _, st := range stacks {
			if !s.wanted(st.StackName) {
				continue
			}
			key := region + "/" + st.StackName
			sig := st.StackStatus + " " + st.LastUpdatedTime
			if next["sig:"+key] == sig && next["ev:"+key] != "" {
				continue
			}
			evs, cur, err := s.stackEvents(ctx, region, st, next["ev:"+key])
			if err != nil {
				if awsStopped(ctx) {
					return out, next, nil
				}
				return nil, nil, err
			}
			out = append(out, evs...)
			if cur != "" {
				next["ev:"+key] = cur
			}
			next["sig:"+key] = sig
		}
	}
	return out, next, nil
}

// listStacks reads at most awsMaxPages pages of describe-stacks. complete is
// false when pages were left unread.
func (s *awsStacksSource) listStacks(ctx context.Context, region string) ([]cfnStack, bool, error) {
	var stacks []cfnStack
	token := ""
	for page := 0; page < awsMaxPages; page++ {
		args := []string{"cloudformation", "describe-stacks", "--no-paginate"}
		if token != "" {
			args = append(args, "--next-token", token)
		}
		raw, err := s.call(ctx, region, awsStacksAction, args...)
		if err != nil {
			return nil, false, err
		}
		var resp struct {
			Stacks    []cfnStack `json:"Stacks"`
			NextToken string     `json:"NextToken"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, false, fmt.Errorf("%s: %w", awsStacksAction, err)
		}
		stacks = append(stacks, resp.Stacks...)
		if resp.NextToken == "" {
			return stacks, true, nil
		}
		token = resp.NextToken
	}
	return stacks, false, nil
}

// dropStaleStackCursors removes the cursors of stacks a full listing of
// region no longer has.
func dropStaleStackCursors(cursors map[string]string, region string, stacks []cfnStack) {
	live := make(map[string]bool, len(stacks))
	for _, st := range stacks {
		live[region+"/"+st.StackName] = true
	}
	for k := range cursors {
		for _, p := range []string{"ev:", "sig:"} {
			key, ok := strings.CutPrefix(k, p)
			if ok && strings.HasPrefix(key, region+"/") && !live[key] {
				delete(cursors, k)
			}
		}
	}
}

// wanted reports whether a stack matches a Stacks glob; no globs is every
// stack.
func (s *awsStacksSource) wanted(name string) bool {
	if len(s.sub.Scope.Stacks) == 0 {
		return true
	}
	_, ok := s.stackRepo(name)
	return ok
}

// stackRepo is the repo of the first StackMap whose glob matches.
func (s *awsStacksSource) stackRepo(name string) (string, bool) {
	for _, m := range s.sub.Scope.Stacks {
		if ok, _ := path.Match(m.Glob, name); ok {
			return m.Repo, true
		}
	}
	return "", false
}

// stackEvents reads the stack's events newer than cursor, newest page
// first, and turns the stack rows into events. It returns the new cursor.
func (s *awsStacksSource) stackEvents(ctx context.Context, region string, st cfnStack, cursor string) ([]domain.FeedEvent, string, error) {
	curAt, curID := parseStackCursor(cursor)
	floor := s.now().Add(-FirstPollWindow)
	if cursor != "" {
		floor = curAt
	}
	var rows []cfnStackEvent // newest first
	token := ""
read:
	for page := 0; page < awsMaxPages; page++ {
		args := []string{"cloudformation", "describe-stack-events", "--stack-name", st.StackName, "--no-paginate"}
		if token != "" {
			args = append(args, "--next-token", token)
		}
		raw, err := s.call(ctx, region, awsEventsAction, args...)
		if err != nil {
			return nil, "", err
		}
		var resp struct {
			StackEvents []cfnStackEvent `json:"StackEvents"`
			NextToken   string          `json:"NextToken"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, "", fmt.Errorf("%s: %w", awsEventsAction, err)
		}
		for _, e := range resp.StackEvents {
			at, ok := awsParseTime(e.Timestamp)
			if (curID != "" && e.EventID == curID) || (ok && at.Before(floor)) {
				break read
			}
			rows = append(rows, e)
		}
		if resp.NextToken == "" {
			break
		}
		token = resp.NextToken
	}
	if len(rows) == 0 {
		return nil, cursor, nil
	}
	newest := rows[0]
	at, _ := awsParseTime(newest.Timestamp)
	next := at.UTC().Format(time.RFC3339Nano) + " " + newest.EventID

	repo, _ := s.stackRepo(st.StackName)
	var evs []domain.FeedEvent
	var reasons []string
	for i := len(rows) - 1; i >= 0; i-- {
		e := rows[i]
		if e.LogicalResourceID != st.StackName {
			if strings.HasSuffix(e.ResourceStatus, "_FAILED") && e.ResourceStatusReason != "" {
				reasons = append(reasons, e.LogicalResourceID+": "+e.ResourceStatusReason)
			}
			continue
		}
		body := e.ResourceStatusReason
		if len(reasons) > 0 {
			body = strings.TrimSpace(body + "\n" + strings.Join(reasons, "\n"))
			reasons = nil
		}
		evs = append(evs, s.stackEvent(region, st, e, body, repo))
	}
	return evs, next, nil
}

func (s *awsStacksSource) stackEvent(region string, st cfnStack, e cfnStackEvent, body, repo string) domain.FeedEvent {
	at, _ := awsParseTime(e.Timestamp)
	ref := s.profile + "/" + region + "/" + st.StackName
	stackID := e.StackID
	if stackID == "" {
		stackID = st.StackID
	}
	ev := domain.FeedEvent{
		Source:     s.sub.Kind,
		Sub:        s.sub.ID,
		Account:    s.sub.Account,
		ExternalID: s.profile + "/" + region + "/" + e.EventID,
		At:         at,
		Kind:       "stack." + e.ResourceStatus,
		Title:      st.StackName + " " + e.ResourceStatus,
		Body:       body,
		ThreadKey:  "stack:" + ref,
		Class:      "direct",
		Entities:   []domain.FeedEntity{{Kind: domain.FeedEntityStack, Value: ref}},
	}
	if stackID != "" {
		ev.URL = awsConsole(region) + "/cloudformation/home?region=" + region + "#/stacks/events?stackId=" + url.QueryEscape(stackID)
	}
	if repo != "" {
		ev.Entities = append(ev.Entities, domain.FeedEntity{Kind: domain.FeedEntityRepo, Value: strings.ToLower(repo)})
	}
	return ev
}

// parseStackCursor splits "<RFC3339 time> <event id>".
func parseStackCursor(c string) (time.Time, string) {
	ts, id, _ := strings.Cut(c, " ")
	at, _ := time.Parse(time.RFC3339Nano, ts)
	return at, id
}
