//go:build acceptance_p7

// Acceptance tests for intel-feed P7 (docs/specs/intel-feed.md §10.1, §10.2, §14). Do not edit: the piece's child must make them pass.

package server

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedpush"
)

// Serve's targets come from its stored sessions: repos lower case with
// workspace members, hidden roles and ended agents flagged.
func TestPushTargetsFromStoredSessions(t *testing.T) {
	srv := New(nil, testRepo(t), nil, nil, nil, nil, "test")
	ctx := context.Background()
	rows := []domain.Session{
		{ID: "plain", TerminalName: "plain", Backend: domain.BackendPTY, IssueKey: "PROJ-12", RepoName: "Acme/API"},
		{ID: "ws", TerminalName: "ws", Backend: domain.BackendPTY, Branch: "multi"},
		{ID: "consult", TerminalName: "consult", Backend: domain.BackendPTY, Role: domain.SessionRoleConsult, ParentID: "plain", IssueKey: "PROJ-12"},
		{ID: "done", TerminalName: "done", Backend: domain.BackendPTY, IssueKey: "PROJ-12", AgentEnded: true},
	}
	for i := range rows {
		if err := srv.repo.Save(ctx, &rows[i]); err != nil {
			t.Fatal(err)
		}
	}
	members, ok := srv.repo.(interface {
		SetSessionRepos(ctx context.Context, sessionID string, members []domain.SessionRepo) error
	})
	if !ok {
		t.Fatal("repository cannot store workspace members")
	}
	if err := members.SetSessionRepos(ctx, "ws", []domain.SessionRepo{{Repo: "Acme/Web", Branch: "multi", Ord: 0}, {Repo: "acme/infra", Branch: "multi", Ord: 1}}); err != nil {
		t.Fatal(err)
	}

	targets, err := srv.FeedPushTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]feedpush.Target{}
	for _, tg := range targets {
		by[tg.SessionID] = tg
	}
	if p := by["plain"]; p.IssueKey != "PROJ-12" || !slices.Equal(p.Repos, []string{"acme/api"}) || p.Hidden || p.Ended {
		t.Errorf("plain target = %+v", p)
	}
	ws := by["ws"].Repos
	slices.Sort(ws)
	if !slices.Equal(ws, []string{"acme/infra", "acme/web"}) {
		t.Errorf("workspace repos = %v, want both members lower case", ws)
	}
	if c, ok := by["consult"]; ok && !c.Hidden {
		t.Errorf("consult target = %+v, want Hidden (or left out)", c)
	}
	if d, ok := by["done"]; ok && !d.Ended {
		t.Errorf("ended target = %+v, want Ended (or left out)", d)
	}
	if hits := feedpush.Match([]domain.FeedEvent{{ID: 1, Sub: "jira/wave", Kind: "issue.status",
		Entities: []domain.FeedEntity{{Kind: domain.FeedEntityIssue, Value: "PROJ-12"}}}}, targets, func(string) bool { return true }); len(hits) != 1 || hits[0].SessionID != "plain" {
		t.Errorf("hits = %+v, want only the live visible session", hits)
	}
}

// Each send records feed.pushed {events, count} on the session's ledger.
func TestPushRecordsLedger(t *testing.T) {
	srv := New(nil, testRepo(t), nil, nil, nil, nil, "test")
	ctx := context.Background()
	s := todoSession("s1")
	if err := srv.repo.Save(ctx, &s); err != nil {
		t.Fatal(err)
	}
	if err := srv.FeedPushRecord(ctx, "s1", []int64{912, 913}); err != nil {
		t.Fatal(err)
	}
	lister, ok := srv.repo.(sessionEventLister)
	if !ok {
		t.Fatal("repository has no ledger")
	}
	rows, err := lister.ListSessionEvents(ctx, "s1", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range rows {
		if string(r.Kind) != "feed.pushed" {
			continue
		}
		found = true
		var p struct {
			Events []int64 `json:"events"`
			Count  int     `json:"count"`
		}
		if err := json.Unmarshal(r.Payload, &p); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(p.Events, []int64{912, 913}) || p.Count != 2 {
			t.Errorf("payload = %s, want events [912 913] and count 2", r.Payload)
		}
	}
	if !found {
		t.Fatalf("no feed.pushed row on s1's ledger: %+v", rows)
	}
}
