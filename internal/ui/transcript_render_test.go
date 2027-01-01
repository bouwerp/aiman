//go:build tuitranscript

package ui

// Acceptance tests for the transcript renderer and the hand-rolled Markdown
// renderer (design TUI-TRANSCRIPT, P2). Assertions read the text with ANSI
// removed, so styles stay free; layout, markers and widths are pinned.
//
//	func renderMarkdown(src string, width int) []string
//	func renderTranscript(items []transcript.Item, opts transcriptRenderOptions) transcriptRender
//	type transcriptRenderOptions struct { Width int; Expanded map[string]bool; Selected string }
//	type transcriptRender struct { Lines []string; Rows []transcriptRow }
//	type transcriptRow struct { ID string; Kind string; ItemIDs []string; Start, End int }
//	func newTranscriptLineCache() *transcriptLineCache
//	func (c *transcriptLineCache) render(items []transcript.Item, opts transcriptRenderOptions) transcriptRender
//
// transcriptRow.Kind is the item kind, or "tool_group" for a run of three or
// more consecutive tool calls (its ID is the first call's ID). Start and End
// are the row's line range in Lines, End exclusive.

import (
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/transcript"
	"github.com/charmbracelet/x/ansi"
)

func plainLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = ansi.Strip(l)
	}
	return out
}

func joined(lines []string) string { return strings.Join(plainLines(lines), "\n") }

func assertWidth(t *testing.T, lines []string, width int) {
	t.Helper()
	for i, l := range lines {
		if w := ansi.StringWidth(l); w > width {
			t.Fatalf("line %d is %d cells wide, limit %d: %q", i, w, width, ansi.Strip(l))
		}
	}
}

const longText = "The transcript client pages through session.transcript with before and after cursors and applies changed and removed items in place so the view stays current."

func TestMarkdownHeadingDropsMarkers(t *testing.T) {
	got := joined(renderMarkdown("## Plan for the week\n\nBody.", 60))
	if !strings.Contains(got, "Plan for the week") || strings.Contains(got, "##") {
		t.Fatalf("heading render:\n%s", got)
	}
}

func TestMarkdownStaysInWidth(t *testing.T) {
	src := longText + "\n\n- " + longText + "\n  - " + longText + "\n\n1. " + longText +
		"\n\n> " + longText + "\n\n```go\nfunc f() { return strings.Repeat(\"x\", 400) + \"" + strings.Repeat("y", 120) + "\" }\n```\n" +
		"\n| col | text |\n|---|---|\n| a | " + longText + " |\n\nSee [the docs](https://example.com/" + strings.Repeat("p", 80) + ").\n"
	for _, w := range []int{40, 60, 90} {
		assertWidth(t, renderMarkdown(src, w), w)
	}
}

func TestMarkdownListHangingIndent(t *testing.T) {
	lines := plainLines(renderMarkdown("- "+longText+"\n  - "+longText, 50))
	lead := func(l string) int { return len(l) - len(strings.TrimLeft(l, " ")) }
	isBullet := func(l string) bool {
		s := strings.TrimLeft(l, " ")
		return strings.HasPrefix(s, "•") || strings.HasPrefix(s, "◦") || strings.HasPrefix(s, "▪") ||
			strings.HasPrefix(s, "- ") || strings.HasPrefix(s, "* ")
	}
	var bullets []int
	for i, l := range lines {
		if isBullet(l) {
			bullets = append(bullets, i)
		}
	}
	if len(bullets) != 2 {
		t.Fatalf("want 2 bullet lines, got %d:\n%s", len(bullets), strings.Join(lines, "\n"))
	}
	check := func(from, to int) int {
		marker := lead(lines[from])
		n := 0
		for _, l := range lines[from+1 : to] {
			if strings.TrimSpace(l) == "" {
				continue
			}
			n++
			if lead(l) != marker+2 {
				t.Fatalf("continuation indent %d, want %d (marker at %d, one space):\n%s",
					lead(l), marker+2, marker, strings.Join(lines, "\n"))
			}
		}
		if n == 0 {
			t.Fatalf("item did not wrap:\n%s", strings.Join(lines, "\n"))
		}
		return marker
	}
	parent := check(bullets[0], bullets[1])
	child := check(bullets[1], len(lines))
	if child <= parent {
		t.Fatalf("child marker at %d, parent at %d: not nested:\n%s", child, parent, strings.Join(lines, "\n"))
	}
}

func TestMarkdownNumberedListIndent(t *testing.T) {
	lines := plainLines(renderMarkdown("1. "+longText, 50))
	if !strings.HasPrefix(strings.TrimLeft(lines[0], " "), "1.") {
		t.Fatalf("first line %q", lines[0])
	}
	first := strings.Index(lines[0], "1.") + 3
	for _, l := range lines[1:] {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if ind := len(l) - len(strings.TrimLeft(l, " ")); ind != first {
			t.Fatalf("continuation indent %d, want %d:\n%s", ind, first, strings.Join(lines, "\n"))
		}
	}
}

func TestMarkdownCodeBlock(t *testing.T) {
	got := joined(renderMarkdown("Before.\n\n```go\nfunc main() {\n\tx := 1\n}\n```\n\nAfter.", 60))
	if strings.Contains(got, "\t") {
		t.Fatalf("tab left in code block:\n%s", got)
	}
	if strings.Contains(got, "```") {
		t.Fatalf("fence markers left:\n%s", got)
	}
	for _, want := range []string{"go", "func main() {", "x := 1", "Before.", "After."} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q:\n%s", want, got)
		}
	}
}

func TestMarkdownTableAligned(t *testing.T) {
	lines := plainLines(renderMarkdown("| name | state |\n|---|---|\n| alpha | ok |\n| b | failed |", 60))
	col := func(sub string) int {
		for _, l := range lines {
			if i := strings.Index(l, sub); i >= 0 {
				return ansi.StringWidth(l[:i])
			}
		}
		t.Fatalf("%q not in table:\n%s", sub, strings.Join(lines, "\n"))
		return -1
	}
	if a, b, c := col("state"), col("ok"), col("failed"); a != b || b != c {
		t.Fatalf("second column starts at %d, %d, %d:\n%s", a, b, c, strings.Join(lines, "\n"))
	}
	if strings.Contains(strings.Join(lines, "\n"), "|---") {
		t.Fatalf("raw separator row left:\n%s", strings.Join(lines, "\n"))
	}
}

func TestMarkdownQuoteBarOnEveryLine(t *testing.T) {
	lines := plainLines(renderMarkdown("> "+longText, 40))
	n := 0
	for _, l := range lines {
		s := strings.TrimLeft(l, " ")
		if s == "" {
			continue
		}
		n++
		if !strings.HasPrefix(s, "│") && !strings.HasPrefix(s, "┃") && !strings.HasPrefix(s, "▌") {
			t.Fatalf("quote line without a bar: %q", l)
		}
	}
	if n < 2 {
		t.Fatalf("quote did not wrap: %v", lines)
	}
}

func TestMarkdownInlineSpans(t *testing.T) {
	got := joined(renderMarkdown("Use **bold** and `code` and [the docs](https://example.com/x).", 80))
	if !strings.Contains(got, "bold") || !strings.Contains(got, "code") || !strings.Contains(got, "the docs") {
		t.Fatalf("inline render: %q", got)
	}
	for _, raw := range []string{"**", "`", "](", "[the"} {
		if strings.Contains(got, raw) {
			t.Fatalf("raw markup %q left: %q", raw, got)
		}
	}
}

func tool(id, name, summary, status string, ms int64) transcript.Item {
	return transcript.Item{ID: id, Kind: transcript.KindToolCall, Rev: 1,
		ToolCall: &transcript.ToolCall{ToolID: id, Name: name, Summary: summary, Status: status, DurationMS: ms,
			Input: "input of " + id, Result: "result of " + id}}
}

func rowsOf(t *testing.T, r transcriptRender) {
	t.Helper()
	prev := 0
	for i, row := range r.Rows {
		if row.Start != prev || row.End <= row.Start {
			t.Fatalf("row %d (%s) covers [%d,%d), previous ended at %d", i, row.ID, row.Start, row.End, prev)
		}
		prev = row.End
	}
	if prev != len(r.Lines) {
		t.Fatalf("rows end at %d, lines = %d", prev, len(r.Lines))
	}
}

func TestRenderTranscriptKinds(t *testing.T) {
	code := 1
	items := []transcript.Item{
		{ID: "u1", Kind: transcript.KindUser, Rev: 1, Text: "Please fix the login bug"},
		{ID: "t1", Kind: transcript.KindThinking, Rev: 2, Text: "first thought line\nsecond thought line"},
		{ID: "a1", Kind: transcript.KindAssistant, Rev: 3, Text: "## Done\n\nFixed it."},
		{ID: "s1", Kind: transcript.KindSubagent, Rev: 4, Subagent: &transcript.Subagent{
			ID: "s1", Name: "explorer", Description: "find the handler", State: transcript.SubagentDone, ItemCount: 12}},
		{ID: "p1", Kind: transcript.KindProcess, Rev: 5, Process: &transcript.Process{
			ID: "p1", Command: "go test ./...", State: transcript.ProcessExited, ExitCode: &code}},
		{ID: "y1", Kind: transcript.KindSystem, Rev: 6, Text: "conversation compacted"},
		{ID: "h1", Kind: transcript.KindThinking, Rev: 7, Hidden: true},
	}
	r := renderTranscript(items, transcriptRenderOptions{Width: 70})
	rowsOf(t, r)
	assertWidth(t, r.Lines, 70)
	got := joined(r.Lines)
	for _, want := range []string{"›", "Please fix the login bug", "∴", "first thought line", "Done", "Fixed it.",
		"⎇", "explorer", "find the handler", "done", "12 items", "$ go test ./...", "exited 1",
		"conversation compacted", "thinking (hidden)"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "second thought line") {
		t.Fatalf("collapsed thinking shows more than its first line:\n%s", got)
	}
	if len(r.Rows) != len(items) {
		t.Fatalf("rows = %d, want one per item (%d)", len(r.Rows), len(items))
	}

	r = renderTranscript(items, transcriptRenderOptions{Width: 70, Expanded: map[string]bool{"t1": true}})
	if !strings.Contains(joined(r.Lines), "second thought line") {
		t.Fatalf("expanded thinking hides its lines:\n%s", joined(r.Lines))
	}
}

func TestRenderTranscriptToolCall(t *testing.T) {
	items := []transcript.Item{tool("c1", "Bash", "go vet ./...", transcript.ToolError, 1200)}
	got := joined(renderTranscript(items, transcriptRenderOptions{Width: 80}).Lines)
	for _, want := range []string{"Bash", "go vet ./...", "error", "1.2s"} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %q: %s", want, got)
		}
	}
	if strings.Contains(got, "input of c1") {
		t.Fatalf("collapsed tool call shows its input: %s", got)
	}
	got = joined(renderTranscript(items, transcriptRenderOptions{Width: 80, Expanded: map[string]bool{"c1": true}}).Lines)
	if !strings.Contains(got, "input of c1") || !strings.Contains(got, "result of c1") {
		t.Fatalf("expanded tool call lacks input or result:\n%s", got)
	}
}

func TestRenderTranscriptGroupsToolCalls(t *testing.T) {
	items := []transcript.Item{
		{ID: "a0", Kind: transcript.KindAssistant, Rev: 1, Text: "Looking."},
		tool("c1", "Read", "a.go", transcript.ToolOK, 10),
		tool("c2", "Read", "b.go", transcript.ToolOK, 10),
		tool("c3", "Bash", "go build", transcript.ToolOK, 900),
		tool("c4", "Edit", "a.go", transcript.ToolError, 5),
		{ID: "a1", Kind: transcript.KindAssistant, Rev: 2, Text: "Then."},
		tool("c5", "Read", "c.go", transcript.ToolOK, 10),
		tool("c6", "Read", "d.go", transcript.ToolOK, 10),
	}
	r := renderTranscript(items, transcriptRenderOptions{Width: 80})
	rowsOf(t, r)
	if len(r.Rows) != 5 {
		t.Fatalf("rows = %d, want 5 (assistant, group of 4, assistant, 2 single calls)", len(r.Rows))
	}
	g := r.Rows[1]
	if g.Kind != "tool_group" || g.ID != "c1" || len(g.ItemIDs) != 4 {
		t.Fatalf("group row = %+v", g)
	}
	line := strings.Join(plainLines(r.Lines[g.Start:g.End]), "\n")
	for _, want := range []string{"4 tool calls", "Read ×2", "Bash", "Edit", "1 error"} {
		if !strings.Contains(line, want) {
			t.Fatalf("group line lacks %q: %s", want, line)
		}
	}
	if r.Rows[3].Kind != string(transcript.KindToolCall) || r.Rows[4].Kind != string(transcript.KindToolCall) {
		t.Fatalf("two calls in a row must not group: %+v", r.Rows[3:])
	}

	r = renderTranscript(items, transcriptRenderOptions{Width: 80, Expanded: map[string]bool{"c1": true}})
	got := joined(r.Lines)
	for _, want := range []string{"a.go", "b.go", "go build"} {
		if !strings.Contains(got, want) {
			t.Fatalf("expanded group lacks %q:\n%s", want, got)
		}
	}
}

func TestRenderTranscriptLineCache(t *testing.T) {
	items := []transcript.Item{
		{ID: "a1", Kind: transcript.KindAssistant, Rev: 1, Text: "one"},
		{ID: "a2", Kind: transcript.KindAssistant, Rev: 1, Text: "two"},
	}
	c := newTranscriptLineCache()
	opts := transcriptRenderOptions{Width: 60}
	first := c.render(items, opts)
	n := c.renders
	if n == 0 {
		t.Fatal("cache counted no renders")
	}
	second := c.render(items, opts)
	if c.renders != n {
		t.Fatalf("unchanged items rendered again: %d -> %d", n, c.renders)
	}
	if joined(first.Lines) != joined(second.Lines) {
		t.Fatal("cached render differs")
	}
	items[1].Rev, items[1].Text = 2, "two, edited"
	third := c.render(items, opts)
	if c.renders != n+1 {
		t.Fatalf("one changed item: renders %d -> %d, want +1", n, c.renders)
	}
	if !strings.Contains(joined(third.Lines), "two, edited") {
		t.Fatal("changed item not redrawn")
	}
	c.render(items, transcriptRenderOptions{Width: 40})
	if c.renders <= n+1 {
		t.Fatal("a new width must redraw")
	}
}
