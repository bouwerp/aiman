package server

// Acceptance tests for docs/specs/CHILD-CARE.md piece B. Do not edit these in
// the child session.

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/coordinator"
	"github.com/bouwerp/aiman/internal/domain"
)

type childRowOut struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Role    string    `json:"role"`
	State   string    `json:"state"`
	Verdict string    `json:"verdict"`
	Reason  string    `json:"reason"`
	Since   time.Time `json:"since"`
	Report  bool      `json:"report"`
	Todo    string    `json:"todo"`
}

type childrenOut struct {
	Type     string        `json:"type"`
	Children []childRowOut `json:"children"`
}

var careSince = time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC)

// childrenServer stores p (coordinator) with children c1, c2, grandchild g1
// under c1, and an unrelated root r.
func childrenServer(t *testing.T) (*Server, domain.SessionRepository) {
	t.Helper()
	repo := testRepo(t)
	now := time.Now()
	for _, s := range []domain.Session{
		{ID: "p", Name: "coord", Status: domain.SessionStatusActive, CreatedAt: now},
		{ID: "c1", Name: "idx-a", ParentID: "p", Status: domain.SessionStatusActive, CreatedAt: now},
		{ID: "c2", Name: "idx-b", ParentID: "p", Status: domain.SessionStatusActive, CreatedAt: now},
		{ID: "g1", Name: "idx-a-sub", ParentID: "c1", Status: domain.SessionStatusActive, CreatedAt: now},
		{ID: "r", Name: "other", Status: domain.SessionStatusActive, CreatedAt: now},
	} {
		s := s
		if err := repo.Save(context.Background(), &s); err != nil {
			t.Fatal(err)
		}
	}
	srv := New(nil, repo, nil, nil, nil, nil, "t")
	srv.SetChildVerdicts(map[string]coordinator.ChildVerdict{
		"c1": {Verdict: coordinator.VerdictFinishedGuess, Reason: coordinator.ReasonMergedPR},
		"c2": {Verdict: coordinator.VerdictStalled, Reason: coordinator.ReasonIdleNoReport, Since: careSince},
	})
	return srv, repo
}

func childIDs(rows []childRowOut) []string {
	var ids []string
	for _, r := range rows {
		ids = append(ids, r.ID)
	}
	slices.Sort(ids)
	return ids
}

func TestChildrenOperatorSeesEveryChild(t *testing.T) {
	srv, _ := childrenServer(t)
	var out childrenOut
	rpcOK(t, srv, "", "session.children", map[string]any{}, &out)
	if out.Type != "children" || !slices.Equal(childIDs(out.Children), []string{"c1", "c2", "g1"}) {
		t.Fatalf("children = %+v", out)
	}
	rpcOK(t, srv, "", "session.children", map[string]any{"session": "coord"}, &out)
	if !slices.Equal(childIDs(out.Children), []string{"c1", "c2", "g1"}) {
		t.Fatalf("children of coord = %v, want its descendants", childIDs(out.Children))
	}
	for _, r := range out.Children {
		switch r.ID {
		case "c1":
			if r.Verdict != "finished_guess" || r.Reason != "merged_pr" || r.Name != "idx-a" {
				t.Errorf("c1 = %+v", r)
			}
		case "c2":
			if r.Verdict != "stalled" || r.Reason != "idle_no_report" || !r.Since.Equal(careSince) {
				t.Errorf("c2 = %+v", r)
			}
		case "g1":
			if r.Verdict != "working" {
				t.Errorf("a child with no verdict yet reads working: %+v", r)
			}
		}
	}
}

func TestChildrenSessionCallerSeesOwnTree(t *testing.T) {
	srv, _ := childrenServer(t)
	var out childrenOut
	rpcOK(t, srv, "p", "session.children", map[string]any{}, &out)
	if !slices.Equal(childIDs(out.Children), []string{"c1", "c2", "g1"}) {
		t.Fatalf("p sees %v", childIDs(out.Children))
	}
	rpcOK(t, srv, "c1", "session.children", map[string]any{}, &out)
	if !slices.Equal(childIDs(out.Children), []string{"g1"}) {
		t.Fatalf("c1 sees %v", childIDs(out.Children))
	}
	rpcOK(t, srv, "r", "session.children", map[string]any{}, &out)
	if len(out.Children) != 0 {
		t.Fatalf("r sees %v", childIDs(out.Children))
	}
	if resp := rpc(t, srv, "r", "session.children", map[string]any{"session": "coord"}); resp.Error == nil || resp.Error.Code != CodeSessionScope {
		t.Fatalf("r asking for coord's children got %+v, want session_scope", resp.Error)
	}
}

func TestChildrenVerdictOnSessionInfo(t *testing.T) {
	srv, _ := childrenServer(t)
	var list struct {
		Sessions []SessionInfo `json:"sessions"`
	}
	rpcOK(t, srv, "", "session.list", map[string]any{}, &list)
	seen := 0
	for _, s := range list.Sessions {
		switch s.ID {
		case "c2":
			seen++
			if s.Child == nil || s.Child.Verdict != coordinator.VerdictStalled || s.Child.Reason != coordinator.ReasonIdleNoReport {
				t.Errorf("c2 child = %+v", s.Child)
			}
		case "p", "r":
			if s.Child != nil {
				t.Errorf("%s is no child but has %+v", s.ID, s.Child)
			}
		}
	}
	if seen != 1 {
		t.Fatalf("c2 not listed: %+v", list.Sessions)
	}
}

func TestChildrenAnnouncedOnVerdictChange(t *testing.T) {
	announced := map[string]string{}
	v := coordinator.ChildVerdict{Verdict: coordinator.VerdictWorking}
	s := domain.Session{ID: "c1", Name: "idx-a", ParentID: "p"}
	if got := collectRepoCreatedEventsWith([]domain.Session{s}, announced, map[string]coordinator.ChildVerdict{"c1": v}); len(got) != 1 {
		t.Fatalf("first announce = %d events", len(got))
	}
	v.Verdict = coordinator.VerdictFinishedGuess
	got := collectRepoCreatedEventsWith([]domain.Session{s}, announced, map[string]coordinator.ChildVerdict{"c1": v})
	if len(got) != 1 || got[0].Session.Child == nil || got[0].Session.Child.Verdict != coordinator.VerdictFinishedGuess {
		t.Fatalf("verdict change announced %+v", got)
	}
}

// Forgetting a parent retires its consult in the same call, so no orphan
// helper row is left behind.
func TestOrphanHelperRetiredWithForgottenParent(t *testing.T) {
	srv, repo := childrenServer(t)
	k := domain.Session{ID: "k1", Name: "consult-k1", ParentID: "r", Role: domain.SessionRoleConsult, Status: domain.SessionStatusActive, CreatedAt: time.Now()}
	if err := repo.Save(context.Background(), &k); err != nil {
		t.Fatal(err)
	}
	rpcOK(t, srv, "", "session.forget", map[string]any{"id": "r"}, nil)
	if got, err := repo.Get(context.Background(), "k1"); err == nil && got != nil {
		t.Fatalf("consult row %s is still stored after its parent was forgotten", got.ID)
	}
}

func TestChildCareVerdictsAreCopied(t *testing.T) {
	srv, _ := childrenServer(t)
	m := map[string]coordinator.ChildVerdict{"c1": {Verdict: coordinator.VerdictBlocked}}
	srv.SetChildVerdicts(m)
	m["c1"] = coordinator.ChildVerdict{Verdict: coordinator.VerdictStalled}
	var out childrenOut
	rpcOK(t, srv, "", "session.children", map[string]any{"session": "coord"}, &out)
	for _, r := range out.Children {
		if r.ID == "c1" && r.Verdict != "blocked" {
			t.Fatalf("SetChildVerdicts kept the caller's map: c1 = %+v", r)
		}
	}
}
