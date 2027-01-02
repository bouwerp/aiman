package ui

// Tests for the full-screen transcript (`z`): it takes the whole screen with
// the rows focused, keeps enter and the sub-views, and esc, ctrl+o and attach
// leave it.

import (
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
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
