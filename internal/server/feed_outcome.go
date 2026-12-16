package server

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedpush"
	"github.com/bouwerp/aiman/internal/transcript"
)

// FeedOutcomeEvery is how often RunFeedOutcomes runs a pass.
const FeedOutcomeEvery = time.Minute

// feedOutcomePage is how many of a session's newest transcript items a pass
// reads.
const feedOutcomePage = 200

// RunFeedOutcomes decides pushed notes' outcomes and records intel reads
// every FeedOutcomeEvery until ctx ends.
func (s *Server) RunFeedOutcomes(ctx context.Context) {
	tick := time.NewTicker(FeedOutcomeEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		if err := s.FeedOutcomePass(ctx, time.Now()); err != nil {
			log.Printf("feed outcomes: %v", err)
		}
	}
}

// PruneFeedPushNotes deletes push notes pushed before before.
func (s *Server) PruneFeedPushNotes(ctx context.Context, before time.Time) error {
	store, ok := s.repo.(feedPushNoteStore)
	if !ok {
		return nil
	}
	return store.PruneFeedPushNotes(ctx, before)
}

// FeedOutcomePass decides every pending note it can and records intel reads.
// It stores no transcript text: evidence is a tool name, process, pane or a
// fact the note carried.
func (s *Server) FeedOutcomePass(ctx context.Context, now time.Time) error {
	store, ok := s.repo.(feedPushNoteStore)
	if !ok {
		return nil
	}
	pending, err := store.PendingFeedPushNotes(ctx)
	if err != nil {
		return err
	}
	// One read of the stored rows: a session missing from a successful list
	// is gone.
	sessions, err := s.repo.List(ctx)
	if err != nil {
		return err
	}
	byID := make(map[string]*domain.Session, len(sessions))
	for i := range sessions {
		byID[sessions[i].ID] = &sessions[i]
	}
	pages := map[string]feedTurn{}
	var errs []error
	for _, n := range pending {
		res, sess, decided := s.decideFeedNote(n, byID[n.SessionID], now, pages)
		if !decided {
			continue
		}
		if err := store.SetFeedPushOutcome(ctx, n.Note, res.Outcome, res.Evidence, now); err != nil {
			errs = append(errs, err)
			continue
		}
		if sess != nil {
			s.appendEvent(ctx, sess.ID, domain.EventActorAiman, domain.EventFeedPushOutcome,
				map[string]any{"note": n.Note, "outcome": res.Outcome, "evidence": res.Evidence})
		}
	}
	s.feedIntelPass(ctx, sessions, pages)
	return errors.Join(errs...)
}

// feedTurn is a session's newest transcript page, read once per pass.
type feedTurn struct {
	source string
	items  []transcript.Item
}

// feedTurnOf reads the session's newest page; a session with no transcript
// reads as the pane.
func (s *Server) feedTurnOf(sess domain.Session, pages map[string]feedTurn) feedTurn {
	if t, ok := pages[sess.ID]; ok {
		return t
	}
	t := feedTurn{source: transcript.SourcePane}
	if s.transcripts != nil {
		if r, err := s.transcripts.Open(sess, ""); err == nil {
			if page, err := r.Page(nil, feedOutcomePage); err == nil && page.Source != transcript.SourcePane {
				t = feedTurn{source: transcript.SourceTranscript, items: page.Items}
			}
		}
	}
	pages[sess.ID] = t
	return t
}

// decideFeedNote applies the pass's rules to one pending note. sess is nil
// when the session's row is gone; the returned session is nil then too.
func (s *Server) decideFeedNote(n domain.FeedPushNote, sess *domain.Session, now time.Time, pages map[string]feedTurn) (feedpush.OutcomeResult, *domain.Session, bool) {
	gone := sess == nil
	if n.DeliveredAt.IsZero() {
		if gone {
			return feedpush.OutcomeResult{Outcome: feedpush.OutcomeUndelivered}, nil, true
		}
		if sess.AgentEnded {
			return feedpush.OutcomeResult{Outcome: feedpush.OutcomeUndelivered}, sess, true
		}
		return feedpush.OutcomeResult{}, nil, false
	}
	if gone {
		// The row is gone and with it the transcript lookup.
		return feedpush.OutcomeResult{Outcome: feedpush.OutcomeUnknown, Evidence: feedpush.EvidencePane}, nil, true
	}
	turn := s.feedTurnOf(*sess, pages)
	var idle time.Time
	if sess.HookState == domain.AgentStateIdle && sess.HookStateAt.After(n.DeliveredAt) {
		idle = sess.HookStateAt
	}
	res := feedpush.Classify(feedpush.OutcomeInput{Note: n, Source: turn.source, Items: turn.items, IdleAt: idle, Now: now})
	return res, sess, res.Outcome != ""
}

// feedIntelPass records the first agent read of each version of every
// visible, live session's .aiman_intel.md.
func (s *Server) feedIntelPass(ctx context.Context, sessions []domain.Session, pages map[string]feedTurn) {
	for _, sess := range sessions {
		if sess.Role.Hidden() || sess.AgentEnded || sess.WorkingDirectory == "" {
			continue
		}
		file := filepath.Join(sess.WorkingDirectory, feedpush.IntelFileName)
		info, err := os.Stat(file)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		mtime := info.ModTime()
		version := mtime.UTC().Format(time.RFC3339Nano)
		if s.lastIntelVersion(ctx, sess.ID) == version {
			continue
		}
		turn := s.feedTurnOf(sess, pages)
		if turn.source != transcript.SourceTranscript {
			continue
		}
		for _, r := range feedpush.IntelReads(turn.items, sess.WorkingDirectory) {
			if r.At.Before(mtime) {
				continue
			}
			s.appendEvent(ctx, sess.ID, domain.EventActorAiman, domain.EventFeedIntelRead,
				map[string]any{"file": file, "version": version, "tool": r.Tool})
			s.setIntelVersion(sess.ID, version)
			break
		}
	}
}

// lastIntelVersion is the version of the session's newest feed.intel_read
// row, read from the ledger once per serve and kept in memory after.
func (s *Server) lastIntelVersion(ctx context.Context, sessionID string) string {
	s.intelMu.Lock()
	v, ok := s.intelVersions[sessionID]
	s.intelMu.Unlock()
	if ok {
		return v
	}
	lister, ok := s.repo.(sessionEventLister)
	if !ok {
		return ""
	}
	var since int64
	for {
		events, err := lister.ListSessionEvents(ctx, sessionID, since, eventPageSize)
		if err != nil {
			return v // not cached: the next pass reads again
		}
		for _, e := range events {
			since = e.Seq
			if e.Kind != domain.EventFeedIntelRead {
				continue
			}
			var p struct {
				Version string `json:"version"`
			}
			if json.Unmarshal(e.Payload, &p) == nil {
				v = p.Version
			}
		}
		if len(events) < eventPageSize {
			break
		}
	}
	s.setIntelVersion(sessionID, v)
	return v
}

func (s *Server) setIntelVersion(sessionID, version string) {
	s.intelMu.Lock()
	defer s.intelMu.Unlock()
	if s.intelVersions == nil {
		s.intelVersions = map[string]string{}
	}
	s.intelVersions[sessionID] = version
}
