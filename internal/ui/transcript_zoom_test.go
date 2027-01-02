package ui

// Tests for the full-screen transcript (`z`): it takes the whole screen with
// the rows focused, keeps enter and the sub-views, and esc, ctrl+o and attach
// leave it.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/bouwerp/aiman/internal/usecase"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/charmbracelet/x/ansi"
)

func tzModel(t *testing.T) (*Model, string) {
	t.Helper()
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	m.width, m.height = 140, 40
	m.applySessionChrome()
	id := tpSelectedID(t, m)
	tpOpen(t, m, id, twView(id))
	return m, id
}

func TestTranscriptZoomTakesTheScreen(t *testing.T) {
	m, id := tzModel(t)
	columnW := m.viewport.Width()
	m.Update(pressKey("z"))
	if !m.transcriptZoomActive() || !m.transcriptFocused {
		t.Fatalf("z: zoom=%v focused=%v, want both", m.transcriptZoomActive(), m.transcriptFocused)
	}
	if m.viewport.Width() <= columnW {
		t.Fatalf("zoomed width %d, want more than the column's %d", m.viewport.Width(), columnW)
	}
	view := ansi.Strip(m.renderMainView())
	if !strings.Contains(view, "s-"+id+" · Transcript") || !strings.Contains(view, tpAssistantText) {
		t.Fatalf("zoomed view lacks the caption or the transcript:\n%s", view)
	}
	if strings.Contains(view, "Preview") {
		t.Fatalf("zoomed view still draws the column caption:\n%s", view)
	}

	m.Update(pressKey("esc"))
	if m.transcriptZoom || m.transcriptFocused {
		t.Fatalf("esc: zoom=%v focused=%v, want neither", m.transcriptZoom, m.transcriptFocused)
	}
	if m.viewport.Width() != columnW {
		t.Fatalf("width after esc %d, want the column's %d", m.viewport.Width(), columnW)
	}
}

func TestTranscriptZoomKeepsSubviews(t *testing.T) {
	m, id := tzModel(t)
	m.Update(pressKey("z"))
	m.Update(pressKey("tab")) // the rows, not the composer
	p := tpPane(t, m, id)
	for i, r := range p.render.Rows {
		if r.ID == "sg1" {
			p.cursor = i
		}
	}
	m.Update(pressKey("enter"))
	if p.sub == nil {
		t.Fatal("enter on a sub-agent row in full screen opened nothing")
	}
	m.Update(pressKey("esc"))
	if p.sub != nil || !m.transcriptZoomActive() {
		t.Fatalf("first esc: sub=%v zoom=%v, want the sub-view closed and the full screen kept", p.sub, m.transcriptZoomActive())
	}
	m.Update(pressKey("esc"))
	if m.transcriptZoom {
		t.Fatal("second esc must leave the full screen")
	}
}

// tzFakes replaces the two sends and records them.
func tzFakes(t *testing.T, promptErr error) (prompts, keys *[]string) {
	t.Helper()
	var ps, ks []string
	prevP, prevK := zoomSendPrompt, zoomSendKeys
	t.Cleanup(func() { zoomSendPrompt, zoomSendKeys = prevP, prevK })
	zoomSendPrompt = func(_ context.Context, _ usecase.TerminalExecutor, _ domain.Session, text string) error {
		ps = append(ps, text)
		return promptErr
	}
	zoomSendKeys = func(_ context.Context, _ usecase.TerminalExecutor, _ domain.Session, data string) error {
		ks = append(ks, data)
		return nil
	}
	return &ps, &ks
}

func tzType(m *Model, text string) {
	for _, r := range text {
		m.Update(pressRune(r)) // a terminal sends space with text " "
	}
}

// tzRun runs cmd and hands each message it yields to Update, following the
// commands Update returns a few levels deep. Ticks are not followed.
func tzRun(m *Model, cmd tea.Cmd) { tzRunDepth(m, cmd, 0) }

func tzRunDepth(m *Model, cmd tea.Cmd, depth int) {
	if cmd == nil || depth > 4 {
		return
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	var msg tea.Msg
	select {
	case msg = <-done:
	case <-time.After(500 * time.Millisecond):
		return
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			tzRunDepth(m, c, depth+1)
		}
		return
	}
	if msg != nil {
		_, next := m.Update(msg)
		tzRunDepth(m, next, depth+1)
	}
}

func tzSetNeedsInput(t *testing.T, m *Model, on bool) {
	t.Helper()
	items := m.list.Items()
	for i, li := range items {
		if it, ok := li.(item); ok && !it.header && it.session.ID == m.activeSession {
			it.needsInput = on
			items[i] = it
		}
	}
	m.list.SetItems(items)
}

func TestTranscriptZoomComposerSends(t *testing.T) {
	m, _ := tzModel(t)
	withRemote(t, m)
	prompts, _ := tzFakes(t, nil)
	m.Update(pressKey("z"))
	tzType(m, "run the tests")
	if got := ansi.Strip(m.renderMainView()); !strings.Contains(got, "run the tests") {
		t.Fatalf("typed text not in the composer (value %q):\n%s", m.zoom.input.Value(), got)
	}
	_, cmd := m.Update(pressKey("enter"))
	if m.zoom.input.Value() != "" || m.zoom.sending == "" {
		t.Fatalf("enter: input %q sending %q, want cleared and sending", m.zoom.input.Value(), m.zoom.sending)
	}
	tzRun(m, cmd)
	if len(*prompts) != 1 || (*prompts)[0] != "run the tests" {
		t.Fatalf("prompts %q", *prompts)
	}
	if m.zoom.sending != "" || m.zoom.status != "sent" {
		t.Fatalf("after send: sending %q status %q", m.zoom.sending, m.zoom.status)
	}
}

func TestTranscriptZoomComposerKeepsTextOnFailure(t *testing.T) {
	m, _ := tzModel(t)
	withRemote(t, m)
	tzFakes(t, errors.New("ssh: no route\nmore"))
	m.Update(pressKey("z"))
	tzType(m, "hello")
	_, cmd := m.Update(pressKey("enter"))
	tzRun(m, cmd)
	if m.zoom.input.Value() != "hello" || !m.zoom.failed || !strings.Contains(m.zoom.status, "ssh: no route") {
		t.Fatalf("failure: input %q failed %v status %q", m.zoom.input.Value(), m.zoom.failed, m.zoom.status)
	}
}

func TestTranscriptZoomDialogKeysGoToTheAgent(t *testing.T) {
	m, id := tzModel(t)
	withRemote(t, m)
	_, keys := tzFakes(t, nil)
	m.paneCache = map[string]usecase.PaneCache{id: {Text: "Allow this command?\n❯ 1. Yes\n  2. No\n\n"}}
	m.Update(pressKey("z"))
	tzSetNeedsInput(t, m, true)
	view := ansi.Strip(m.renderMainView())
	if !strings.Contains(view, "waiting on you") || !strings.Contains(view, "2. No") {
		t.Fatalf("dialog not shown:\n%s", view)
	}
	// One batch in flight: keys pressed meanwhile go out next, in order.
	_, first := m.Update(pressKey("down"))
	m.Update(pressRune('2'))
	m.Update(pressKey("enter"))
	tzRun(m, first)
	if strings.Join(*keys, "|") != "\x1b[B|2\r" {
		t.Fatalf("keys %q, want the arrow then 2 and enter", *keys)
	}
	if m.zoom.keysInFlight {
		t.Fatal("a batch is still marked in flight")
	}
	m.Update(pressKey("ctrl+g"))
	if !m.zoom.rows {
		t.Fatal("ctrl+g in a dialog must give the keys to the rows")
	}
	m.Update(pressKey("tab"))
	if m.zoom.rows {
		t.Fatal("tab in the rows must give the keys back")
	}
}

func TestTranscriptZoomTabSwitchesRowsAndComposer(t *testing.T) {
	m, _ := tzModel(t)
	m.Update(pressKey("z"))
	m.Update(pressKey("tab"))
	if !m.zoom.rows || m.zoom.input.Focused() {
		t.Fatalf("tab: rows %v focused %v", m.zoom.rows, m.zoom.input.Focused())
	}
	m.Update(pressKey("j"))
	if m.zoom.input.Value() != "" {
		t.Fatal("j in the rows typed into the composer")
	}
	m.Update(pressKey("tab"))
	if m.zoom.rows || !m.zoom.input.Focused() {
		t.Fatalf("second tab: rows %v focused %v", m.zoom.rows, m.zoom.input.Focused())
	}
	m.Update(pressKey("ctrl+q"))
	if m.transcriptZoom {
		t.Fatal("ctrl+q must leave the full screen")
	}
}

func TestTranscriptZoomSwallowsListKeys(t *testing.T) {
	m, _ := tzModel(t)
	m.Update(pressKey("z"))
	m.Update(pressKey("n"))
	if !m.transcriptZoomActive() || m.state != viewStateMain {
		t.Fatalf("n in full screen: zoom=%v state=%v, want it ignored", m.transcriptZoomActive(), m.state)
	}
}

func TestTranscriptZoomCtrlOLeavesForTheTerminal(t *testing.T) {
	m, id := tzModel(t)
	m.Update(pressKey("z"))
	m.Update(pressKey("ctrl+o"))
	if m.transcriptZoom || tpPane(t, m, id).mode != transcriptModeTerminal {
		t.Fatalf("ctrl+o: zoom=%v mode=%v, want the column and the terminal", m.transcriptZoom, tpPane(t, m, id).mode)
	}
}

func TestTranscriptCaptionNamesTheKeys(t *testing.T) {
	m, _ := tzModel(t)
	got := ansi.Strip(m.renderPreviewCaption(200))
	if !strings.Contains(got, "z full screen") || !strings.Contains(got, "a attach terminal") || strings.Contains(got, "ctrl+s fullscreen") {
		t.Fatalf("caption %q", got)
	}
}

// withRemote gives the test session's host a remote, so sends have a target.
// PATH is empty (pbNoRemote), so any real ssh a command tries fails at once.
func withRemote(t *testing.T, m *Model) {
	t.Helper()
	if m.cfg == nil {
		m.cfg = &config.Config{}
	}
	m.cfg.Remotes = append(m.cfg.Remotes, config.Remote{Name: "regent0", Host: "regent0", User: "code", Root: "/home/code"})
}
