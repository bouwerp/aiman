package ui

import (
	"fmt"
	"strconv"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/bouwerp/aiman/internal/transcript"
	"github.com/charmbracelet/x/ansi"
)

// transcriptRenderOptions controls one render. Expanded is keyed by item id
// (a tool group by its first call's id); Selected is the id of the row to
// highlight (an item id, or the first id of a group).
type transcriptRenderOptions struct {
	Width    int
	Expanded map[string]bool
	Selected string
}

// transcriptRender is the drawn transcript: Lines plus one Row per item (or
// per tool group) giving its line range, End exclusive.
type transcriptRender struct {
	Lines []string
	Rows  []transcriptRow
}

// transcriptRow maps a drawn item back to its lines. Kind is the item kind,
// or "tool_group" for a run of three or more consecutive tool calls.
type transcriptRow struct {
	ID      string
	Kind    string
	ItemIDs []string
	Start   int
	End     int
}

const (
	transcriptToolGroupKind = "tool_group"
	transcriptGroupMin      = 3
	transcriptDetailLines   = 40
)

var (
	trUser   = lipgloss.NewStyle().Foreground(a1BoldText).Bold(true)
	trBar    = lipgloss.NewStyle().Foreground(a1Prompt)
	trDim    = lipgloss.NewStyle().Foreground(a1Dim)
	trThink  = lipgloss.NewStyle().Foreground(a1Dim).Italic(true)
	trTool   = lipgloss.NewStyle().Foreground(a1Work)
	trName   = lipgloss.NewStyle().Foreground(a1BoldText).Bold(true)
	trOK     = lipgloss.NewStyle().Foreground(a1Done)
	trWait   = lipgloss.NewStyle().Foreground(a1Wait)
	trErr    = lipgloss.NewStyle().Foreground(lipgloss.Color("#f7768e"))
	trAgent  = lipgloss.NewStyle().Foreground(a1Child)
	trPlain  = lipgloss.NewStyle().Foreground(a1BoldText)
	trSelect = lipgloss.NewStyle().Background(a1SelectedBg)
)

func renderTranscript(items []transcript.Item, opts transcriptRenderOptions) transcriptRender {
	return newTranscriptLineCache().render(items, opts)
}

// transcriptLineCache keeps drawn item lines keyed by (id, rev, width,
// expanded), so an unchanged item is not drawn again. renders counts item draws.
type transcriptLineCache struct {
	lines   map[string][]string
	renders int
}

func newTranscriptLineCache() *transcriptLineCache {
	return &transcriptLineCache{lines: map[string][]string{}}
}

func (c *transcriptLineCache) render(items []transcript.Item, opts transcriptRenderOptions) transcriptRender {
	opts.Width = max(opts.Width, 8)
	var out transcriptRender
	live := map[string]bool{}
	add := func(key, id, kind string, ids []string, draw func() []string, sep bool) {
		live[key] = true
		lines, ok := c.lines[key]
		if !ok {
			c.renders++
			lines = draw()
			if len(lines) == 0 {
				lines = []string{""}
			}
			for i, l := range lines {
				if ansi.StringWidth(l) > opts.Width {
					lines[i] = ansi.Truncate(l, opts.Width, "")
				}
			}
			c.lines[key] = lines
		}
		start := len(out.Lines)
		block := lines
		if opts.Selected != "" && opts.Selected == id {
			block = selectLines(lines, opts.Width)
		}
		out.Lines = append(out.Lines, block...)
		if sep {
			out.Lines = append(out.Lines, "")
		}
		out.Rows = append(out.Rows, transcriptRow{ID: id, Kind: kind, ItemIDs: ids, Start: start, End: len(out.Lines)})
	}
	for i := 0; i < len(items); {
		it := items[i]
		if it.Kind == transcript.KindToolCall && it.ToolCall != nil {
			j := i
			for j < len(items) && items[j].Kind == transcript.KindToolCall && items[j].ToolCall != nil {
				j++
			}
			run := items[i:j]
			if len(run) >= transcriptGroupMin {
				ids := make([]string, len(run))
				for k, r := range run {
					ids[k] = r.ID
				}
				exp := opts.Expanded
				key := groupKey(run, opts.Width, exp)
				add(key, run[0].ID, transcriptToolGroupKind, ids, func() []string { return drawToolGroup(run, opts.Width, exp) }, true)
			} else {
				for _, r := range run {
					exp := opts.Expanded
					add(itemKey(r, opts.Width, exp[r.ID]), r.ID, string(r.Kind), []string{r.ID},
						func() []string { return drawItem(r, opts.Width, exp[r.ID]) }, false)
				}
			}
			i = j
			continue
		}
		exp := opts.Expanded
		add(itemKey(it, opts.Width, exp[it.ID]), it.ID, string(it.Kind), []string{it.ID},
			func() []string { return drawItem(it, opts.Width, exp[it.ID]) }, true)
		i++
	}
	for k := range c.lines {
		if !live[k] {
			delete(c.lines, k)
		}
	}
	return out
}

func itemKey(it transcript.Item, width int, expanded bool) string {
	// Truncated is in the key: a full read of an item keeps its rev.
	return fmt.Sprintf("%s|%d|%t|%d|%t", it.ID, it.Rev, it.Truncated, width, expanded)
}

func groupKey(run []transcript.Item, width int, exp map[string]bool) string {
	var b strings.Builder
	b.WriteString("group|" + strconv.Itoa(width))
	for _, r := range run {
		fmt.Fprintf(&b, "|%s:%d:%t:%t", r.ID, r.Rev, r.Truncated, exp[r.ID])
	}
	fmt.Fprintf(&b, "|%t", exp[run[0].ID])
	return b.String()
}

// selectLines paints the selected row's background across the full width.
func selectLines(lines []string, width int) []string {
	probe := trSelect.Render("x")
	open := probe[:max(strings.Index(probe, "x"), 0)]
	out := make([]string, len(lines))
	for i, l := range lines {
		l += strings.Repeat(" ", max(0, width-ansi.StringWidth(l)))
		l = strings.ReplaceAll(l, "\x1b[m", "\x1b[m"+open)
		l = strings.ReplaceAll(l, "\x1b[0m", "\x1b[0m"+open)
		out[i] = open + l + "\x1b[m"
	}
	return out
}

func drawItem(it transcript.Item, w int, expanded bool) []string {
	switch it.Kind {
	case transcript.KindUser:
		return drawUser(it.Text, w)
	case transcript.KindThinking:
		return drawThinking(it, w, expanded)
	case transcript.KindAssistant:
		return renderMarkdown(it.Text, w)
	case transcript.KindToolCall:
		return drawToolCall(it, w, expanded, "")
	case transcript.KindSubagent:
		return []string{drawSubagent(it, w)}
	case transcript.KindProcess:
		return []string{drawProcess(it, w)}
	case transcript.KindSystem:
		return drawSystem(it.Text, w)
	default: // pane and anything unknown print as given
		var out []string
		for _, l := range strings.Split(strings.TrimRight(it.Text, "\n"), "\n") {
			out = append(out, ansi.Truncate(strings.ReplaceAll(l, "\t", "    "), w, ""))
		}
		return out
	}
}

func drawUser(text string, w int) []string {
	bar := trBar.Render("▌ ")
	var out []string
	first := true
	for _, para := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		spans := []mdSpan{{text: strings.ReplaceAll(para, "\t", "    "), st: trUser}}
		for _, l := range mdWrapSpans(spans, w-4) {
			if first {
				out = append(out, bar+trUser.Render("› ")+l)
				first = false
			} else {
				out = append(out, bar+"  "+l)
			}
		}
	}
	return out
}

func drawThinking(it transcript.Item, w int, expanded bool) []string {
	if it.Hidden {
		return []string{trDim.Render("∴ thinking (hidden)")}
	}
	lines := strings.Split(strings.TrimSpace(it.Text), "\n")
	if !expanded {
		first := strings.TrimSpace(lines[0])
		if len(lines) > 1 {
			first += "…"
		}
		return []string{trThink.Render(ansi.Truncate("∴ "+first, w, "…"))}
	}
	var out []string
	for i, l := range lines {
		prefix := "  "
		if i == 0 {
			prefix = "∴ "
		}
		for j, wl := range mdWrapSpans([]mdSpan{{text: l, st: trThink}}, w-2) {
			if i == 0 && j == 0 {
				out = append(out, trThink.Render(prefix)+wl)
			} else {
				out = append(out, "  "+wl)
			}
		}
	}
	return out
}

func toolStatusStyle(status string) lipgloss.Style {
	switch status {
	case transcript.ToolOK:
		return trOK
	case transcript.ToolError, transcript.ToolDenied:
		return trErr
	default:
		return trWait
	}
}

func formatToolDuration(ms int64) string {
	switch {
	case ms <= 0:
		return ""
	case ms < 1000:
		return fmt.Sprintf("%dms", ms)
	default:
		return fmt.Sprintf("%.1fs", float64(ms)/1000)
	}
}

// toolHeadline is the one-line form of a call; indent is the lead spaces.
func toolHeadline(tc *transcript.ToolCall, w int, indent string) string {
	status := tc.Status
	if status == "" {
		status = transcript.ToolRunning
	}
	tail := status
	if d := formatToolDuration(tc.DurationMS); d != "" {
		tail += " " + d
	}
	head := indent + "● " + tc.Name
	sum := strings.Join(strings.Fields(tc.Summary), " ")
	room := w - ansi.StringWidth(head) - ansi.StringWidth(tail) - 4
	if room < 0 {
		sum = ""
	} else {
		sum = ansi.Truncate(sum, room, "…")
	}
	line := trTool.Render(indent+"● ") + trName.Render(tc.Name)
	if sum != "" {
		line += "  " + trDim.Render(sum)
	}
	return line + "  " + toolStatusStyle(status).Render(tail)
}

func drawToolCall(it transcript.Item, w int, expanded bool, indent string) []string {
	tc := it.ToolCall
	out := []string{toolHeadline(tc, w, indent)}
	if !expanded {
		return out
	}
	out = append(out, toolDetail("input", tc.Input, w, indent)...)
	out = append(out, toolDetail("result", tc.Result, w, indent)...)
	return out
}

func toolDetail(label, text string, w int, indent string) []string {
	text = strings.TrimRight(strings.ReplaceAll(text, "\t", "    "), "\n ")
	if text == "" {
		return nil
	}
	pad := indent + "    "
	inner := max(w-len(pad), 1)
	var all []string
	for _, l := range strings.Split(text, "\n") {
		all = append(all, strings.Split(ansi.Hardwrap(l, inner, true), "\n")...)
	}
	out := []string{trDim.Render(indent + "  " + label)}
	for i, l := range all {
		if i == transcriptDetailLines {
			out = append(out, trDim.Render(fmt.Sprintf("%s… %d more lines", pad, len(all)-i)))
			break
		}
		out = append(out, pad+trPlain.Render(l))
	}
	return out
}

func drawToolGroup(run []transcript.Item, w int, exp map[string]bool) []string {
	counts := map[string]int{}
	var order []string
	errs := 0
	for _, r := range run {
		n := r.ToolCall.Name
		if counts[n] == 0 {
			order = append(order, n)
		}
		counts[n]++
		if r.ToolCall.Status == transcript.ToolError {
			errs++
		}
	}
	parts := make([]string, len(order))
	for i, n := range order {
		parts[i] = n
		if counts[n] > 1 {
			parts[i] += fmt.Sprintf(" ×%d", counts[n])
		}
	}
	marker := "▸"
	if exp[run[0].ID] {
		marker = "▾"
	}
	head := fmt.Sprintf("%s %d tool calls: %s", marker, len(run), strings.Join(parts, ", "))
	st := trTool
	if errs > 0 {
		head += fmt.Sprintf(" · %d error", errs)
		if errs > 1 {
			head += "s"
		}
		st = trErr
	}
	out := []string{st.Render(ansi.Truncate(head, w, "…"))}
	if exp[run[0].ID] {
		for _, r := range run {
			out = append(out, drawToolCall(r, w, exp[r.ID], "  ")...)
		}
	}
	return out
}

func drawSubagent(it transcript.Item, w int) string {
	s := it.Subagent
	if s == nil {
		return trAgent.Render("⎇ sub-agent")
	}
	st := toolStatusStyle(map[string]string{
		transcript.SubagentDone: transcript.ToolOK, transcript.SubagentFailed: transcript.ToolError,
	}[s.State])
	parts := []string{s.Name}
	if s.Description != "" {
		parts = append(parts, strings.Join(strings.Fields(s.Description), " "))
	}
	state := s.State
	if state == "" {
		state = transcript.SubagentUnknown
	}
	tail := fmt.Sprintf("%s · %d items", state, s.ItemCount)
	room := max(w-ansi.StringWidth(tail)-5, 4)
	head := ansi.Truncate("⎇ "+strings.Join(parts, " · "), room, "…")
	return trAgent.Render(head) + trDim.Render(" · ") + st.Render(tail)
}

func drawProcess(it transcript.Item, w int) string {
	p := it.Process
	if p == nil {
		return trDim.Render("$")
	}
	state := p.State
	switch {
	case p.State == transcript.ProcessExited && p.ExitCode != nil:
		state = fmt.Sprintf("exited %d", *p.ExitCode)
	case state == "":
		state = transcript.ProcessUnknown
	}
	st := trWait
	if p.State == transcript.ProcessExited {
		st = trOK
		if p.ExitCode != nil && *p.ExitCode != 0 {
			st = trErr
		}
	}
	cmd := strings.Join(strings.Fields(p.Command), " ")
	room := max(w-ansi.StringWidth(state)-3, 4)
	return trTool.Render(ansi.Truncate("$ "+cmd, room, "…")) + trDim.Render(" · ") + st.Render(state)
}

func drawSystem(text string, w int) []string {
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(text), "\n") {
		l = ansi.Truncate(l, w, "…")
		pad := max(0, (w-ansi.StringWidth(l))/2)
		out = append(out, strings.Repeat(" ", pad)+trDim.Render(l))
	}
	return out
}
