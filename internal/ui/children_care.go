package ui

import (
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/bouwerp/aiman/internal/coordinator"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/server"
)

// childCareBadge is the row badge for a child's verdict. Only the verdicts the
// operator acts on get one: a guessed finish to confirm with X, and a stalled
// or blocked child to look at.
func childCareBadge(v coordinator.Verdict) string {
	switch v {
	case coordinator.VerdictFinishedGuess:
		return "finished?"
	case coordinator.VerdictStalled:
		return "stalled"
	case coordinator.VerdictBlocked:
		return "blocked"
	}
	return ""
}

// applyChildCareEvent records the verdict a session_created or
// session_activity event carries. serve sends a child's verdict on
// session_activity at the top level and on SessionInfo for both kinds. A
// session_created with no verdict clears the entry; session_activity without
// one leaves it, since an older serve sends none.
func (m *Model) applyChildCareEvent(ev server.SessionEvent) {
	if ev.Type != "session_created" && ev.Type != "session_activity" {
		return
	}
	id := ev.ID
	child := ev.Child
	if ev.Session != nil {
		if id == "" {
			id = ev.Session.ID
		}
		if child == nil {
			child = ev.Session.Child
		}
	}
	if id == "" {
		return
	}
	if child == nil {
		if ev.Type != "session_created" || ev.Session == nil {
			return
		}
		if _, had := m.childCare[id]; !had {
			return
		}
		delete(m.childCare, id)
	} else {
		if prev, had := m.childCare[id]; had && prev.Verdict == child.Verdict {
			m.childCare[id] = *child
			return
		}
		if m.childCare == nil {
			m.childCare = map[string]coordinator.ChildVerdict{}
		}
		m.childCare[id] = *child
	}
	m.refreshChildCareRow(id)
}

// refreshChildCareRow copies the cached verdict onto the matching list row.
func (m *Model) refreshChildCareRow(id string) {
	for idx, li := range m.list.Items() {
		it, isItem := li.(item)
		if !isItem || it.header || it.session.ID != id {
			continue
		}
		it.care = m.childCare[id].Verdict
		m.list.SetItem(idx, it)
		return
	}
}

// finishedGuessLeaves returns every finished_guess session whose descendants
// are all finished_guess too, each child before its parent. A guess with any
// other descendant is left out, so X never tears down a working child.
func finishedGuessLeaves(sessions []domain.Session, care map[string]coordinator.ChildVerdict) []domain.Session {
	kids := map[string][]domain.Session{}
	for _, s := range sessions {
		if s.ParentID != "" {
			kids[s.ParentID] = append(kids[s.ParentID], s)
		}
	}
	guess := func(id string) bool { return care[id].Verdict == coordinator.VerdictFinishedGuess }

	// allGuessed reports whether every descendant of id is a guess.
	memo := map[string]bool{}
	var allGuessed func(id string, seen map[string]bool) bool
	allGuessed = func(id string, seen map[string]bool) bool {
		if v, ok := memo[id]; ok {
			return v
		}
		if seen[id] {
			return false // a parent cycle: never treat it as finished
		}
		seen[id] = true
		ok := true
		for _, k := range kids[id] {
			if !guess(k.ID) || !allGuessed(k.ID, seen) {
				ok = false
				break
			}
		}
		memo[id] = ok
		return ok
	}

	var out []domain.Session
	added := map[string]bool{}
	var visit func(s domain.Session)
	visit = func(s domain.Session) {
		if added[s.ID] {
			return
		}
		added[s.ID] = true
		for _, k := range kids[s.ID] {
			visit(k)
		}
		out = append(out, s)
	}
	for _, s := range sessions {
		if s.ID == "" || !guess(s.ID) || !allGuessed(s.ID, map[string]bool{}) {
			continue
		}
		visit(s)
	}
	return out
}

// openFinishedGuessConfirm is X on the sessions list: it lists the guessed
// leaves in view and asks before tearing them down. With none it opens nothing.
func (m *Model) openFinishedGuessConfirm() {
	var shown []domain.Session
	for _, s := range m.allSessions {
		if m.remoteFilter != "" && s.RemoteHost != m.remoteFilter {
			continue
		}
		if m.isTerminatingSession(s.ID) {
			continue
		}
		shown = append(shown, s)
	}
	leaves := finishedGuessLeaves(shown, m.childCare)
	if len(leaves) == 0 {
		m.finishedGuessConfirm = nil
		return
	}
	m.finishedGuessConfirm = leaves
	m.state = viewStateFinishedGuessConfirm
}

// handleFinishedGuessConfirmUpdate runs the teardowns on enter (children
// first) and clears the confirm on esc.
func (m *Model) handleFinishedGuessConfirmUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return m, nil
	}
	switch km.String() {
	case "esc", "n":
		m.finishedGuessConfirm = nil
		m.state = viewStateMain
		return m, nil
	case "enter", "y":
		leaves := m.finishedGuessConfirm
		m.finishedGuessConfirm = nil
		var cmds []tea.Cmd
		for _, s := range leaves {
			if m.isTerminatingSession(s.ID) {
				continue
			}
			cmds = append(cmds, m.startServeTerminate(s))
		}
		m.state = viewStateMain
		return m, tea.Batch(cmds...)
	}
	return m, nil
}

// handleTerminateConfirmsUpdate routes keys to the confirm that is open: one
// session's terminate, or X's guessed-finished children.
func (m *Model) handleTerminateConfirmsUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.state == viewStateFinishedGuessConfirm {
		return m.handleFinishedGuessConfirmUpdate(msg)
	}
	return m.handleTerminateConfirmUpdate(msg)
}

// renderTerminateConfirms draws the confirm that is open.
func (m *Model) renderTerminateConfirms() string {
	if m.state == viewStateFinishedGuessConfirm {
		return m.renderFinishedGuessConfirm()
	}
	return m.renderTerminateConfirm()
}

// renderFinishedGuessConfirm lists the sessions X would terminate.
func (m *Model) renderFinishedGuessConfirm() string {
	var b strings.Builder
	b.WriteString(failStyle.Render("Terminate finished children?") + "\n\n")
	b.WriteString("aiman guesses these children are finished:\n\n")
	for _, s := range m.finishedGuessConfirm {
		reason := m.childCare[s.ID].Reason
		line := "  - " + sessionDisplayName(s)
		if reason != "" {
			line += statusStyle.Render(" (" + strings.ReplaceAll(reason, "_", " ") + ")")
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\nEach is terminated on its host; a worktree with unsaved work stays.\n\n")
	b.WriteString(activeStyle.Render("[enter]") + " Terminate  " + activeStyle.Render("[esc]") + " Cancel")
	dialog := lipgloss.NewStyle().
		Border(lipgloss.DoubleBorder()).
		BorderForeground(lipgloss.Color("196")).
		Padding(1, 2).
		Width(60)
	return lipgloss.Place(m.width, m.height, lipgloss.Center, lipgloss.Center, dialog.Render(b.String()))
}
