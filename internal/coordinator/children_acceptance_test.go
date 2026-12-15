package coordinator

// Acceptance tests for CHILD-CARE piece A (docs/specs/CHILD-CARE.md). Do not
// edit these in the child session.

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

var careNow = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return careNow.Add(-d) }

func TestClassifyChildren(t *testing.T) {
	child := domain.Session{ID: "c1", Name: "c1", ParentID: "p"}
	consult := domain.Session{ID: "k1", ParentID: "p", Role: domain.SessionRoleConsult}
	reviewer := domain.Session{ID: "r1", ParentID: "p", Role: domain.SessionRoleReviewer}
	byAiman := &domain.TodoItem{ID: "t1", State: domain.TodoDone, UpdatedBy: domain.AuthorAiman, UpdatedAt: ago(time.Hour), Ref: "child:c1"}
	byHand := &domain.TodoItem{ID: "t1", State: domain.TodoDone, UpdatedBy: domain.AuthorUser, UpdatedAt: ago(time.Hour), Ref: "child:c1"}
	dropped := &domain.TodoItem{ID: "t1", State: domain.TodoDropped, UpdatedBy: domain.AuthorAgent, UpdatedAt: ago(time.Hour), Ref: "child:c1"}
	open := &domain.TodoItem{ID: "t1", State: domain.TodoPending, Ref: "child:c1"}
	ended := child
	ended.AgentEnded = true

	cases := []struct {
		name   string
		f      ChildFacts
		want   Verdict
		reason string
		since  time.Time
	}{
		{"orphan consult", ChildFacts{Child: consult, ParentGone: true, Alive: false}, VerdictFinished, ReasonOrphanHelper, time.Time{}},
		{"consult with parent", ChildFacts{Child: consult, Alive: true, State: domain.AgentStateWorking}, VerdictWorking, "", time.Time{}},
		{"other helper", ChildFacts{Child: reviewer, ParentGone: true}, VerdictWorking, "", time.Time{}},
		{"landed", ChildFacts{Child: child, Item: byAiman, Alive: true, State: domain.AgentStateWorking}, VerdictFinished, ReasonLanded, byAiman.UpdatedAt},
		{"question", ChildFacts{Child: child, Item: open, Alive: true, State: domain.AgentStateIdle, StateSince: ago(6 * time.Minute), Question: true}, VerdictBlocked, ReasonQuestion, ago(6 * time.Minute)},
		{"question too young", ChildFacts{Child: child, Item: open, Alive: true, State: domain.AgentStateIdle, StateSince: ago(4 * time.Minute), Question: true}, VerdictWorking, "", time.Time{}},
		{"question in open turn", ChildFacts{Child: child, Item: open, Alive: true, State: domain.AgentStateIdle, StateSince: ago(30 * time.Minute), Question: true, TurnOpen: true}, VerdictWorking, "", time.Time{}},
		{"closed by hand", ChildFacts{Child: child, Item: byHand, Alive: true, State: domain.AgentStateIdle, StateSince: ago(time.Minute)}, VerdictFinishedGuess, ReasonClosedByHand, byHand.UpdatedAt},
		{"dropped", ChildFacts{Child: child, Item: dropped, Alive: true, State: domain.AgentStateIdle}, VerdictFinishedGuess, ReasonClosedByHand, dropped.UpdatedAt},
		{"merged PR, no link", ChildFacts{Child: child, MergedPR: true, Alive: true, State: domain.AgentStateIdle}, VerdictFinishedGuess, ReasonMergedPR, time.Time{}},
		{"merged PR, open link", ChildFacts{Child: child, Item: open, MergedPR: true, Alive: true, State: domain.AgentStateWorking, LastOutput: ago(time.Minute)}, VerdictWorking, "", time.Time{}},
		{"ended with report", ChildFacts{Child: ended, Item: open, Report: true, Alive: true, State: domain.AgentStateIdle, StateSince: ago(time.Minute)}, VerdictFinishedGuess, ReasonEndedReport, ago(time.Minute)},
		{"gone with report", ChildFacts{Child: child, Item: open, Report: true, Alive: false, StateSince: ago(2 * time.Minute)}, VerdictFinishedGuess, ReasonEndedReport, ago(2 * time.Minute)},
		{"report, idle 10m", ChildFacts{Child: child, Item: open, Report: true, Alive: true, State: domain.AgentStateIdle, StateSince: ago(10 * time.Minute)}, VerdictFinishedGuess, ReasonReportIdle, ago(10 * time.Minute)},
		{"report, idle 9m", ChildFacts{Child: child, Item: open, Report: true, Alive: true, State: domain.AgentStateIdle, StateSince: ago(9 * time.Minute)}, VerdictWorking, "", time.Time{}},
		{"dead, no report", ChildFacts{Child: child, Item: open, Alive: true, State: domain.AgentStateExited, StateSince: ago(3 * time.Minute)}, VerdictStalled, ReasonDeadNoReport, ago(3 * time.Minute)},
		{"CI running", ChildFacts{Child: child, Item: open, Alive: true, State: domain.AgentStateIdle, StateSince: ago(time.Hour), CIRunning: true}, VerdictWorking, "", time.Time{}},
		{"background", ChildFacts{Child: child, Item: open, Alive: true, State: domain.AgentStateWaitingBackground, StateSince: ago(time.Hour), LastOutput: ago(time.Hour)}, VerdictWorking, "", time.Time{}},
		{"idle, no report", ChildFacts{Child: child, Item: open, Alive: true, State: domain.AgentStateIdle, StateSince: ago(15 * time.Minute)}, VerdictStalled, ReasonIdleNoReport, ago(15 * time.Minute)},
		{"idle, open turn", ChildFacts{Child: child, Item: open, Alive: true, State: domain.AgentStateIdle, StateSince: ago(time.Hour), TurnOpen: true}, VerdictWorking, "", time.Time{}},
		{"silent", ChildFacts{Child: child, Item: open, Alive: true, State: domain.AgentStateWorking, TurnOpen: true, LastOutput: ago(45 * time.Minute)}, VerdictStalled, ReasonSilent, ago(45 * time.Minute)},
		{"long build", ChildFacts{Child: child, Item: open, Alive: true, State: domain.AgentStateWorking, TurnOpen: true, LastOutput: ago(44 * time.Minute)}, VerdictWorking, "", time.Time{}},
		{"menu", ChildFacts{Child: child, Item: open, Alive: true, State: domain.AgentStateWaitingInput, StateSince: ago(time.Hour)}, VerdictWorking, "", time.Time{}},
	}
	for _, c := range cases {
		got := Classify(c.f, DefaultCareConfig(), careNow)
		if got.Verdict != c.want || got.Reason != c.reason || !got.Since.Equal(c.since) {
			t.Errorf("%s: got %+v, want %s/%s since %v", c.name, got, c.want, c.reason, c.since)
		}
	}
}

func TestDefaultCareConfig(t *testing.T) {
	c := DefaultCareConfig()
	if !c.Auto || c.BlockedAfter != 5*time.Minute || c.StalledAfter != 15*time.Minute ||
		c.SilentAfter != 45*time.Minute || c.FinishedAfter != 10*time.Minute {
		t.Fatalf("defaults %+v", c)
	}
	if ChildInterval != time.Minute || FinishRetry != 10*time.Minute {
		t.Fatalf("intervals %v %v", ChildInterval, FinishRetry)
	}
}

// careFixture is a tracker with fakes for ChildPass.
type careFixture struct {
	mu       sync.Mutex
	now      time.Time
	sessions []domain.Session
	facts    map[string]ChildFacts
	sample   map[string]domain.AgentState
	finished []string
	finErr   error
	retired  []string
	steered  []steerNote
	ledger   []string
	verdicts map[string]ChildVerdict
	tracker  *Tracker
}

func newCareFixture(items ...domain.TodoItem) *careFixture {
	f := &careFixture{
		now:    careNow,
		facts:  map[string]ChildFacts{},
		sample: map[string]domain.AgentState{},
	}
	todos := &fakeTodos{lists: map[string]domain.TodoList{"p": {SessionID: "p", Items: items}}}
	f.sessions = []domain.Session{{ID: "p", Name: "coord"}}
	f.tracker = &Tracker{
		Todos:    todos,
		Sessions: func() ([]domain.Session, error) { return f.sessions, nil },
		Now:      func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now },
		Probe: func(_ context.Context, c domain.Session) (ChildFacts, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			fa, ok := f.facts[c.ID]
			if !ok {
				return ChildFacts{}, errors.New("no facts")
			}
			return fa, nil
		},
		Sample: func(_ context.Context, c domain.Session) (domain.AgentState, error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.sample[c.ID], nil
		},
		Finish: func(_ context.Context, c domain.Session) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.finished = append(f.finished, c.ID)
			return f.finErr
		},
		Retire: func(_ context.Context, c domain.Session) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.retired = append(f.retired, c.ID)
		},
		Steer: func(id, text string) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.steered = append(f.steered, steerNote{session: id, text: text})
		},
		Ledger: func(_ context.Context, id string, kind domain.EventKind, payload map[string]any) {
			f.mu.Lock()
			defer f.mu.Unlock()
			row := id + " " + string(kind)
			for _, k := range []string{"child", "verdict", "reason"} {
				if v, ok := payload[k]; ok {
					row += " " + k + "=" + toString(v)
				}
			}
			f.ledger = append(f.ledger, row)
		},
		OnVerdicts: func(v map[string]ChildVerdict) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.verdicts = v
		},
	}
	return f
}

func toString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case Verdict:
		return string(x)
	default:
		return "?"
	}
}

func (f *careFixture) addChild(s domain.Session, facts ChildFacts) {
	if s.ParentID == "" {
		s.ParentID = "p"
	}
	f.sessions = append(f.sessions, s)
	f.facts[s.ID] = facts
}

func (f *careFixture) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

func landedItem() domain.TodoItem {
	return domain.TodoItem{ID: "t1", Text: "piece", State: domain.TodoDone, UpdatedBy: domain.AuthorAiman, UpdatedAt: ago(time.Hour), Ref: "child:c1"}
}

// A landed child is terminated only after a fresh idle sample.
func TestChildPassFinishesLandedChildOnFreshIdle(t *testing.T) {
	f := newCareFixture(landedItem())
	f.addChild(domain.Session{ID: "c1", Name: "idx-a"}, ChildFacts{Alive: true, State: domain.AgentStateIdle, StateSince: ago(time.Hour)})
	f.sample["c1"] = domain.AgentStateWorking
	f.tracker.ChildPass(context.Background())
	if len(f.finished) != 0 {
		t.Fatalf("finished while the fresh sample is working: %v", f.finished)
	}
	f.sample["c1"] = domain.AgentStateIdle
	f.tracker.ChildPass(context.Background())
	if len(f.finished) != 1 || f.finished[0] != "c1" {
		t.Fatalf("finished %v, want [c1]", f.finished)
	}
	found := false
	for _, r := range f.ledger {
		if r == "p child.finished child=c1 reason=landed" {
			found = true
		}
	}
	if !found {
		t.Fatalf("ledger %v", f.ledger)
	}
	if v := f.verdicts["c1"]; v.Verdict != VerdictFinished || v.Reason != ReasonLanded {
		t.Fatalf("verdicts %+v", f.verdicts)
	}
}

// waiting_input and waiting_background never count as a fresh idle sample.
func TestChildPassWaitsOnBusySamples(t *testing.T) {
	for _, st := range []domain.AgentState{domain.AgentStateWaitingInput, domain.AgentStateWaitingBackground, domain.AgentStateUnknown} {
		f := newCareFixture(landedItem())
		f.addChild(domain.Session{ID: "c1", Name: "idx-a"}, ChildFacts{Alive: true, State: domain.AgentStateIdle})
		f.sample["c1"] = st
		f.tracker.ChildPass(context.Background())
		if len(f.finished) != 0 {
			t.Fatalf("%s: finished %v", st, f.finished)
		}
	}
	f := newCareFixture(landedItem())
	f.addChild(domain.Session{ID: "c1", Name: "idx-a"}, ChildFacts{Alive: true, State: domain.AgentStateIdle})
	f.sample["c1"] = domain.AgentStateExited
	f.tracker.ChildPass(context.Background())
	if len(f.finished) != 1 {
		t.Fatalf("exited sample: finished %v", f.finished)
	}
}

// A refusal is retried no sooner than FinishRetry, and the coordinator hears
// it once per error text.
func TestChildPassRetriesARefusal(t *testing.T) {
	f := newCareFixture(landedItem())
	f.addChild(domain.Session{ID: "c1", Name: "idx-a"}, ChildFacts{Alive: true, State: domain.AgentStateIdle})
	f.sample["c1"] = domain.AgentStateIdle
	f.finErr = errors.New("worktree_dirty")
	f.tracker.ChildPass(context.Background())
	f.advance(5 * time.Minute)
	f.tracker.ChildPass(context.Background())
	if len(f.finished) != 1 {
		t.Fatalf("tried %d times within FinishRetry", len(f.finished))
	}
	f.advance(6 * time.Minute)
	f.tracker.ChildPass(context.Background())
	if len(f.finished) != 2 {
		t.Fatalf("tried %d times after FinishRetry, want 2", len(f.finished))
	}
	if len(f.steered) != 1 || f.steered[0].session != "p" ||
		!strings.Contains(f.steered[0].text, "idx-a finished, terminate refused: worktree_dirty") ||
		!strings.HasPrefix(f.steered[0].text, "[aiman] children: ") ||
		!strings.HasSuffix(f.steered[0].text, "Run aiman session children for all.") {
		t.Fatalf("steered %+v", f.steered)
	}
}

// An orphan consult is retired without a sample, even when Finish is nil
// (keep_landed_children).
func TestChildPassRetiresOrphanHelper(t *testing.T) {
	f := newCareFixture()
	f.tracker.Finish = nil
	f.tracker.Sample = nil
	f.addChild(domain.Session{ID: "k1", ParentID: "gone", Role: domain.SessionRoleConsult}, ChildFacts{})
	f.tracker.ChildPass(context.Background())
	if len(f.retired) != 1 || f.retired[0] != "k1" {
		t.Fatalf("retired %v", f.retired)
	}
	if len(f.steered) != 0 {
		t.Fatalf("an orphan helper is never in a note: %+v", f.steered)
	}
}

// A guess is never terminated and never in a note.
func TestChildPassNeverEndsAGuess(t *testing.T) {
	f := newCareFixture(domain.TodoItem{ID: "t1", State: domain.TodoDone, UpdatedBy: domain.AuthorUser, UpdatedAt: ago(time.Hour), Ref: "child:c1"})
	f.addChild(domain.Session{ID: "c1", Name: "idx-a"}, ChildFacts{Alive: true, State: domain.AgentStateIdle})
	f.addChild(domain.Session{ID: "c2", Name: "idx-b"}, ChildFacts{Alive: true, State: domain.AgentStateIdle, MergedPR: true})
	f.sample["c1"] = domain.AgentStateIdle
	f.sample["c2"] = domain.AgentStateIdle
	f.tracker.ChildPass(context.Background())
	if len(f.finished) != 0 || len(f.retired) != 0 {
		t.Fatalf("finished %v retired %v", f.finished, f.retired)
	}
	// quiet-info Q1: guesses are named once in the parent's children note.
	if len(f.steered) != 1 {
		t.Fatalf("steered %+v, want one children note naming both guesses", f.steered)
	}
	if f.verdicts["c1"].Verdict != VerdictFinishedGuess || f.verdicts["c2"].Verdict != VerdictFinishedGuess {
		t.Fatalf("verdicts %+v", f.verdicts)
	}
}

// Auto off computes verdicts and notes but ends nothing.
func TestChildPassAutoOff(t *testing.T) {
	f := newCareFixture(landedItem())
	f.tracker.Care = func() CareConfig { c := DefaultCareConfig(); c.Auto = false; return c }
	f.addChild(domain.Session{ID: "c1", Name: "idx-a"}, ChildFacts{Alive: true, State: domain.AgentStateIdle})
	f.addChild(domain.Session{ID: "k1", ParentID: "gone", Role: domain.SessionRoleConsult}, ChildFacts{})
	f.sample["c1"] = domain.AgentStateIdle
	f.tracker.ChildPass(context.Background())
	if len(f.finished) != 0 || len(f.retired) != 0 {
		t.Fatalf("finished %v retired %v", f.finished, f.retired)
	}
	if f.verdicts["c1"].Verdict != VerdictFinished {
		t.Fatalf("verdicts %+v", f.verdicts)
	}
}

// One note per parent per pass; a class fires again only after a working
// verdict, and each send and reset is on the ledger.
func TestChildPassSteersOncePerClass(t *testing.T) {
	f := newCareFixture(
		domain.TodoItem{ID: "t1", State: domain.TodoActive, Ref: "child:c1"},
		domain.TodoItem{ID: "t2", State: domain.TodoPending, Ref: "child:c2"},
	)
	f.addChild(domain.Session{ID: "c1", Name: "fh-p3"}, ChildFacts{Alive: true, State: domain.AgentStateIdle, StateSince: ago(6 * time.Minute), Question: true})
	f.addChild(domain.Session{ID: "c2", Name: "feeds-f3"}, ChildFacts{Alive: true, State: domain.AgentStateIdle, StateSince: ago(18 * time.Minute)})
	f.tracker.ChildPass(context.Background())
	want := "[aiman] children: fh-p3 blocked (question 6m); feeds-f3 stalled (idle, no report 18m). Run aiman session children for all."
	if len(f.steered) != 1 || f.steered[0].text != want {
		t.Fatalf("steered %+v\nwant %q", f.steered, want)
	}
	f.tracker.ChildPass(context.Background())
	if len(f.steered) != 1 {
		t.Fatalf("repeated a sent class: %+v", f.steered)
	}
	f.mu.Lock()
	f.facts["c2"] = ChildFacts{Alive: true, State: domain.AgentStateWorking, LastOutput: f.now}
	f.mu.Unlock()
	f.tracker.ChildPass(context.Background())
	f.mu.Lock()
	f.facts["c2"] = ChildFacts{Alive: true, State: domain.AgentStateIdle, StateSince: f.now.Add(-time.Hour - 5*time.Minute)}
	f.mu.Unlock()
	f.tracker.ChildPass(context.Background())
	if len(f.steered) != 2 || f.steered[1].text != "[aiman] children: feeds-f3 stalled (idle, no report 1h5m). Run aiman session children for all." {
		t.Fatalf("steered %+v", f.steered)
	}
	wantRows := []string{
		"p child.verdict child=c1 verdict=blocked reason=question",
		"p child.verdict child=c2 verdict=stalled reason=idle_no_report",
		"p child.verdict child=c2 verdict=working",
		"p child.verdict child=c2 verdict=stalled reason=idle_no_report",
	}
	if strings.Join(f.ledger, "\n") != strings.Join(wantRows, "\n") {
		t.Fatalf("ledger\n%s\nwant\n%s", strings.Join(f.ledger, "\n"), strings.Join(wantRows, "\n"))
	}
}

// A class already on the ledger from an earlier serve run is not sent again.
func TestChildPassReadsLastSentFromTheLedger(t *testing.T) {
	f := newCareFixture(domain.TodoItem{ID: "t1", State: domain.TodoActive, Ref: "child:c1"})
	f.addChild(domain.Session{ID: "c1", Name: "fh-p3"}, ChildFacts{Alive: true, State: domain.AgentStateIdle, StateSince: ago(20 * time.Minute)})
	f.tracker.LastSent = func(_ context.Context, parentID, childID string) Verdict {
		if parentID == "p" && childID == "c1" {
			return VerdictStalled
		}
		return ""
	}
	f.tracker.ChildPass(context.Background())
	if len(f.steered) != 0 {
		t.Fatalf("steered %+v", f.steered)
	}
}
