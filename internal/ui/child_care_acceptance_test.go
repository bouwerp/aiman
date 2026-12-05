package ui

// Acceptance tests for docs/specs/CHILD-CARE.md piece C. Do not edit these in
// the child session.

import (
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/bouwerp/aiman/internal/coordinator"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/server"
)

func TestChildCareBadge(t *testing.T) {
	for v, want := range map[coordinator.Verdict]string{
		coordinator.VerdictFinishedGuess: "finished?",
		coordinator.VerdictStalled:       "stalled",
		coordinator.VerdictBlocked:       "blocked",
		coordinator.VerdictWorking:       "",
		coordinator.VerdictFinished:      "",
		"":                               "",
	} {
		if got := childCareBadge(v); got != want {
			t.Errorf("childCareBadge(%q) = %q, want %q", v, got, want)
		}
	}
}

func TestChildCareFromServeEvents(t *testing.T) {
	m := NewModel(twoRemoteCfg(), nil, nil, &mockSessionRepo{}, nil, nil, nil)
	info := server.SessionInfo{ID: "c1", Name: "idx-a", ParentID: "p",
		Child: &coordinator.ChildVerdict{Verdict: coordinator.VerdictFinishedGuess, Reason: coordinator.ReasonMergedPR}}
	_ = m.applySessionEvent(sessionEventMsg{host: "10.0.1.9", event: server.SessionEvent{Type: "session_created", ID: "c1", Session: &info}})
	if v := m.childCare["c1"]; v.Verdict != coordinator.VerdictFinishedGuess {
		t.Fatalf("childCare after session_created = %+v", m.childCare)
	}
	info.Child = &coordinator.ChildVerdict{Verdict: coordinator.VerdictWorking}
	_ = m.applySessionEvent(sessionEventMsg{host: "10.0.1.9", event: server.SessionEvent{Type: "session_activity", ID: "c1", Session: &info}})
	if v := m.childCare["c1"]; v.Verdict != coordinator.VerdictWorking {
		t.Fatalf("childCare after session_activity = %+v", m.childCare)
	}
}

func careTree() ([]domain.Session, map[string]coordinator.ChildVerdict) {
	sessions := []domain.Session{
		{ID: "p", Name: "coord", RemoteHost: "10.0.1.9"},
		{ID: "a", Name: "a", ParentID: "p", RemoteHost: "10.0.1.9"},   // guess, leaf
		{ID: "b", Name: "b", ParentID: "p", RemoteHost: "10.0.1.9"},   // guess with a guess child
		{ID: "b1", Name: "b1", ParentID: "b", RemoteHost: "10.0.1.9"}, // guess, leaf
		{ID: "c", Name: "c", ParentID: "p", RemoteHost: "10.0.1.9"},   // guess with a working child: skipped
		{ID: "c1", Name: "c1", ParentID: "c", RemoteHost: "10.0.1.9"}, // working
		{ID: "d", Name: "d", ParentID: "p", RemoteHost: "10.0.1.9"},   // stalled
	}
	g := coordinator.ChildVerdict{Verdict: coordinator.VerdictFinishedGuess, Reason: coordinator.ReasonMergedPR}
	care := map[string]coordinator.ChildVerdict{
		"a": g, "b": g, "b1": g, "c": g,
		"c1": {Verdict: coordinator.VerdictWorking},
		"d":  {Verdict: coordinator.VerdictStalled},
	}
	return sessions, care
}

func TestFinishedGuessLeavesDeepestFirst(t *testing.T) {
	sessions, care := careTree()
	var got []string
	for _, s := range finishedGuessLeaves(sessions, care) {
		got = append(got, s.ID)
	}
	if len(got) != 3 || !slices.Contains(got, "a") || !slices.Contains(got, "b") || !slices.Contains(got, "b1") {
		t.Fatalf("leaves %v, want a, b1, b", got)
	}
	if slices.Index(got, "b1") > slices.Index(got, "b") {
		t.Fatalf("leaves %v: b1 must come before its parent b", got)
	}
}

func TestXConfirmsThenTerminatesGuessesThroughServe(t *testing.T) {
	calls := fakeIdentityRPC(t, nil)
	sessions, care := careTree()
	m := NewModel(twoRemoteCfg(), nil, sessions, &mockSessionRepo{}, nil, nil, nil)
	m.applyRemoteFilter()
	m.childCare = care

	var next tea.Model
	next, _ = m.Update(pressRune('X'))
	m = next.(*Model)
	var listed []string
	for _, s := range m.finishedGuessConfirm {
		listed = append(listed, s.ID)
	}
	if len(listed) != 3 {
		t.Fatalf("confirm lists %v, want the 3 guessed leaves", listed)
	}
	for _, id := range []string{"a", "b", "b1"} {
		if m.isTerminatingSession(id) {
			t.Fatalf("%s is torn down before the confirm", id)
		}
	}

	next, _ = m.Update(pressKey("enter"))
	m = next.(*Model)
	for _, id := range []string{"a", "b", "b1"} {
		if !m.isTerminatingSession(id) {
			t.Errorf("%s is not being torn down after enter", id)
		}
	}
	for _, id := range []string{"c", "c1", "d", "p"} {
		if m.isTerminatingSession(id) {
			t.Errorf("%s is torn down but is no guessed leaf", id)
		}
	}

	a, _ := m.sessionByID("a")
	if err := m.runTerminateStep(workspaceServeStep, a, false); err != nil {
		t.Fatalf("serve step: %v", err)
	}
	if len(*calls) != 1 || (*calls)[0].method != "session.terminate" ||
		(*calls)[0].params["session"] != "a" || (*calls)[0].params["keep_children"] != true {
		t.Fatalf("calls %+v, want session.terminate of a with keep_children", *calls)
	}
}

func TestXWithNoGuessesDoesNothing(t *testing.T) {
	sessions, _ := careTree()
	m := NewModel(twoRemoteCfg(), nil, sessions, &mockSessionRepo{}, nil, nil, nil)
	m.applyRemoteFilter()
	m.childCare = map[string]coordinator.ChildVerdict{}
	next, _ := m.Update(pressRune('X'))
	m = next.(*Model)
	if len(m.finishedGuessConfirm) != 0 {
		t.Fatalf("confirm opened with %v", m.finishedGuessConfirm)
	}
}
