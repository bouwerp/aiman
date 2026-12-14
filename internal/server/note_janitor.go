package server

import (
	"context"
	"log"
	"time"

	"github.com/bouwerp/aiman/internal/contextstore"
)

// NoteJanitorEvery is how often serve runs the note janitor.
const NoteJanitorEvery = time.Hour

// RunNoteJanitorOnce checks the anchors of every anchored note of a repo
// bank, then runs the store's janitor (spec 18.1). A failed anchor check of
// one note is logged and the rest go on.
func (s *Server) RunNoteJanitorOnce(ctx context.Context) error {
	n := s.notesStore()
	if n == nil {
		return nil
	}
	if g, clone := s.anchorWiring(); g != nil && clone != nil {
		list, err := n.Anchored(ctx)
		if err != nil {
			return err
		}
		for _, note := range list {
			repo := note.Prov.Repo
			if repo == "" {
				repo = repoSlugOfBank(note.Tier.Bank)
			}
			if repo == "" {
				continue
			}
			a := CheckAnchor(ctx, g, clone(repo), note)
			if err := n.SetAnchor(ctx, note.Entry.ID, a); err != nil {
				log.Printf("notes: storing the anchor of %s: %v", note.Entry.ID, err)
			}
		}
	}
	rep, err := n.Janitor(ctx)
	if err != nil {
		return err
	}
	if rep != (contextstore.JanitorReport{}) {
		log.Printf("notes: janitor demoted %d, capped %d, expired %d, pruned %d uses", rep.Demoted, rep.Capped, rep.Expired, rep.Pruned)
	}
	return nil
}

// RunNoteJanitor runs the janitor every NoteJanitorEvery until ctx ends. It
// never runs on a hook's path.
func (s *Server) RunNoteJanitor(ctx context.Context) {
	t := time.NewTicker(NoteJanitorEvery)
	defer t.Stop()
	for {
		if err := s.RunNoteJanitorOnce(ctx); err != nil && ctx.Err() == nil {
			log.Printf("notes: janitor: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
