//go:build tuitranscript_sub

package ui

// Acceptance tests for the transcript sub-views (design TUI-TRANSCRIPT, P4).
// A sub-view is self-contained: P3's preview wiring opens one on `enter` over
// a sub-agent or process row and closes it on `esc`; these tests never touch
// Model.
//
//	func newSubagentSubview(call usecase.TranscriptCall, session, subagentID, title string) *transcriptSubview
//	func newProcessSubview(call usecase.TranscriptCall, session, subagent, processID, command string) *transcriptSubview
//	func (s *transcriptSubview) Init() tea.Cmd             // the first fetch
//	func (s *transcriptSubview) fetch() tea.Cmd            // one fetch now (Init and the poll use it)
//	func (s *transcriptSubview) Update(msg tea.Msg) tea.Cmd // applies its own messages; returns the next poll for a running process, else nil
//	func (s *transcriptSubview) Lines(width int) []string
//	func (s *transcriptSubview) Title() string
//	func (s *transcriptSubview) Running() bool             // a process whose state is running
//	func fetchFullItem(call usecase.TranscriptCall, session, subagent, id string) tea.Cmd // yields transcriptItemMsg
//	type transcriptItemMsg struct { session, subagent string; item transcript.Item; err error }
//	func mergeFullItem(items []transcript.Item, full transcript.Item) []transcript.Item
//	const processTailMaxBytes = 256 << 10
//
// A Cmd returned by fetch or fetchFullItem runs the injected call and returns
// a message; tests run those. The poll Cmd waits 2s, so tests only check that
// it is non-nil.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/bouwerp/aiman/internal/transcript"
)

type svCall struct {
	method string
	params map[string]any
}

type svFake struct {
	calls   []svCall
	replies []any
}

func (f *svFake) call(_ context.Context, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	f.calls = append(f.calls, svCall{method, m})
	if len(f.replies) == 0 {
		return json.Marshal(transcript.Page{Type: "transcript", Source: "transcript"})
	}
	r := f.replies[0]
	f.replies = f.replies[1:]
	return json.Marshal(r)
}

func svRun(t *testing.T, s *transcriptSubview, cmd tea.Cmd) tea.Cmd {
	t.Helper()
	if cmd == nil {
		t.Fatal("nil fetch cmd")
	}
	return s.Update(cmd())
}

func svText(lines []string) string { return joined(lines) }

func TestTranscriptSubviewSubagent(t *testing.T) {
	f := &svFake{replies: []any{transcript.Page{Type: "transcript", Source: "transcript",
		Subagent: "sub1",
		Items: []transcript.Item{
			{ID: "a1", Kind: transcript.KindAssistant, Rev: 1, Text: "Found the handler in **server.go**."},
		},
		After: transcript.Cursor{FileID: "f", Kind: transcript.PositionOffset, Position: 10}}}}
	s := newSubagentSubview(f.call, "s1", "sub1", "explorer")
	if !strings.Contains(s.Title(), "explorer") {
		t.Fatalf("Title = %q", s.Title())
	}
	if next := svRun(t, s, s.Init()); next != nil {
		t.Fatal("a sub-agent view does not poll by itself")
	}
	c := f.calls[0]
	if c.method != "session.transcript" || trStrUI(c.params, "session") != "s1" || trStrUI(c.params, "subagent") != "sub1" {
		t.Fatalf("call = %+v", c)
	}
	got := svText(s.Lines(70))
	if !strings.Contains(got, "Found the handler in server.go.") {
		t.Fatalf("sub-agent items not rendered:\n%s", got)
	}
	assertWidth(t, s.Lines(70), 70)
}

func TestTranscriptSubviewProcessPollsUntilExit(t *testing.T) {
	code := 2
	f := &svFake{replies: []any{
		map[string]any{"type": "process_output", "data": "building\n", "offset": 0, "size": 9, "state": "running"},
		map[string]any{"type": "process_output", "data": "FAIL pkg\n", "offset": 9, "size": 18, "state": "exited", "exit_code": code},
	}}
	s := newProcessSubview(f.call, "s1", "", "p1", "go test ./...")
	if !strings.Contains(s.Title(), "go test ./...") {
		t.Fatalf("Title = %q", s.Title())
	}
	next := svRun(t, s, s.Init())
	if next == nil || !s.Running() {
		t.Fatalf("running process: next=%v Running=%v, want a poll", next, s.Running())
	}
	c := f.calls[0]
	if c.method != "session.process_output" || trStrUI(c.params, "id") != "p1" || trStrUI(c.params, "session") != "s1" {
		t.Fatalf("call = %+v", c)
	}
	if next := svRun(t, s, s.fetch()); next != nil {
		t.Fatal("an exited process must stop polling")
	}
	if since, _ := f.calls[1].params["since"].(float64); since != 9 {
		t.Fatalf("second fetch since = %v, want 9 (the size read so far)", f.calls[1].params["since"])
	}
	if s.Running() {
		t.Fatal("Running after exit")
	}
	got := svText(s.Lines(60))
	for _, want := range []string{"building", "FAIL pkg", "exited 2"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q:\n%s", want, got)
		}
	}
	assertWidth(t, s.Lines(60), 60)
}

func TestTranscriptSubviewProcessKeepsNewestTail(t *testing.T) {
	big := strings.Repeat("old line\n", (processTailMaxBytes/9)+100) + "the newest line\n"
	f := &svFake{replies: []any{
		map[string]any{"type": "process_output", "data": big, "offset": 0, "size": len(big), "state": "exited", "exit_code": 0},
	}}
	s := newProcessSubview(f.call, "s1", "", "p1", "yes")
	svRun(t, s, s.Init())
	got := svText(s.Lines(80))
	if !strings.Contains(got, "the newest line") {
		t.Fatal("newest output missing")
	}
	if n := strings.Count(got, "old line"); n*9 > processTailMaxBytes {
		t.Fatalf("kept %d old lines (%d bytes), over the %d byte tail", n, n*9, processTailMaxBytes)
	}
}

func TestTranscriptSubviewFetchFullItem(t *testing.T) {
	full := transcript.Item{ID: "c1", Kind: transcript.KindToolCall, Rev: 4,
		ToolCall: &transcript.ToolCall{Name: "Bash", Result: "the whole result"}}
	f := &svFake{replies: []any{map[string]any{"type": "transcript_item", "item": full}}}
	msg := fetchFullItem(f.call, "s1", "sub1", "c1")()
	im, ok := msg.(transcriptItemMsg)
	if !ok {
		t.Fatalf("msg = %T, want transcriptItemMsg", msg)
	}
	if im.err != nil || im.session != "s1" || im.subagent != "sub1" || im.item.ID != "c1" || im.item.ToolCall.Result != "the whole result" {
		t.Fatalf("msg = %+v", im)
	}
	c := f.calls[0]
	if c.method != "session.transcript_item" || trStrUI(c.params, "id") != "c1" {
		t.Fatalf("call = %+v", c)
	}
}

func TestTranscriptSubviewMergeFullItem(t *testing.T) {
	items := []transcript.Item{
		{ID: "a", Rev: 1, Text: "a"},
		{ID: "c1", Rev: 4, Text: "cut", Truncated: true},
	}
	got := mergeFullItem(items, transcript.Item{ID: "c1", Rev: 4, Text: "the full text"})
	if got[1].Text != "the full text" || got[1].Truncated {
		t.Fatalf("full item not merged: %+v", got[1])
	}
	if items[1].Text != "cut" {
		t.Fatal("mergeFullItem changed its input slice")
	}
	stale := mergeFullItem(items, transcript.Item{ID: "c1", Rev: 3, Text: "older"})
	if stale[1].Text != "cut" {
		t.Fatalf("a full item older than the current one replaced it: %+v", stale[1])
	}
	if same := mergeFullItem(items, transcript.Item{ID: "zz", Rev: 9}); len(same) != 2 {
		t.Fatalf("an unknown id added an item: %+v", same)
	}
}

func trStrUI(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}
