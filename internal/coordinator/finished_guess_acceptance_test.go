package coordinator

// Acceptance tests for quiet-info piece Q1 (docs/specs/quiet-info.md rules
// 1 to 9). Do not edit these in the child session.
//
// Contract assumed:
//
//	Tracker.SteerQuiet func(parentID, text string) // nil falls back to Steer
//
// careAct gives a finished_guess child one part in the parent's children
// note, once per class, recorded as child.verdict. aiman never ends a guess.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

// guessCase is a child that Classify puts in finished_guess for reason.
type guessCase struct {
	reason string
	item   *domain.TodoItem
	child  domain.Session
	facts  ChildFacts
}

func guessCases() []guessCase {
	open := domain.TodoItem{ID: "t1", Text: "piece", State: domain.TodoPending, Ref: "child:c1"}
	byHand := domain.TodoItem{ID: "t1", Text: "piece", State: domain.TodoDone, UpdatedBy: domain.AuthorUser, UpdatedAt: ago(time.Hour), Ref: "child:c1"}
	return []guessCase{
		{ReasonMergedPR, nil, domain.Session{ID: "c1", Name: "idx-a"},
			ChildFacts{Alive: true, State: domain.AgentStateIdle, StateSince: ago(time.Hour), MergedPR: true}},
		{ReasonReportIdle, &open, domain.Session{ID: "c1", Name: "idx-a"},
			ChildFacts{Alive: true, State: domain.AgentStateIdle, StateSince: ago(20 * time.Minute), Report: true}},
		{ReasonEndedReport, &open, domain.Session{ID: "c1", Name: "idx-a", AgentEnded: true},
			ChildFacts{Alive: true, State: domain.AgentStateIdle, StateSince: ago(time.Minute), Report: true}},
		{ReasonClosedByHand, &byHand, domain.Session{ID: "c1", Name: "idx-a"},
			ChildFacts{Alive: true, State: domain.AgentStateIdle, StateSince: ago(time.Minute)}},
	}
}

func (c guessCase) fixture() *careFixture {
	var f *careFixture
	if c.item != nil {
		f = newCareFixture(*c.item)
	} else {
		f = newCareFixture()
	}
	f.addChild(c.child, c.facts)
	f.sample[c.child.ID] = domain.AgentStateIdle
	return f
}

func checkGuessNote(t *testing.T, text, name string) {
	t.Helper()
	if !strings.HasPrefix(text, "[aiman] children: ") || !strings.HasSuffix(text, "Run aiman session children for all.") {
		t.Fatalf("note %q is not a children note", text)
	}
	for _, want := range []string{name + " finished?", "aiman session terminate " + name} {
		if !strings.Contains(text, want) {
			t.Fatalf("note %q lacks %q", text, want)
		}
	}
}

func ledgerHasRow(rows []string, want string) bool {
	for _, r := range rows {
		if r == want {
			return true
		}
	}
	return false
}

// Classify still calls a merged PR a guess: a merged child can have
// follow-up work.
func TestMergedPRStaysAGuess(t *testing.T) {
	c := guessCases()[0]
	f := c.facts
	f.Child = c.child
	got := Classify(f, DefaultCareConfig(), careNow)
	if got.Verdict != VerdictFinishedGuess || got.Reason != ReasonMergedPR {
		t.Fatalf("Classify = %+v, want finished_guess/merged_pr", got)
	}
}

// Each guess reason gives one part naming the child, finished? and the
// terminate command, and records child.verdict. A second pass sends nothing,
// and aiman never terminates the child.
func TestChildPassNotesEachGuessOnce(t *testing.T) {
	for _, c := range guessCases() {
		t.Run(c.reason, func(t *testing.T) {
			f := c.fixture()
			f.tracker.ChildPass(context.Background())

			if v := f.verdicts["c1"]; v.Verdict != VerdictFinishedGuess || v.Reason != c.reason {
				t.Fatalf("verdict %+v, want finished_guess/%s", v, c.reason)
			}
			if len(f.steered) != 1 || f.steered[0].session != "p" {
				t.Fatalf("steered %+v, want one note to p", f.steered)
			}
			checkGuessNote(t, f.steered[0].text, "idx-a")
			row := "p child.verdict child=c1 verdict=finished_guess reason=" + c.reason
			if !ledgerHasRow(f.ledger, row) {
				t.Fatalf("ledger %v lacks %q", f.ledger, row)
			}

			f.advance(time.Minute)
			f.tracker.ChildPass(context.Background())
			if len(f.steered) != 1 {
				t.Fatalf("second pass sent again: %+v", f.steered)
			}
			if len(f.finished) != 0 || len(f.retired) != 0 {
				t.Fatalf("aiman ended a guess: finished %v retired %v", f.finished, f.retired)
			}
		})
	}
}

// A guess class already on the ledger from an earlier serve run is not sent
// again.
func TestChildPassGuessReadsLastSent(t *testing.T) {
	for _, c := range guessCases() {
		t.Run(c.reason, func(t *testing.T) {
			f := c.fixture()
			f.tracker.LastSent = func(_ context.Context, parentID, childID string) Verdict {
				if parentID == "p" && childID == "c1" {
					return VerdictFinishedGuess
				}
				return ""
			}
			f.tracker.ChildPass(context.Background())
			if len(f.steered) != 0 {
				t.Fatalf("steered %+v after a restart", f.steered)
			}
			if len(f.finished) != 0 {
				t.Fatalf("finished %v", f.finished)
			}
		})
	}
}

// A guess that goes back to working, then is a guess again, is sent again.
func TestChildPassGuessFiresAgainAfterWorking(t *testing.T) {
	c := guessCases()[1] // report_idle
	f := c.fixture()
	f.tracker.ChildPass(context.Background())
	if len(f.steered) != 1 {
		t.Fatalf("steered %+v, want one note", f.steered)
	}

	f.mu.Lock()
	f.facts["c1"] = ChildFacts{Alive: true, State: domain.AgentStateWorking, LastOutput: f.now, Report: true}
	f.mu.Unlock()
	f.tracker.ChildPass(context.Background())
	if v := f.verdicts["c1"]; v.Verdict != VerdictWorking {
		t.Fatalf("verdict %+v, want working", v)
	}
	if len(f.steered) != 1 {
		t.Fatalf("a working verdict sent a note: %+v", f.steered)
	}

	f.advance(30 * time.Minute)
	f.mu.Lock()
	f.facts["c1"] = ChildFacts{Alive: true, State: domain.AgentStateIdle, StateSince: f.now.Add(-20 * time.Minute), Report: true}
	f.mu.Unlock()
	f.tracker.ChildPass(context.Background())
	if len(f.steered) != 2 {
		t.Fatalf("steered %+v, want the guess sent again", f.steered)
	}
	checkGuessNote(t, f.steered[1].text, "idx-a")

	want := []string{
		"p child.verdict child=c1 verdict=finished_guess reason=report_idle",
		"p child.verdict child=c1 verdict=working",
		"p child.verdict child=c1 verdict=finished_guess reason=report_idle",
	}
	var got []string
	for _, r := range f.ledger {
		if strings.Contains(r, " child.verdict ") {
			got = append(got, r)
		}
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("ledger\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(f.finished) != 0 {
		t.Fatalf("finished %v", f.finished)
	}
}

// A landed child is still terminated after a fresh idle sample and is not
// reported as finished?; a merged-PR child beside it is reported, not ended.
func TestChildPassLandedFinishedGuessReported(t *testing.T) {
	f := newCareFixture(landedItem())
	f.addChild(domain.Session{ID: "c1", Name: "idx-a"}, ChildFacts{Alive: true, State: domain.AgentStateIdle, StateSince: ago(time.Hour)})
	f.addChild(domain.Session{ID: "c2", Name: "idx-b"}, ChildFacts{Alive: true, State: domain.AgentStateIdle, StateSince: ago(time.Hour), MergedPR: true})
	f.sample["c1"] = domain.AgentStateIdle
	f.sample["c2"] = domain.AgentStateIdle
	f.tracker.ChildPass(context.Background())

	if len(f.finished) != 1 || f.finished[0] != "c1" {
		t.Fatalf("finished %v, want [c1] only", f.finished)
	}
	if len(f.steered) != 1 {
		t.Fatalf("steered %+v, want one note", f.steered)
	}
	text := f.steered[0].text
	checkGuessNote(t, text, "idx-b")
	if strings.Contains(text, "idx-a finished?") {
		t.Fatalf("note %q reports the landed child as a guess", text)
	}
}

// The children note asks for action, so it is a wake note even when
// SteerQuiet is set.
func TestChildPassGuessNoteIsWake(t *testing.T) {
	c := guessCases()[0]
	f := c.fixture()
	var quiet []string
	f.tracker.SteerQuiet = func(_, text string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		quiet = append(quiet, text)
	}
	f.tracker.ChildPass(context.Background())
	if len(quiet) != 0 {
		t.Fatalf("children note sent quiet: %q", quiet)
	}
	if len(f.steered) != 1 {
		t.Fatalf("steered %+v, want one wake note", f.steered)
	}
}
