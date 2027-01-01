//go:build tuitranscript

package usecase

// Acceptance tests for the TUI transcript client (design TUI-TRANSCRIPT, P1).
// They pin the contract the preview wiring (P3) builds on:
//
//	type TranscriptCall func(ctx context.Context, method string, params any) (json.RawMessage, error)
//	func NewTranscriptView(session, subagent string) *TranscriptView
//	func (v *TranscriptView) Clone() *TranscriptView
//	func (v *TranscriptView) Open(ctx, call) error
//	func (v *TranscriptView) Refresh(ctx, call) error
//	func (v *TranscriptView) Older(ctx, call) (added int, err error)
//	func (v *TranscriptView) HasOlder() bool
//	func FetchTranscriptItem(ctx, call, session, subagent, id string) (transcript.Item, error)
//	func FetchProcessOutput(ctx, call, session, subagent, id string, since int64) (ProcessOutput, error)
//
// TranscriptView exposes Session, Subagent, Source ("transcript" or "pane";
// empty before Open), Unsupported (the host lacks the method) and Items
// (oldest first).

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/bouwerp/aiman/internal/transcript"
)

type trCall struct {
	method string
	params map[string]any
}

// fakeTranscript answers session.transcript calls from a script of replies and
// records every call with its params decoded as a plain map.
type fakeTranscript struct {
	calls   []trCall
	replies []any
	err     error
}

func (f *fakeTranscript) call(_ context.Context, method string, params any) (json.RawMessage, error) {
	raw, _ := json.Marshal(params)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	f.calls = append(f.calls, trCall{method, m})
	if f.err != nil {
		return nil, f.err
	}
	if len(f.replies) == 0 {
		return json.Marshal(transcript.Page{Type: "transcript", Source: "transcript"})
	}
	r := f.replies[0]
	f.replies = f.replies[1:]
	if e, ok := r.(error); ok {
		return nil, e
	}
	return json.Marshal(r)
}

func trCur(pos int64) transcript.Cursor {
	return transcript.Cursor{FileID: "f1", Kind: transcript.PositionOffset, Position: pos}
}

func trCurp(pos int64) *transcript.Cursor { c := trCur(pos); return &c }

func trItem(id string, rev int64, text string) transcript.Item {
	return transcript.Item{ID: id, Kind: transcript.KindAssistant, Rev: rev, Text: text}
}

func trPage(items []transcript.Item, before *transcript.Cursor, after transcript.Cursor) transcript.Page {
	return transcript.Page{Type: "transcript", Source: "transcript", Items: items, Before: before, After: after}
}

func trIDs(v *TranscriptView) []string {
	out := make([]string, 0, len(v.Items))
	for _, it := range v.Items {
		out = append(out, it.ID)
	}
	return out
}

func trSameIDs(t *testing.T, got []string, want ...string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("items = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("items = %v, want %v", got, want)
		}
	}
}

func trStr(m map[string]any, k string) string {
	s, _ := m[k].(string)
	return s
}

func TestTranscriptViewOpenSendsSessionSubagentAndLimit(t *testing.T) {
	f := &fakeTranscript{replies: []any{trPage([]transcript.Item{trItem("a", 1, "x")}, nil, trCur(10))}}
	v := NewTranscriptView("s1", "sub1")
	if err := v.Open(context.Background(), f.call); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 || f.calls[0].method != "session.transcript" {
		t.Fatalf("calls = %+v", f.calls)
	}
	p := f.calls[0].params
	if trStr(p, "session") != "s1" || trStr(p, "subagent") != "sub1" {
		t.Fatalf("params = %v", p)
	}
	if trStr(p, "before") != "" || trStr(p, "after") != "" {
		t.Fatalf("first page must send no cursor: %v", p)
	}
	if n, _ := p["limit"].(float64); n < 50 || n > 200 {
		t.Fatalf("limit = %v, want 50..200", p["limit"])
	}
	if v.Source != "transcript" {
		t.Fatalf("Source = %q", v.Source)
	}
	trSameIDs(t, trIDs(v), "a")
}

func TestTranscriptViewCursorRoundTrip(t *testing.T) {
	after := trCur(1234)
	f := &fakeTranscript{replies: []any{
		trPage([]transcript.Item{trItem("a", 1, "x")}, nil, after),
		trPage(nil, nil, after),
	}}
	v := NewTranscriptView("s1", "")
	ctx := context.Background()
	if err := v.Open(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	if err := v.Refresh(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	if got, want := trStr(f.calls[1].params, "after"), transcript.EncodeCursor(after); got != want {
		t.Fatalf("after = %q, want EncodeCursor = %q", got, want)
	}
}

func TestTranscriptViewRefreshLoopsUntilEmptyAndApplies(t *testing.T) {
	f := &fakeTranscript{replies: []any{
		trPage([]transcript.Item{trItem("a", 1, "a1"), trItem("b", 2, "b1"), trItem("c", 3, "c1")}, nil, trCur(30)),
		// First after reply: b changed, c removed, d new.
		transcript.Page{Type: "transcript", Source: "transcript",
			Items:   []transcript.Item{trItem("d", 4, "d1")},
			Changed: []transcript.Item{trItem("b", 5, "b2")},
			Removed: []string{"c"},
			After:   trCur(40)},
		trPage([]transcript.Item{trItem("e", 6, "e1")}, nil, trCur(50)),
		trPage(nil, nil, trCur(50)),
	}}
	v := NewTranscriptView("s1", "")
	ctx := context.Background()
	if err := v.Open(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	if err := v.Refresh(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	trSameIDs(t, trIDs(v), "a", "b", "d", "e")
	if v.Items[1].Text != "b2" || v.Items[1].Rev != 5 {
		t.Fatalf("changed item not applied in place: %+v", v.Items[1])
	}
	if len(f.calls) != 4 {
		t.Fatalf("refresh made %d calls, want 3 after calls until an empty reply", len(f.calls)-1)
	}
	if got, want := trStr(f.calls[2].params, "after"), transcript.EncodeCursor(trCur(40)); got != want {
		t.Fatalf("second after call resumed at %q, want %q", got, want)
	}
}

func TestTranscriptViewRefreshStopsAtTwentyCalls(t *testing.T) {
	f := &fakeTranscript{}
	for i := range 30 {
		f.replies = append(f.replies, trPage([]transcript.Item{trItem(string(rune('A'+i)), int64(i+1), "x")}, nil, trCur(int64(i+1))))
	}
	v := NewTranscriptView("s1", "")
	ctx := context.Background()
	if err := v.Open(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	if err := v.Refresh(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	if n := len(f.calls) - 1; n > 20 {
		t.Fatalf("refresh made %d after calls, want at most 20", n)
	}
}

func TestTranscriptViewOlderKeepsAfterAndDedupes(t *testing.T) {
	newest := trCur(100)
	f := &fakeTranscript{replies: []any{
		trPage([]transcript.Item{trItem("c", 3, "c"), trItem("d", 4, "d")}, trCurp(30), newest),
		// A before reply: repeats c (trimOldest may repeat a kept item) and
		// carries the end of the file as After, which must not be kept.
		trPage([]transcript.Item{trItem("a", 1, "a"), trItem("b", 2, "b"), trItem("c", 3, "c")}, nil, trCur(999)),
		trPage(nil, nil, newest),
	}}
	v := NewTranscriptView("s1", "")
	ctx := context.Background()
	if err := v.Open(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	if !v.HasOlder() {
		t.Fatal("HasOlder = false with a before cursor")
	}
	added, err := v.Older(ctx, f.call)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := trStr(f.calls[1].params, "before"), transcript.EncodeCursor(trCur(30)); got != want {
		t.Fatalf("before = %q, want %q", got, want)
	}
	if added != 2 {
		t.Fatalf("added = %d, want 2 (c is a repeat)", added)
	}
	trSameIDs(t, trIDs(v), "a", "b", "c", "d")
	if v.HasOlder() {
		t.Fatal("HasOlder = true after a reply with no before cursor")
	}
	if err := v.Refresh(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	if got, want := trStr(f.calls[2].params, "after"), transcript.EncodeCursor(newest); got != want {
		t.Fatalf("refresh after Older resumed at %q, want the newest page's after %q", got, want)
	}
}

func TestTranscriptViewOlderAtTopMakesNoCall(t *testing.T) {
	f := &fakeTranscript{replies: []any{trPage([]transcript.Item{trItem("a", 1, "a")}, nil, trCur(5))}}
	v := NewTranscriptView("s1", "")
	ctx := context.Background()
	if err := v.Open(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	added, err := v.Older(ctx, f.call)
	if err != nil || added != 0 || len(f.calls) != 1 {
		t.Fatalf("Older at the top: added=%d err=%v calls=%d", added, err, len(f.calls))
	}
}

func TestTranscriptViewResetReplacesItems(t *testing.T) {
	reset := trPage([]transcript.Item{trItem("x", 1, "x"), trItem("y", 2, "y")}, nil, trCur(20))
	reset.Reset = true
	f := &fakeTranscript{replies: []any{
		trPage([]transcript.Item{trItem("a", 1, "a"), trItem("b", 2, "b")}, nil, trCur(10)),
		reset,
		trPage(nil, nil, trCur(20)),
	}}
	v := NewTranscriptView("s1", "")
	ctx := context.Background()
	if err := v.Open(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	if err := v.Refresh(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	trSameIDs(t, trIDs(v), "x", "y")
}

func TestTranscriptViewPaneSourceNeverSendsAfter(t *testing.T) {
	pane := transcript.Page{Type: "transcript", Source: "pane",
		Items: []transcript.Item{{ID: "pane", Kind: transcript.KindPane, Text: "screen 1"}},
		After: transcript.Cursor{FileID: "pane", Kind: transcript.PositionOffset}}
	pane2 := pane
	pane2.Items = []transcript.Item{{ID: "pane", Kind: transcript.KindPane, Text: "screen 2"}}
	f := &fakeTranscript{replies: []any{pane, pane2}}
	v := NewTranscriptView("s1", "")
	ctx := context.Background()
	if err := v.Open(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	if v.Source != "pane" {
		t.Fatalf("Source = %q, want pane", v.Source)
	}
	if err := v.Refresh(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(f.calls))
	}
	if a := trStr(f.calls[1].params, "after"); a != "" {
		t.Fatalf("pane refresh sent after=%q; it must reread the newest page", a)
	}
	if len(v.Items) != 1 || v.Items[0].Text != "screen 2" {
		t.Fatalf("pane refresh did not replace the items: %+v", v.Items)
	}
	if v.HasOlder() {
		t.Fatal("a pane page has nothing older")
	}
}

func TestTranscriptViewPaneSwitchesToTranscript(t *testing.T) {
	pane := transcript.Page{Type: "transcript", Source: "pane",
		Items: []transcript.Item{{ID: "pane", Kind: transcript.KindPane, Text: "screen"}},
		After: transcript.Cursor{FileID: "pane", Kind: transcript.PositionOffset}}
	f := &fakeTranscript{replies: []any{pane, trPage([]transcript.Item{trItem("a", 1, "a")}, nil, trCur(10))}}
	v := NewTranscriptView("s1", "")
	ctx := context.Background()
	if err := v.Open(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	if err := v.Refresh(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	if v.Source != "transcript" {
		t.Fatalf("Source = %q after a transcript reply", v.Source)
	}
	trSameIDs(t, trIDs(v), "a")
}

func TestTranscriptViewUnsupportedHostIsPaneMode(t *testing.T) {
	f := &fakeTranscript{err: ErrRPCUnsupported}
	v := NewTranscriptView("s1", "")
	if err := v.Open(context.Background(), f.call); err != nil {
		t.Fatalf("Open on an old host = %v, want nil (pane mode)", err)
	}
	if !v.Unsupported || v.Source != "pane" {
		t.Fatalf("Unsupported=%v Source=%q, want true and pane", v.Unsupported, v.Source)
	}
}

func TestTranscriptViewOtherErrorsReturn(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeTranscript{err: boom}
	v := NewTranscriptView("s1", "")
	if err := v.Open(context.Background(), f.call); !errors.Is(err, boom) {
		t.Fatalf("Open err = %v, want boom", err)
	}
}

func TestTranscriptViewCloneIsIndependent(t *testing.T) {
	f := &fakeTranscript{replies: []any{
		trPage([]transcript.Item{trItem("a", 1, "a")}, nil, trCur(10)),
		trPage([]transcript.Item{trItem("b", 2, "b")}, nil, trCur(20)),
		trPage(nil, nil, trCur(20)),
	}}
	v := NewTranscriptView("s1", "")
	ctx := context.Background()
	if err := v.Open(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	c := v.Clone()
	if err := c.Refresh(ctx, f.call); err != nil {
		t.Fatal(err)
	}
	trSameIDs(t, trIDs(v), "a")
	trSameIDs(t, trIDs(c), "a", "b")
}

func TestFetchTranscriptItem(t *testing.T) {
	full := trItem("a", 3, "the full text")
	f := &fakeTranscript{replies: []any{map[string]any{"type": "transcript_item", "item": full}}}
	got, err := FetchTranscriptItem(context.Background(), f.call, "s1", "sub1", "a")
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "the full text" || got.Rev != 3 {
		t.Fatalf("item = %+v", got)
	}
	c := f.calls[0]
	if c.method != "session.transcript_item" || trStr(c.params, "session") != "s1" ||
		trStr(c.params, "subagent") != "sub1" || trStr(c.params, "id") != "a" {
		t.Fatalf("call = %+v", c)
	}
}

func TestFetchProcessOutput(t *testing.T) {
	code := 1
	f := &fakeTranscript{replies: []any{map[string]any{
		"type": "process_output", "data": "line\n", "offset": 10, "size": 15,
		"state": "exited", "exit_code": code, "truncated": false,
	}}}
	got, err := FetchProcessOutput(context.Background(), f.call, "s1", "", "p1", 10)
	if err != nil {
		t.Fatal(err)
	}
	if got.Data != "line\n" || got.Size != 15 || got.State != transcript.ProcessExited ||
		got.ExitCode == nil || *got.ExitCode != 1 {
		t.Fatalf("output = %+v", got)
	}
	c := f.calls[0]
	if c.method != "session.process_output" || trStr(c.params, "id") != "p1" {
		t.Fatalf("call = %+v", c)
	}
	if since, _ := c.params["since"].(float64); since != 10 {
		t.Fatalf("since = %v, want 10", c.params["since"])
	}
}
