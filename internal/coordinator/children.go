package coordinator

import (
	"context"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

// Verdict is the child-care class of one child session.
type Verdict string

// Child-care verdicts.
const (
	VerdictWorking       Verdict = "working"
	VerdictBlocked       Verdict = "blocked"
	VerdictStalled       Verdict = "stalled"
	VerdictFinishedGuess Verdict = "finished_guess"
	VerdictFinished      Verdict = "finished"
)

// Reason classes. Working has no reason.
const (
	ReasonOrphanHelper = "orphan_helper"     // finished
	ReasonLanded       = "landed"            // finished
	ReasonClosedByHand = "closed_by_hand"    // finished_guess
	ReasonMergedPR     = "merged_pr"         // finished_guess
	ReasonEndedReport  = "ended_with_report" // finished_guess
	ReasonReportIdle   = "report_idle"       // finished_guess
	ReasonQuestion     = "question"          // blocked
	ReasonDeadNoReport = "dead_no_report"    // stalled
	ReasonIdleNoReport = "idle_no_report"    // stalled
	ReasonSilent       = "silent"            // stalled
)

const (
	// ChildInterval is how often serve runs the child-care pass.
	ChildInterval = time.Minute
	// FinishRetry is the least time between two terminate attempts of one
	// landed child after a refusal.
	FinishRetry = 10 * time.Minute
)

// ChildVerdict is a child's class, why, and since when.
type ChildVerdict struct {
	Verdict Verdict   `json:"verdict"`
	Reason  string    `json:"reason,omitempty"`
	Since   time.Time `json:"since,omitempty"`
}

// CareConfig holds the child-care thresholds (coordinator.child_care).
type CareConfig struct {
	Auto          bool
	BlockedAfter  time.Duration
	StalledAfter  time.Duration
	SilentAfter   time.Duration
	FinishedAfter time.Duration
}

// DefaultCareConfig is the child-care setting when none is configured.
func DefaultCareConfig() CareConfig {
	return CareConfig{
		Auto:          true,
		BlockedAfter:  5 * time.Minute,
		StalledAfter:  15 * time.Minute,
		SilentAfter:   45 * time.Minute,
		FinishedAfter: 10 * time.Minute,
	}
}

// ChildFacts is what Classify reads. The tracker sets Child, ParentGone and
// Item; serve's Probe sets the rest.
type ChildFacts struct {
	Child      domain.Session
	ParentGone bool             // Child.ParentID names no stored session
	Item       *domain.TodoItem // the parent's item whose Ref is child:<id>; nil when none
	State      domain.AgentState
	StateSince time.Time // when the child entered State; zero is unknown
	TurnOpen   bool      // agenthook.TurnOpen
	LastOutput time.Time // holder's last output; zero is unknown
	Question   bool      // the last turn ends in a question
	Report     bool      // .aiman_report.md passes ValidateReport
	MergedPR   bool      // the child's branch has a merged PR
	CIRunning  bool      // a local CI run is queued or running
	Alive      bool      // the terminal holder runs
}

// Classify sorts one child into a verdict by the first rule of the
// CHILD-CARE table that holds. A zero StateSince never satisfies an "idle
// for" threshold.
func Classify(f ChildFacts, cfg CareConfig, now time.Time) ChildVerdict {
	idle := f.State == domain.AgentStateIdle
	idleFor := func(d time.Duration) bool {
		return idle && !f.StateSince.IsZero() && now.Sub(f.StateSince) >= d
	}
	ended := f.Child.AgentEnded || f.State == domain.AgentStateExited || !f.Alive
	closed := f.Item != nil && (f.Item.State == domain.TodoDone || f.Item.State == domain.TodoDropped)
	switch {
	case f.Child.Role == domain.SessionRoleConsult && f.ParentGone:
		return ChildVerdict{Verdict: VerdictFinished, Reason: ReasonOrphanHelper}
	case f.Child.Role.Hidden():
		return ChildVerdict{Verdict: VerdictWorking}
	case closed && f.Item.State == domain.TodoDone && f.Item.UpdatedBy == domain.AuthorAiman:
		return ChildVerdict{Verdict: VerdictFinished, Reason: ReasonLanded, Since: f.Item.UpdatedAt}
	case f.Question && !f.TurnOpen && idleFor(cfg.BlockedAfter):
		return ChildVerdict{Verdict: VerdictBlocked, Reason: ReasonQuestion, Since: f.StateSince}
	case closed:
		return ChildVerdict{Verdict: VerdictFinishedGuess, Reason: ReasonClosedByHand, Since: f.Item.UpdatedAt}
	case f.Item == nil && f.MergedPR:
		return ChildVerdict{Verdict: VerdictFinishedGuess, Reason: ReasonMergedPR}
	case f.Report && ended:
		return ChildVerdict{Verdict: VerdictFinishedGuess, Reason: ReasonEndedReport, Since: f.StateSince}
	case f.Report && idleFor(cfg.FinishedAfter):
		return ChildVerdict{Verdict: VerdictFinishedGuess, Reason: ReasonReportIdle, Since: f.StateSince}
	case ended:
		return ChildVerdict{Verdict: VerdictStalled, Reason: ReasonDeadNoReport, Since: f.StateSince}
	case f.CIRunning || f.State == domain.AgentStateWaitingBackground:
		return ChildVerdict{Verdict: VerdictWorking}
	case !f.TurnOpen && !f.Report && idleFor(cfg.StalledAfter):
		return ChildVerdict{Verdict: VerdictStalled, Reason: ReasonIdleNoReport, Since: f.StateSince}
	case f.State == domain.AgentStateWorking && !f.LastOutput.IsZero() && now.Sub(f.LastOutput) >= cfg.SilentAfter:
		return ChildVerdict{Verdict: VerdictStalled, Reason: ReasonSilent, Since: f.LastOutput}
	}
	return ChildVerdict{Verdict: VerdictWorking}
}

// careState is what ChildPass remembers within one serve run.
type careState struct {
	mu sync.Mutex
	// sent is the last blocked or stalled class sent per child; loaded
	// marks the children whose ledger was read through LastSent.
	sent   map[string]Verdict
	loaded map[string]bool
	// retryAt is the earliest next terminate attempt after a refusal.
	retryAt map[string]time.Time
	// refused is the last refusal text the coordinator heard per child.
	refused map[string]string
}

func (c *careState) init() {
	if c.sent == nil {
		c.sent = map[string]Verdict{}
		c.loaded = map[string]bool{}
		c.retryAt = map[string]time.Time{}
		c.refused = map[string]string{}
	}
}

// RunChildCare calls ChildPass now and then every interval until ctx ends.
func (t *Tracker) RunChildCare(ctx context.Context, interval time.Duration) {
	t.ChildPass(ctx)
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			t.ChildPass(ctx)
		}
	}
}

// ChildPass classifies every child, retires orphan consults, terminates
// landed children after a fresh idle sample, and steers each parent once
// with its newly blocked, stalled or refused children.
func (t *Tracker) ChildPass(ctx context.Context) {
	if t.Probe == nil {
		return
	}
	sessions, err := t.Sessions()
	if err != nil {
		log.Printf("coordinator: child care: list sessions: %v", err)
		return
	}
	cfg := DefaultCareConfig()
	if t.Care != nil {
		cfg = t.Care()
	}
	now := t.now()
	byID := make(map[string]domain.Session, len(sessions))
	for _, s := range sessions {
		byID[s.ID] = s
	}
	lists := map[string]*domain.TodoList{}
	listOf := func(parentID string) *domain.TodoList {
		if l, ok := lists[parentID]; ok {
			return l
		}
		var l *domain.TodoList
		if got, err := t.Todos.Get(parentID); err == nil {
			l = &got
		} else {
			log.Printf("coordinator: child care: to-dos of %s: %v", parentID, err)
		}
		lists[parentID] = l
		return l
	}

	t.care.mu.Lock()
	defer t.care.mu.Unlock()
	t.care.init()

	verdicts := map[string]ChildVerdict{}
	var order []string
	parts := map[string][]string{}
	for _, child := range sessions {
		if child.ParentID == "" || (child.Role.Hidden() && child.Role != domain.SessionRoleConsult) {
			continue
		}
		facts, err := t.Probe(ctx, child)
		if err != nil {
			log.Printf("coordinator: child care: probe %s: %v", child.ID, err)
			continue
		}
		parent, ok := byID[child.ParentID]
		facts.Child = child
		facts.ParentGone = !ok
		facts.Item = nil
		if ok {
			facts.Item = linkedItem(listOf(parent.ID), child.ID)
		}
		v := Classify(facts, cfg, now)
		verdicts[child.ID] = v

		part := t.careAct(ctx, cfg, now, parent, ok, child, v)
		if !ok || part == "" {
			continue
		}
		if _, seen := parts[parent.ID]; !seen {
			order = append(order, parent.ID)
		}
		parts[parent.ID] = append(parts[parent.ID], part)
	}
	if t.Steer != nil {
		for _, pid := range order {
			t.Steer(pid, "[aiman] children: "+strings.Join(parts[pid], "; ")+". Run aiman session children for all.")
		}
	}
	if t.OnVerdicts != nil {
		t.OnVerdicts(verdicts)
	}
}

// careAct ends a finished child when that is allowed and returns the note
// part for the parent, or "". It holds t.care.mu.
func (t *Tracker) careAct(ctx context.Context, cfg CareConfig, now time.Time, parent domain.Session, hasParent bool, child domain.Session, v ChildVerdict) string {
	name := child.Name
	if name == "" {
		name = child.ID
	}
	switch v.Verdict {
	case VerdictFinished:
		if !cfg.Auto {
			return ""
		}
		if v.Reason == ReasonOrphanHelper {
			if t.Retire != nil {
				t.Retire(ctx, child)
			}
			return ""
		}
		if v.Reason != ReasonLanded {
			return ""
		}
		err := t.finishLanded(ctx, now, parent, child)
		if err == nil || !hasParent || t.care.refused[child.ID] == err.Error() {
			return ""
		}
		t.care.refused[child.ID] = err.Error()
		return fmt.Sprintf("%s finished, terminate refused: %v", name, err)
	case VerdictBlocked, VerdictStalled:
		if !hasParent || t.Steer == nil || t.lastSent(ctx, parent.ID, child.ID) == v.Verdict {
			return ""
		}
		t.care.sent[child.ID] = v.Verdict
		t.recordVerdict(ctx, parent.ID, child.ID, v)
		return fmt.Sprintf("%s %s (%s)", name, v.Verdict, withAge(carePhrase(v.Reason), v.Since, now))
	case VerdictFinishedGuess:
		if !hasParent || t.Steer == nil || t.lastSent(ctx, parent.ID, child.ID) == v.Verdict {
			return ""
		}
		t.care.sent[child.ID] = v.Verdict
		t.recordVerdict(ctx, parent.ID, child.ID, v)
		return fmt.Sprintf("%s finished? (%s): terminate it with aiman session terminate %s when its work is merged", name, withAge(carePhrase(v.Reason), v.Since, now), name)
	case VerdictWorking:
		if hasParent && t.lastSent(ctx, parent.ID, child.ID) != "" {
			delete(t.care.sent, child.ID)
			t.recordVerdict(ctx, parent.ID, child.ID, v)
		}
	}
	return ""
}

// finishLanded terminates a landed child once a fresh sample shows it idle
// or exited. It returns the refusal of the attempt it made, and nil when it
// made none or the terminate succeeded.
func (t *Tracker) finishLanded(ctx context.Context, now time.Time, parent, child domain.Session) error {
	if t.Finish == nil || t.Sample == nil {
		return nil
	}
	if at, ok := t.care.retryAt[child.ID]; ok && now.Before(at) {
		return nil
	}
	if !child.AgentEnded {
		st, err := t.Sample(ctx, child)
		if err != nil {
			log.Printf("coordinator: child care: sample %s: %v", child.ID, err)
			return nil
		}
		if st != domain.AgentStateIdle && st != domain.AgentStateExited {
			return nil
		}
	}
	if err := t.Finish(ctx, child); err != nil {
		log.Printf("coordinator: child care: terminate landed child %s: %v", child.ID, err)
		t.care.retryAt[child.ID] = now.Add(FinishRetry)
		return err
	}
	delete(t.care.retryAt, child.ID)
	delete(t.care.refused, child.ID)
	if t.Ledger != nil {
		t.Ledger(ctx, parent.ID, domain.EventChildFinished, map[string]any{"child": child.ID, "reason": ReasonLanded})
	}
	return nil
}

// lastSent is the class last sent for the child, read from the ledger the
// first time the child is seen in this serve run. It holds t.care.mu.
func (t *Tracker) lastSent(ctx context.Context, parentID, childID string) Verdict {
	if !t.care.loaded[childID] {
		t.care.loaded[childID] = true
		if t.LastSent != nil {
			if v := t.LastSent(ctx, parentID, childID); v != "" {
				t.care.sent[childID] = v
			}
		}
	}
	return t.care.sent[childID]
}

func (t *Tracker) recordVerdict(ctx context.Context, parentID, childID string, v ChildVerdict) {
	if t.Ledger == nil {
		return
	}
	payload := map[string]any{"child": childID, "verdict": string(v.Verdict)}
	if v.Reason != "" {
		payload["reason"] = v.Reason
	}
	t.Ledger(ctx, parentID, domain.EventChildVerdict, payload)
}

// linkedItem is the list's item whose Ref is child:<id>, the newest by
// UpdatedAt when more than one links it.
func linkedItem(l *domain.TodoList, childID string) *domain.TodoItem {
	if l == nil {
		return nil
	}
	ref := ChildRef(childID)
	var best *domain.TodoItem
	for i := range l.Items {
		it := l.Items[i]
		if it.Ref != ref {
			continue
		}
		if best == nil || it.UpdatedAt.After(best.UpdatedAt) {
			best = &it
		}
	}
	return best
}

func carePhrase(reason string) string {
	switch reason {
	case ReasonIdleNoReport:
		return "idle, no report"
	case ReasonSilent:
		return "no output"
	case ReasonDeadNoReport:
		return "agent ended, no report"
	case ReasonMergedPR:
		return "PR merged"
	case ReasonEndedReport:
		return "agent ended, report written"
	case ReasonReportIdle:
		return "idle, report written"
	case ReasonClosedByHand:
		return "item closed by hand"
	}
	return reason
}

// withAge appends now-since as 6m under an hour, else 1h5m. An unknown
// since adds nothing.
func withAge(phrase string, since, now time.Time) string {
	if since.IsZero() {
		return phrase
	}
	d := now.Sub(since)
	if d < 0 {
		d = 0
	}
	m := int(d / time.Minute)
	if m < 60 {
		return fmt.Sprintf("%s %dm", phrase, m)
	}
	return fmt.Sprintf("%s %dh%dm", phrase, m/60, m%60)
}
