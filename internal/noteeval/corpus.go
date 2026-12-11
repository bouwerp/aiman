// Package noteeval measures whether the note packs of a host would have
// helped its later sessions (docs/specs/memory-notes.md section 21). It
// builds a corpus from stored notes, replays the sessions after a split
// through the real tier ranker and pack builder, has a judge score the
// injected notes, samples them for harm and applies the decision rule.
package noteeval

import (
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

// CorpusNote is one stored note.
type CorpusNote struct {
	Entry  domain.ContextEntry
	Source domain.NoteSource
}

// Candidate is one handover candidate from a run record.
type Candidate struct {
	Title, Body, Session string
	At                   time.Time
}

// Corpus is the notes before the split, by source.
type Corpus struct {
	Agent, Native, Handover, Episodes []domain.ContextEntry
	Dropped                           int
}

// Total is the number of notes in the corpus.
func (c Corpus) Total() int {
	return len(c.Agent) + len(c.Native) + len(c.Handover) + len(c.Episodes)
}

func fold(s string) string { return strings.Join(strings.Fields(strings.ToLower(s)), " ") }

// BuildCorpus sorts the notes created before split by source (spec 21.2).
// A note whose folded title equals a candidate's is Handover; else a
// handover or review note is Episodes, a native note is Native and the rest
// is Agent. Dropped counts candidates that match no stored note.
func BuildCorpus(notes []CorpusNote, candidates []Candidate, split time.Time) Corpus {
	titles := map[string]bool{}
	for _, c := range candidates {
		titles[fold(c.Title)] = true
	}
	var c Corpus
	matched := map[string]bool{}
	for _, n := range notes {
		if !n.Entry.CreatedAt.Before(split) {
			continue
		}
		key := fold(n.Entry.Title)
		switch {
		case titles[key]:
			matched[key] = true
			c.Handover = append(c.Handover, n.Entry)
		case n.Entry.Type == domain.ContextTypeHandover || n.Entry.Type == domain.ContextTypeReview:
			c.Episodes = append(c.Episodes, n.Entry)
		case n.Source == domain.NoteSourceNative:
			c.Native = append(c.Native, n.Entry)
		default:
			c.Agent = append(c.Agent, n.Entry)
		}
	}
	for _, cand := range candidates {
		if !matched[fold(cand.Title)] {
			c.Dropped++
		}
	}
	return c
}
