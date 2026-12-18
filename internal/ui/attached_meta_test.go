package ui

import (
	"context"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// attachedSession is a plain session on bouwerp/aiman with
// bouwerp/aiman-phone attached on the same branch.
func attachedSession() domain.Session {
	return domain.Session{
		ID: "s1", RemoteHost: "regent0", RepoName: "bouwerp/aiman", Branch: "host-tab",
		TerminalName: "host-tab", AgentName: "claude",
		WorktreePath: "/w/aiman@host-tab", WorkingDirectory: "/w/aiman@host-tab",
		Status: domain.SessionStatusActive,
		Members: []domain.SessionRepo{
			{Repo: "bouwerp/aiman-phone", Branch: "host-tab", BaseBranch: "main", WorktreePath: "/w/aiman-phone@host-tab"},
		},
	}
}

// A plain session with an attached repo reads its own checkout as before and
// each member once, and the detail pane shows the member beside the branch.
func TestAttachedSessionGitStatusAndDetail(t *testing.T) {
	s := attachedSession()
	m, _ := pbModel(t, s)
	statuses := map[string]domain.GitStatus{
		"/w/aiman@host-tab":       {Branch: "host-tab", AheadOfBase: 3},
		"/w/aiman-phone@host-tab": {Branch: "host-tab", AheadOfBase: 1, UnstagedCount: 2},
	}
	var mu sync.Mutex
	var asked []string
	prev := gitStatusFetch
	gitStatusFetch = func(_ context.Context, _ *config.Config, got domain.Session) (domain.GitStatus, error) {
		mu.Lock()
		asked = append(asked, got.WorktreePath)
		mu.Unlock()
		return statuses[got.WorktreePath], nil
	}
	t.Cleanup(func() { gitStatusFetch = prev })

	m.activeSession = previewKey(s)
	cmd := m.fetchGitStatus(s, fetchBackground)
	if cmd == nil {
		t.Fatal("no git status fetch")
	}
	msg, ok := cmd().(gitStatusMsg)
	if !ok {
		t.Fatalf("fetch returned %T", msg)
	}
	sort.Strings(asked)
	if got := strings.Join(asked, ","); got != "/w/aiman-phone@host-tab,/w/aiman@host-tab" {
		t.Fatalf("asked %q, want A and the member once each", got)
	}
	if msg.err != nil || msg.status.AheadOfBase != 3 || msg.members["/w/aiman-phone@host-tab"].UnstagedCount != 2 {
		t.Fatalf("msg = %+v", msg)
	}
	m.Update(msg)
	if m.gitStatus.AheadOfBase != 3 {
		t.Fatalf("A's git status not kept: %+v", m.gitStatus)
	}
	it, ok := m.selectedSessionItem()
	if !ok {
		t.Fatal("session not selected")
	}
	detail := ansi.Strip(m.renderSessionDetail(it, 300))
	t.Logf("detail pane:\n%s", detail)
	if !strings.Contains(detail, "host-tab · aiman-phone@host-tab ↑1 ✎") {
		t.Fatalf("detail does not show the attached member:\n%s", detail)
	}
	row := ansi.Strip(it.Description())
	t.Logf("list row: %s", row)
	if !strings.Contains(row, "Repo: bouwerp/aiman, bouwerp/aiman-phone |") {
		t.Fatalf("list row = %q, want A then the member", row)
	}
}

// A plain placeholder finds its live session even after a repo was attached;
// a workspace placeholder still does not take it.
func TestAttachedSessionPlaceholderMatch(t *testing.T) {
	live := attachedSession()
	live.TerminalName = "q9"
	ph := domain.Session{ID: domain.EphemeralSessionIDPrefix + "1", RemoteHost: "regent0", RepoName: "bouwerp/aiman", Branch: "host-tab"}
	if !creatingPlaceholderMatchesLive(ph, live) {
		t.Fatal("a plain placeholder missed its live session with an attached repo")
	}
	ws := domain.Session{ID: domain.EphemeralSessionIDPrefix + "2", RemoteHost: "regent0", Branch: "host-tab",
		Members: []domain.SessionRepo{{Repo: "bouwerp/aiman"}, {Repo: "bouwerp/aiman-phone", Ord: 1}}}
	if creatingPlaceholderMatchesLive(ws, live) {
		t.Fatal("a workspace placeholder matched a plain session")
	}
}
