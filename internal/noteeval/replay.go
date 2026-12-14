package noteeval

import (
	"context"
	"fmt"
	"math/rand"
	"sort"
	"time"

	"github.com/bouwerp/aiman/internal/contextstore"
	"github.com/bouwerp/aiman/internal/transcript"
)

// Turn is one transcript item.
type Turn = transcript.Item

// Session is one stored session after the split.
type Session struct {
	ID, Repo, Agent, Issue string
	Start                  time.Time
	Task                   string
	Paths                  []string
	Gets                   []string // note ids it fetched, in order
	Turns                  []transcript.Item
}

// packTaskRunes bounds the task text of a pack request.
const packTaskRunes = 2000

// PackRequestFor is the pack request a session would have made at start.
func PackRequestFor(s Session, banks []string) contextstore.PackRequest {
	// The task file, else the first prompt (a gone worktree has no task file).
	task := []rune(Query(s))
	if len(task) > packTaskRunes {
		task = task[:packTaskRunes]
	}
	return contextstore.PackRequest{
		Banks:     banks,
		Task:      string(task),
		Issue:     s.Issue,
		Paths:     s.Paths,
		CountUses: true,
	}
}

// ReplayOptions configures Replay.
type ReplayOptions struct {
	Notes  *contextstore.Notes
	SetNow func(time.Time)
	// Banks picks a session's banks; nil is its repo bank.
	Banks func(Session) []string
}

// Replayed is one session's pack.
type Replayed struct {
	Session string
	Pack    contextstore.PackResult
}

// Replay runs the sessions in Start order against the store (spec 21.3):
// set the clock, run the janitor, build the pack, then apply each get one
// minute after the previous event.
func Replay(ctx context.Context, o ReplayOptions, sessions []Session) ([]Replayed, error) {
	ordered := append([]Session(nil), sessions...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].Start.Before(ordered[j].Start) })
	out := make([]Replayed, 0, len(ordered))
	for _, s := range ordered {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		o.SetNow(s.Start)
		if _, err := o.Notes.Janitor(ctx); err != nil {
			return out, fmt.Errorf("noteeval: janitor before %s: %w", s.ID, err)
		}
		banks := []string{contextstore.RepoBank(s.Repo)}
		if o.Banks != nil {
			banks = o.Banks(s)
		}
		pack, err := o.Notes.Pack(ctx, PackRequestFor(s, banks))
		if err != nil {
			return out, fmt.Errorf("noteeval: pack for %s: %w", s.ID, err)
		}
		for i, id := range s.Gets {
			o.SetNow(s.Start.Add(time.Duration(i+1) * time.Minute))
			if _, err := o.Notes.Use(ctx, id, contextstore.UseGet); err != nil {
				return out, fmt.Errorf("noteeval: get %s in %s: %w", id, s.ID, err)
			}
		}
		out = append(out, Replayed{Session: s.ID, Pack: pack})
	}
	return out, nil
}

// Injected is a note a pack put in front of a session.
type Injected struct{ NoteID, Session, Kind string }

// InjectedFrom lists, per replay in order, the hot ids then the match ids.
func InjectedFrom(r []Replayed) []Injected {
	var out []Injected
	for _, x := range r {
		for _, id := range x.Pack.Hot {
			out = append(out, Injected{id, x.Session, "hot"})
		}
		for _, id := range x.Pack.Matches {
			out = append(out, Injected{id, x.Session, "match"})
		}
	}
	return out
}

// HarmSample keeps the first occurrence of each note id and returns at most
// n of them, chosen by a source seeded with seed. Fewer than n returns all,
// in input order.
func HarmSample(in []Injected, n int, seed int64) []Injected {
	seen := map[string]bool{}
	var uniq []Injected
	for _, x := range in {
		if !seen[x.NoteID] {
			seen[x.NoteID] = true
			uniq = append(uniq, x)
		}
	}
	if n <= 0 || len(uniq) <= n {
		return uniq
	}
	idx := rand.New(rand.NewSource(seed)).Perm(len(uniq))[:n] //nolint:gosec // G404: a reproducible sample, not a secret
	sort.Ints(idx)
	out := make([]Injected, 0, n)
	for _, i := range idx {
		out = append(out, uniq[i])
	}
	return out
}
