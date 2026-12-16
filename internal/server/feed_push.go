package server

import (
	"context"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feed"
	"github.com/bouwerp/aiman/internal/feedpush"
)

// FeedPushEvery is how often the push loop looks for new events.
const FeedPushEvery = 30 * time.Second

// feedPushBatch is the most events one pass reads.
const feedPushBatch = 500

type prWatchLoader interface {
	LoadPRWatchRepo(ctx context.Context, sessionID, repo string) (domain.PRWatchState, error)
}

// FeedPushTargets are the sessions an event may concern, from serve's stored
// sessions: repos lower case, workspace members included, hidden roles and
// ended agents flagged. PR comes from the PR watcher's state.
func (s *Server) FeedPushTargets(ctx context.Context) ([]feedpush.Target, error) {
	sessions, err := s.loadSessions(ctx)
	if err != nil {
		return nil, err
	}
	loader, _ := s.repo.(prWatchLoader)
	out := make([]feedpush.Target, 0, len(sessions))
	for _, sess := range sessions {
		t := feedpush.Target{
			SessionID: sess.ID,
			IssueKey:  strings.TrimSpace(sess.IssueKey),
			Hidden:    sess.Role.Hidden(),
			Ended:     sess.AgentEnded,
		}
		if sess.IsWorkspace() {
			for _, m := range sess.Members {
				if m.Repo != "" {
					t.Repos = append(t.Repos, strings.ToLower(m.Repo))
				}
			}
		} else if sess.RepoName != "" {
			t.Repos = []string{strings.ToLower(sess.RepoName)}
		}
		if loader != nil && !t.Hidden && !t.Ended {
			t.PR = s.feedPushPR(ctx, loader, sess)
		}
		out = append(out, t)
	}
	return out, nil
}

// feedPushPR is the first watched PR of the session as owner/name#n.
func (s *Server) feedPushPR(ctx context.Context, l prWatchLoader, sess domain.Session) string {
	repos := []string{sess.RepoName}
	if sess.IsWorkspace() {
		repos = repos[:0]
		for _, m := range sess.Members {
			repos = append(repos, m.Repo)
		}
	}
	for _, repo := range repos {
		if repo == "" {
			continue
		}
		key := repo
		if !sess.IsWorkspace() {
			key = ""
		}
		st, err := l.LoadPRWatchRepo(ctx, sess.ID, key)
		if err == nil && st.PRNumber > 0 {
			return strings.ToLower(repo) + "#" + strconv.Itoa(st.PRNumber)
		}
	}
	return ""
}

// FeedPushRecord writes feed.pushed {events, count} on the session's ledger.
func (s *Server) FeedPushRecord(ctx context.Context, sessionID string, ids []int64) error {
	s.appendEvent(ctx, sessionID, domain.EventActorAiman, domain.EventFeedPushed,
		map[string]any{"events": ids, "count": len(ids)})
	return nil
}

// feedPushNoteStore stores push notes for the outcome pass.
type feedPushNoteStore interface {
	AddFeedPushNote(ctx context.Context, n domain.FeedPushNote) error
	PendingFeedPushNotes(ctx context.Context) ([]domain.FeedPushNote, error)
	SetFeedPushOutcome(ctx context.Context, note int64, outcome, evidence string, at time.Time) error
	PruneFeedPushNotes(ctx context.Context, before time.Time) error
}

// FeedPushRecordNote writes feed.pushed {events, count, note, subs, rules,
// topics} on the session's ledger and stores the push note. Neither holds the
// note text.
func (s *Server) FeedPushRecordNote(ctx context.Context, sessionID string, p feedpush.Pushed) error {
	s.appendEvent(ctx, sessionID, domain.EventActorAiman, domain.EventFeedPushed, map[string]any{
		"events": p.Events, "count": len(p.Events), "note": p.Note,
		"subs": nonNil(p.Subs), "rules": nonNil(p.Rules), "topics": nonNil(p.Topics),
	})
	store, ok := s.repo.(feedPushNoteStore)
	if !ok || p.Note == 0 {
		return nil
	}
	return store.AddFeedPushNote(ctx, domain.FeedPushNote{
		Note: p.Note, SessionID: sessionID, PushedAt: time.Now().UTC(),
		Events: p.Events, Subs: p.Subs, Rules: p.Rules, Topics: p.Topics, Facts: p.Facts,
	})
}

// FeedPusher is a Pusher that sends each note through serve's steerer as its
// own feed note from aiman and records it on the ledger and in the push
// notes table. Send and Record stay for older callers.
func (s *Server) FeedPusher(path string, minGap time.Duration) *feedpush.Pusher {
	p := &feedpush.Pusher{
		Path:   path,
		MinGap: minGap,
		Send: func(_ context.Context, sessionID, text string) error {
			if s.steer == nil {
				return errSteeringDisabled
			}
			s.steer.Enqueue(SteerNote{SessionID: sessionID, Author: domain.AuthorAiman, Text: text, Quiet: true})
			return nil
		},
		Record: s.FeedPushRecord,
		Deliver: func(_ context.Context, sessionID, text string) (int64, error) {
			if s.steer == nil {
				return 0, errSteeringDisabled
			}
			return s.steer.EnqueueFeed(SteerNote{SessionID: sessionID, Author: domain.AuthorAiman, Text: text})
		},
		RecordPush: s.FeedPushRecordNote,
		Outcomes:   s.feedRuleOutcomes,
		OnQuiet: func(ctx context.Context, sub, rule string, rated int) {
			s.appendEvent(ctx, domain.FeedLedger, domain.EventActorAiman, domain.EventFeedPushQuiet,
				map[string]any{"sub": sub, "rule": rule, "pushes": rated})
		},
	}
	s.feedPusher.Store(p)
	return p
}

// feedRuleOutcomes lists the decided push notes since a time, one row per
// (subscription, rule) pair of each note.
func (s *Server) feedRuleOutcomes(ctx context.Context, since time.Time) ([]feedpush.RuleOutcome, error) {
	l, ok := s.repo.(feedPushNoteLister)
	if !ok {
		return nil, nil
	}
	notes, err := l.ListFeedPushNotes(ctx, since)
	if err != nil {
		return nil, err
	}
	var out []feedpush.RuleOutcome
	for _, n := range notes {
		if n.Outcome == "" {
			continue
		}
		for _, sub := range n.Subs {
			for _, rule := range n.Rules {
				out = append(out, feedpush.RuleOutcome{Sub: sub, Rule: rule, At: n.PushedAt, Outcome: n.Outcome})
			}
		}
	}
	return out, nil
}

// RunFeedPush matches new feed events to sessions every FeedPushEvery and
// sends the notes. pushOn reports a subscription's push switch. With no
// stored high-water mark it starts at the newest event, so history is never
// pushed.
func (s *Server) RunFeedPush(ctx context.Context, p *feedpush.Pusher, events feed.EventReader, pushOn func(sub string) bool) {
	tick := time.NewTicker(FeedPushEvery)
	defer tick.Stop()
	for {
		if err := s.feedPushPass(ctx, p, events, pushOn); err != nil {
			log.Printf("feed push: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Server) feedPushPass(ctx context.Context, p *feedpush.Pusher, events feed.EventReader, pushOn func(string) bool) error {
	hw := p.HighWater()
	if hw == 0 {
		tail, err := feedTail(ctx, events)
		if err != nil {
			return err
		}
		if tail == 0 {
			tail = -1 // an empty feed: everything that arrives is new
		}
		return p.SetHighWater(tail)
	}
	evs, err := events.After(ctx, hw, feedPushBatch)
	if err != nil {
		return err
	}
	var hits []feedpush.Hit
	if len(evs) > 0 {
		targets, err := s.FeedPushTargets(ctx)
		if err != nil {
			return err
		}
		hits = feedpush.Match(evs, targets, pushOn)
	}
	_, stepErr := p.Step(ctx, hits)
	if len(evs) > 0 {
		if err := p.SetHighWater(evs[len(evs)-1].ID); err != nil && stepErr == nil {
			stepErr = err
		}
	}
	return stepErr
}

// feedTail is the id of the newest event, 0 for an empty feed.
func feedTail(ctx context.Context, events feed.EventReader) (int64, error) {
	var last int64
	for range 400 {
		evs, err := events.After(ctx, last, 1000)
		if err != nil || len(evs) == 0 {
			return last, err
		}
		last = evs[len(evs)-1].ID
	}
	return last, nil
}
