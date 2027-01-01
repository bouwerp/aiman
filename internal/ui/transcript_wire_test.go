package ui

// Tests for wiring the P4 sub-views into the P3 preview (design
// TUI-TRANSCRIPT): enter on a focused sub-agent or process row opens its
// sub-view, esc closes it, full items merge into the parent view, and a
// sub-agent's transcript event refreshes the open sub-view.

import (
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/server"
	"github.com/bouwerp/aiman/internal/transcript"
	"github.com/bouwerp/aiman/internal/usecase"
)

func twView(id string) *usecase.TranscriptView {
	v := usecase.NewTranscriptView(id, "")
	v.Source = transcript.SourceTranscript
	v.Items = []transcript.Item{
		{ID: "a1", Kind: transcript.KindAssistant, Rev: 1, Text: tpAssistantText},
		{ID: "sg1", Kind: transcript.KindSubagent, Rev: 2, Subagent: &transcript.Subagent{
			ID: "agent-7", Name: "explorer", Description: "find the handler", State: transcript.SubagentRunning}},
		{ID: "pr1", Kind: transcript.KindProcess, Rev: 3, Process: &transcript.Process{
			ID: "bg-1", Command: "go test ./...", State: transcript.ProcessRunning}},
		{ID: "c1", Kind: transcript.KindToolCall, Rev: 4, Truncated: true, ToolCall: &transcript.ToolCall{
			ToolID: "c1", Name: "Bash", Summary: "go vet", Status: transcript.ToolOK, Result: "cut"}},
	}
	return v
}

// twFocusRow opens the view, focuses the transcript and moves the cursor to
// the row whose ID is rowID.
func twFocusRow(t *testing.T, m *Model, id, rowID string) *transcriptPane {
	t.Helper()
	tpOpen(t, m, id, twView(id))
	m.Update(pressKey("ctrl+g"))
	if !m.transcriptFocused {
		t.Fatal("ctrl+g did not focus the transcript")
	}
	p := tpPane(t, m, id)
	for i, r := range p.render.Rows {
		if r.ID == rowID {
			p.cursor = i
			return p
		}
	}
	t.Fatalf("no row %q in %+v", rowID, p.render.Rows)
	return nil
}

func TestTranscriptWireEnterOpensSubagent(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	p := twFocusRow(t, m, id, "sg1")
	_, cmd := m.Update(pressKey("enter"))
	if p.sub == nil || p.sub.process || p.sub.subagent != "agent-7" {
		t.Fatalf("enter on a sub-agent row: sub = %+v", p.sub)
	}
	if cmd == nil {
		t.Fatal("opening a sub-view returned no fetch")
	}
	if got := tpViewport(m); !strings.Contains(got, "explorer") || !strings.Contains(got, "esc") {
		t.Fatalf("viewport does not show the sub-view title:\n%s", got)
	}

	m.Update(pressKey("esc"))
	if p.sub != nil || !m.transcriptFocused {
		t.Fatalf("esc: sub=%v focused=%v, want the sub-view closed and focus kept", p.sub, m.transcriptFocused)
	}
	if got := tpViewport(m); !strings.Contains(got, tpAssistantText) {
		t.Fatalf("esc did not return to the transcript:\n%s", got)
	}
	m.Update(pressKey("esc"))
	if m.transcriptFocused {
		t.Fatal("a second esc must leave the focus")
	}
}

func TestTranscriptWireEnterOpensProcess(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	p := twFocusRow(t, m, id, "pr1")
	_, cmd := m.Update(pressKey("enter"))
	if p.sub == nil || !p.sub.process || p.sub.processID != "bg-1" {
		t.Fatalf("enter on a process row: sub = %+v", p.sub)
	}
	if cmd == nil {
		t.Fatal("opening a process view returned no fetch")
	}
	if got := tpViewport(m); !strings.Contains(got, "go test ./...") {
		t.Fatalf("viewport does not show the process view:\n%s", got)
	}
}

func TestTranscriptWireFullItemMerges(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	p := twFocusRow(t, m, id, "c1")
	_, cmd := m.Update(pressKey("enter"))
	if !p.expanded["c1"] || cmd == nil {
		t.Fatalf("enter on a truncated tool call: expanded=%v cmd=%v, want expanded and a full-item fetch", p.expanded["c1"], cmd)
	}
	full := transcript.Item{ID: "c1", Kind: transcript.KindToolCall, Rev: 4, ToolCall: &transcript.ToolCall{
		ToolID: "c1", Name: "Bash", Summary: "go vet", Status: transcript.ToolOK, Result: "the whole vet output"}}
	m.Update(transcriptItemMsg{session: id, item: full})
	it, _ := transcriptItemByID(p.view, "c1")
	if it.ToolCall.Result != "the whole vet output" {
		t.Fatalf("full item not merged: %+v", it.ToolCall)
	}
	if got := tpViewport(m); !strings.Contains(got, "the whole vet output") {
		t.Fatalf("merged result not drawn:\n%s", got)
	}
}

func TestTranscriptWireSubagentEventRefreshesSubview(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	p := twFocusRow(t, m, id, "sg1")
	m.Update(pressKey("enter"))
	if cmd := m.transcriptEvent(id, "agent-7"); cmd == nil {
		t.Fatal("a transcript event for the open sub-agent returned no refresh")
	}
	if p.inFlight {
		t.Fatal("a sub-agent event must not refresh the parent view")
	}
	tpEvent(t, m, server.SessionEvent{Type: "transcript", ID: id, Subagent: "other"})
	if p.inFlight {
		t.Fatal("another sub-agent's event refreshed the parent view")
	}
}

func TestTranscriptWireSelectingClosesSubview(t *testing.T) {
	m := tpModel(t, tpSession("a", domain.SessionModeInteractive))
	id := tpSelectedID(t, m)
	p := twFocusRow(t, m, id, "sg1")
	m.Update(pressKey("enter"))
	m.transcriptSelected(domain.Session{ID: id})
	if p.sub != nil {
		t.Fatal("selecting the session again must close the sub-view")
	}
}
