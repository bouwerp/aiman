//go:build tuitranscript

package ui

// Acceptance tests for the transcript preview wiring (design TUI-TRANSCRIPT,
// P3). They drive the Model with messages and keys only and never run a
// returned tea.Cmd, since a Cmd would call the remote.
//
//	type transcriptMode int
//	const ( transcriptModeAuto transcriptMode = iota; transcriptModeTerminal )
//	type transcriptPane struct {
//		view     *usecase.TranscriptView
//		mode     transcriptMode // zero value is transcriptModeAuto
//		gen      int
//		inFlight bool
//		dirty    bool
//		// anything else the implementation needs
//	}
//	Model.transcripts map[string]*transcriptPane // keyed by session ID, created lazily
//	type transcriptPageMsg struct {
//		session, subagent string
//		gen               int
//		view              *usecase.TranscriptView
//		err               error
//	}
//	func (m *Model) requestTranscriptRefresh(sessionID string) tea.Cmd
//	func (m *Model) transcriptShowing(sessionID string) bool
//
// Rules pinned here:
//   - requestTranscriptRefresh creates the pane if needed. With a fetch in
//     flight it sets dirty and returns nil; otherwise it sets inFlight and
//     returns the fetch Cmd.
//   - Update applies a transcriptPageMsg only when its gen equals the pane's
//     gen; any other reply is dropped and changes nothing. An applied reply
//     clears inFlight. If dirty was set it clears dirty and returns a non-nil
//     Cmd for one more pass, which is then the fetch in flight.
//   - transcriptShowing is true when the pane is in auto mode and its view's
//     Source is "transcript". Unsupported, a pane source, an error reply or no
//     reply yet leave the preview on the pane.
//   - While the transcript shows, the viewport holds the transcript render and
//     a paneOutputMsg for that session does not replace it (m.paneOutput still
//     follows the capture, for terminal mode). Otherwise the pane shows as today.
//   - ctrl+o on the sessions tab flips the selected session between auto and
//     terminal mode, and never does what T does. T keeps take-over.
//   - A "transcript" session event is claimed by the transcript case: it
//     refreshes only the selected session's open view when the event has no
//     subagent, never touches eventSeen (title, lastOutput), and keeps the
//     stream consumed.

import (
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/server"
	"github.com/bouwerp/aiman/internal/transcript"
	"github.com/bouwerp/aiman/internal/usecase"
	"github.com/charmbracelet/x/ansi"
)

const (
	tpAssistantText = "tpassistant marker from the transcript"
	tpPaneText      = "tppane screen capture text"
	tpPaneText2     = "tppane second capture text"
)

func tpSession(id string, mode domain.SessionMode) domain.Session {
	return domain.Session{
		ID: id, Name: "s-" + id, Group: "G", RemoteHost: "regent0",
		TerminalName: id, CreatedAt: time.Now(), Status: domain.SessionStatusActive,
		Backend: domain.BackendPTY, Mode: mode,
	}
}

// tpModel builds a dashboard on the sessions tab with the first session
// selected and previewed, and a live event stream for regent0.
func tpModel(t *testing.T, sessions ...domain.Session) *Model {
	t.Helper()
	pbNoRemote(t)
	m, _ := pbModel(t, sessions...)
	m.state = viewStateMain
	it, ok := m.selectedSessionItem()
	if !ok {
		t.Fatal("no session selected")
	}
	m.activeSession = previewKey(it.session)
	if m.streams == nil {
		m.streams = map[string]*sessionStream{}
	}
	m.streams["regent0"] = &sessionStream{host: "regent0", events: make(chan server.SessionEvent, 1)}
	if m.eventSeen == nil {
		m.eventSeen = map[string]sessionEventState{}
	}
	return m
}

func tpSelectedID(t *testing.T, m *Model) string {
	t.Helper()
	it, ok := m.selectedSessionItem()
	if !ok {
		t.Fatal("no session selected")
	}
	return it.session.ID
}

func tpTranscriptView(id string) *usecase.TranscriptView {
	v := usecase.NewTranscriptView(id, "")
	v.Source = transcript.SourceTranscript
	v.Items = []transcript.Item{
		{ID: "u1", Kind: transcript.KindUser, Rev: 1, Text: "please fix it"},
		{ID: "a1", Kind: transcript.KindAssistant, Rev: 2, Text: tpAssistantText},
	}
	return v
}

func tpPaneView(id string) *usecase.TranscriptView {
	v := usecase.NewTranscriptView(id, "")
	v.Source = transcript.SourcePane
	v.Items = []transcript.Item{{ID: "pane", Kind: transcript.KindPane, Rev: 1, Text: tpPaneText}}
	return v
}

func tpPane(t *testing.T, m *Model, id string) *transcriptPane {
	t.Helper()
	p, ok := m.transcripts[id]
	if !ok || p == nil {
		t.Fatalf("no transcript pane for %q", id)
	}
	return p
}

// tpOpen starts a fetch for the session and applies view as its reply.
func tpOpen(t *testing.T, m *Model, id string, view *usecase.TranscriptView) {
	t.Helper()
	if cmd := m.requestTranscriptRefresh(id); cmd == nil {
		t.Fatal("the first refresh returned no fetch")
	}
	p := tpPane(t, m, id)
	m.Update(transcriptPageMsg{session: id, gen: p.gen, view: view})
	if p := tpPane(t, m, id); p.inFlight {
		t.Fatal("the reply did not clear inFlight")
	}
}

func tpPaneOutput(m *Model, id, out string) {
	m.Update(paneOutputMsg{session: id, output: out})
}

func tpViewport(m *Model) string { return ansi.Strip(m.viewport.View()) }

func tpEvent(t *testing.T, m *Model, ev server.SessionEvent) {
	t.Helper()
	if cmd := m.applySessionEvent(sessionEventMsg{host: "regent0", event: ev}); cmd == nil {
		t.Fatal("a transcript event returned no command, so the stream would stall")
	}
}

func TestTranscriptPaneShowsTranscriptOverPane(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	tpPaneOutput(m, id, tpPaneText)
	if !strings.Contains(tpViewport(m), tpPaneText) {
		t.Fatalf("pane output should show before any transcript:\n%s", tpViewport(m))
	}

	tpOpen(t, m, id, tpTranscriptView(id))
	if !m.transcriptShowing(id) {
		t.Fatal("a transcript source in auto mode should show the transcript")
	}
	if p := tpPane(t, m, id); p.mode != transcriptModeAuto {
		t.Fatalf("default mode = %v, want auto", p.mode)
	}
	got := tpViewport(m)
	if !strings.Contains(got, "tpassistant marker") || strings.Contains(got, tpPaneText) {
		t.Fatalf("viewport should hold the transcript, not the pane:\n%s", got)
	}

	tpPaneOutput(m, id, tpPaneText2)
	got = tpViewport(m)
	if !strings.Contains(got, "tpassistant marker") || strings.Contains(got, tpPaneText2) {
		t.Fatalf("a pane capture replaced the transcript:\n%s", got)
	}
	if !strings.Contains(m.paneOutput, tpPaneText2) {
		t.Fatalf("the capture must still be kept for terminal mode, paneOutput = %q", m.paneOutput)
	}
}

func TestTranscriptPaneLoadingKeepsPane(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	tpPaneOutput(m, id, tpPaneText)
	if cmd := m.requestTranscriptRefresh(id); cmd == nil {
		t.Fatal("the first refresh returned no fetch")
	}
	if m.transcriptShowing(id) {
		t.Fatal("no reply yet: the preview should stay on the pane")
	}
	tpPaneOutput(m, id, tpPaneText2)
	if !strings.Contains(tpViewport(m), tpPaneText2) {
		t.Fatalf("while loading the pane keeps drawing:\n%s", tpViewport(m))
	}
}

func TestTranscriptPanePaneSourceShowsPane(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	tpOpen(t, m, id, tpPaneView(id))
	if m.transcriptShowing(id) {
		t.Fatal("a pane source must not show as a transcript")
	}
	tpPaneOutput(m, id, tpPaneText2)
	if !strings.Contains(tpViewport(m), tpPaneText2) {
		t.Fatalf("pane mode should show the capture:\n%s", tpViewport(m))
	}
}

func TestTranscriptPaneUnsupportedShowsPane(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	v := usecase.NewTranscriptView(id, "")
	v.Unsupported = true
	v.Source = transcript.SourcePane
	tpOpen(t, m, id, v)
	if m.transcriptShowing(id) {
		t.Fatal("an unsupported host must leave the preview on the pane")
	}
	tpPaneOutput(m, id, tpPaneText2)
	if !strings.Contains(tpViewport(m), tpPaneText2) {
		t.Fatalf("unsupported should show the capture:\n%s", tpViewport(m))
	}
}

func TestTranscriptPaneErrorReplyShowsPane(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	if cmd := m.requestTranscriptRefresh(id); cmd == nil {
		t.Fatal("the first refresh returned no fetch")
	}
	p := tpPane(t, m, id)
	m.Update(transcriptPageMsg{session: id, gen: p.gen, err: errTPFetch{}})
	if p := tpPane(t, m, id); p.inFlight {
		t.Fatal("an error reply must clear inFlight")
	}
	if m.transcriptShowing(id) {
		t.Fatal("an error reply must leave the preview on the pane")
	}
}

type errTPFetch struct{}

func (errTPFetch) Error() string { return "transcript fetch failed" }

func TestTranscriptPaneStaleGenerationDropped(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	if cmd := m.requestTranscriptRefresh(id); cmd == nil {
		t.Fatal("the first refresh returned no fetch")
	}
	p := tpPane(t, m, id)
	m.Update(transcriptPageMsg{session: id, gen: p.gen + 1, view: tpTranscriptView(id)})
	p = tpPane(t, m, id)
	if !p.inFlight {
		t.Fatal("a reply of another generation must not clear inFlight")
	}
	if p.view != nil && p.view.Source == transcript.SourceTranscript {
		t.Fatal("a reply of another generation must not be applied")
	}
	if m.transcriptShowing(id) {
		t.Fatal("a dropped reply must not switch the preview")
	}
}

func TestTranscriptPaneCtrlOFlipsMode(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	tpPaneOutput(m, id, tpPaneText)
	tpOpen(t, m, id, tpTranscriptView(id))
	tpPaneOutput(m, id, tpPaneText2)

	m.Update(pressKey("ctrl+o"))
	if p := tpPane(t, m, id); p.mode != transcriptModeTerminal {
		t.Fatalf("ctrl+o mode = %v, want terminal", p.mode)
	}
	if m.transcriptShowing(id) {
		t.Fatal("terminal mode must not show the transcript")
	}
	if got := tpViewport(m); !strings.Contains(got, tpPaneText2) || strings.Contains(got, "tpassistant marker") {
		t.Fatalf("terminal mode should show the latest capture:\n%s", got)
	}
	tpPaneOutput(m, id, tpPaneText)
	if got := tpViewport(m); !strings.Contains(got, tpPaneText) {
		t.Fatalf("terminal mode should follow new captures:\n%s", got)
	}

	m.Update(pressKey("ctrl+o"))
	if p := tpPane(t, m, id); p.mode != transcriptModeAuto {
		t.Fatalf("second ctrl+o mode = %v, want auto", p.mode)
	}
	if !m.transcriptShowing(id) {
		t.Fatal("the second ctrl+o should return to the transcript")
	}
	if got := tpViewport(m); !strings.Contains(got, "tpassistant marker") {
		t.Fatalf("back in auto mode the transcript should show:\n%s", got)
	}
}

func TestTranscriptRefreshSerialOneFetchInFlight(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	if cmd := m.requestTranscriptRefresh(id); cmd == nil {
		t.Fatal("the first refresh returned no fetch")
	}
	p := tpPane(t, m, id)
	if !p.inFlight || p.dirty {
		t.Fatalf("after one request inFlight=%v dirty=%v, want true false", p.inFlight, p.dirty)
	}
	if cmd := m.requestTranscriptRefresh(id); cmd != nil {
		t.Fatal("a second request while one is in flight must not start a fetch")
	}
	if cmd := m.requestTranscriptRefresh(id); cmd != nil {
		t.Fatal("a third request while one is in flight must not start a fetch")
	}
	p = tpPane(t, m, id)
	if !p.dirty {
		t.Fatal("a request during a fetch must set dirty")
	}

	_, cmd := m.Update(transcriptPageMsg{session: id, gen: p.gen, view: tpTranscriptView(id)})
	if cmd == nil {
		t.Fatal("a reply with dirty set must return the extra pass")
	}
	p = tpPane(t, m, id)
	if p.dirty {
		t.Fatal("the extra pass must clear dirty")
	}
	if !p.inFlight {
		t.Fatal("the extra pass is the fetch in flight")
	}
	if !m.transcriptShowing(id) {
		t.Fatal("the reply that started the extra pass must still be applied")
	}

	m.Update(transcriptPageMsg{session: id, gen: p.gen, view: tpTranscriptView(id)})
	p = tpPane(t, m, id)
	if p.inFlight || p.dirty {
		t.Fatalf("after the extra pass inFlight=%v dirty=%v, want false false", p.inFlight, p.dirty)
	}
	if cmd := m.requestTranscriptRefresh(id); cmd == nil {
		t.Fatal("with nothing in flight a request starts a fetch")
	}
}

func TestTranscriptEventRefreshesSelectedView(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	tpOpen(t, m, id, tpTranscriptView(id))
	out := time.Now().Add(-time.Minute).Truncate(time.Second)
	m.eventSeen[id] = sessionEventState{title: "working", lastOutput: out}

	tpEvent(t, m, server.SessionEvent{Type: "transcript", ID: id, Rev: 4096})
	if p := tpPane(t, m, id); !p.inFlight {
		t.Fatal("a transcript event for the selected view should start a refresh")
	}
	st := m.eventSeen[id]
	if !st.lastOutput.Equal(out) || st.title != "working" {
		t.Fatalf("the transcript event changed eventSeen: %+v", st)
	}

	tpEvent(t, m, server.SessionEvent{Type: "transcript", ID: id, Rev: 8192})
	p := tpPane(t, m, id)
	if !p.inFlight || !p.dirty {
		t.Fatalf("an event during a fetch should set dirty: inFlight=%v dirty=%v", p.inFlight, p.dirty)
	}
	st = m.eventSeen[id]
	if !st.lastOutput.Equal(out) || st.title != "working" {
		t.Fatalf("the second transcript event changed eventSeen: %+v", st)
	}
}

func TestTranscriptEventIgnoresOtherSessions(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive), tpSession("b", domain.SessionModeInteractive))
	sel := tpSelectedID(t, m)
	other := "b"
	if sel == "b" {
		other = "a"
	}
	tpOpen(t, m, sel, tpTranscriptView(sel))
	out := time.Now().Add(-time.Minute).Truncate(time.Second)
	m.eventSeen[other] = sessionEventState{title: "other title", lastOutput: out}

	tpEvent(t, m, server.SessionEvent{Type: "transcript", ID: other, Rev: 10})
	if p, ok := m.transcripts[other]; ok && p != nil && (p.inFlight || p.dirty) {
		t.Fatalf("an event for an unselected session started a fetch: %+v", p)
	}
	if p := tpPane(t, m, sel); p.inFlight || p.dirty {
		t.Fatalf("an event for another session touched the selected view: %+v", p)
	}
	st := m.eventSeen[other]
	if !st.lastOutput.Equal(out) || st.title != "other title" {
		t.Fatalf("the transcript event changed eventSeen: %+v", st)
	}
}

func TestTranscriptEventSubagentSkipsParent(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	tpOpen(t, m, id, tpTranscriptView(id))
	out := time.Now().Add(-time.Minute).Truncate(time.Second)
	m.eventSeen[id] = sessionEventState{title: "working", lastOutput: out}

	tpEvent(t, m, server.SessionEvent{Type: "transcript", ID: id, Subagent: "agent-1", Rev: 12})
	if p := tpPane(t, m, id); p.inFlight || p.dirty {
		t.Fatalf("a sub-agent event refreshed the parent view: %+v", p)
	}
	st := m.eventSeen[id]
	if !st.lastOutput.Equal(out) || st.title != "working" {
		t.Fatalf("the sub-agent event changed eventSeen: %+v", st)
	}
}

func TestTakeOverKeyUnchangedForInteractive(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	tpOpen(t, m, id, tpTranscriptView(id))

	m.Update(pressKey("ctrl+o"))
	if m.snapshotToast != "" || m.state != viewStateMain {
		t.Fatalf("ctrl+o did take-over work: toast %q state %v", m.snapshotToast, m.state)
	}

	m.Update(pressKey("T"))
	if !strings.Contains(m.snapshotToast, "Only autonomous sessions can be taken over") {
		t.Fatalf("T on an interactive session should refuse take-over, toast %q", m.snapshotToast)
	}
	if m.state != viewStateMain {
		t.Fatalf("T on an interactive session changed the view to %v", m.state)
	}
}

func TestTakeOverKeyUnchangedForAutonomous(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeAutonomous))
	id := tpSelectedID(t, m)
	tpOpen(t, m, id, tpTranscriptView(id))

	m.Update(pressKey("ctrl+o"))
	if m.state != viewStateMain || m.loadingMsg == "Taking over autonomous session..." {
		t.Fatalf("ctrl+o started a take-over: state %v loading %q", m.state, m.loadingMsg)
	}
	if p := tpPane(t, m, id); p.mode != transcriptModeTerminal {
		t.Fatalf("ctrl+o on an autonomous session should still flip the mode, got %v", p.mode)
	}

	_, cmd := m.Update(pressKey("T"))
	if m.state != viewStateLoading || m.loadingMsg != "Taking over autonomous session..." {
		t.Fatalf("T should take over an autonomous session: state %v loading %q", m.state, m.loadingMsg)
	}
	if cmd == nil {
		t.Fatal("take-over returned no command")
	}
}
