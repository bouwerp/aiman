package ui

// Hand-rolled Markdown: block parser plus styled-word wrapping. Output lines
// never exceed the requested width.

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

var (
	mdYellow = a1Wait
	mdPlain  = lipgloss.NewStyle().Foreground(a1BoldText)
	mdDim    = lipgloss.NewStyle().Foreground(a1Dim)
	mdAccent = lipgloss.NewStyle().Foreground(a1Work)
	mdBold   = lipgloss.NewStyle().Foreground(a1BoldText).Bold(true)
)

type mdSpan struct {
	text string
	st   lipgloss.Style
}

var (
	mdReList   = regexp.MustCompile(`^(\s*)([-*+]|\d+[.)])\s+(.*)$`)
	mdReHead   = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*\s*$`)
	mdReFence  = regexp.MustCompile("^\\s*(```+|~~~+)\\s*([\\w+-]*)")
	mdReTblSep = regexp.MustCompile(`^\s*\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)*\|?\s*$`)
	mdReHR     = regexp.MustCompile(`^\s*(?:(?:-\s*){3,}|(?:\*\s*){3,}|(?:_\s*){3,})$`)
)

// renderMarkdown returns display lines no wider than w.
func renderMarkdown(src string, w int) []string {
	out := renderMarkdownRaw(src, w)
	for i, l := range out {
		if ansi.StringWidth(l) > w {
			out[i] = ansi.Truncate(l, w, "")
		}
	}
	return out
}

func renderMarkdownRaw(src string, w int) []string {
	w = max(w, 8)
	lines := strings.Split(strings.ReplaceAll(src, "\t", "    "), "\n")
	var out []string
	blank := func() {
		if len(out) > 0 && out[len(out)-1] != "" {
			out = append(out, "")
		}
	}
	for i := 0; i < len(lines); {
		l := lines[i]
		t := strings.TrimSpace(l)
		switch {
		case t == "":
			i++
		case mdReFence.MatchString(l):
			m := mdReFence.FindStringSubmatch(l)
			var code []string
			i++
			for i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), m[1][:3]) {
				code = append(code, lines[i])
				i++
			}
			i++
			blank()
			out = append(out, mdCodeBox(code, m[2], w)...)
			blank()
		case mdReHead.MatchString(t):
			m := mdReHead.FindStringSubmatch(t)
			blank()
			st := mdAccent.Bold(true)
			if len(m[1]) > 2 {
				st = mdBold
			}
			hl := mdWrapSpans(mdInline(m[2], st), w)
			out = append(out, hl...)
			if len(m[1]) <= 2 {
				rw := w
				if len(m[1]) == 2 {
					rw = min(w, mdMaxWidth(hl))
				}
				out = append(out, mdDim.Render(strings.Repeat("─", rw)))
			}
			i++
		case mdReHR.MatchString(t):
			blank()
			out = append(out, mdDim.Render(strings.Repeat("─", w)))
			i++
		case strings.HasPrefix(t, "|") && i+1 < len(lines) && mdReTblSep.MatchString(lines[i+1]):
			var rows [][]string
			rows = append(rows, mdCells(l))
			i += 2
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), "|") {
				rows = append(rows, mdCells(lines[i]))
				i++
			}
			blank()
			out = append(out, mdTable(rows, w)...)
			blank()
		case strings.HasPrefix(t, ">"):
			var q []string
			for i < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[i]), ">") {
				s := strings.TrimPrefix(strings.TrimSpace(lines[i]), ">")
				q = append(q, strings.TrimPrefix(s, " "))
				i++
			}
			blank()
			for _, ql := range renderMarkdownRaw(strings.Join(q, "\n"), w-2) {
				out = append(out, mdDim.Render("│ ")+ql)
			}
			blank()
		case mdReList.MatchString(l):
			blank()
			i = mdList(lines, i, w, &out)
			blank()
		default:
			blank()
			var para []string
			for i < len(lines) && strings.TrimSpace(lines[i]) != "" && !mdStartsBlock(lines, i) {
				para = append(para, strings.TrimSpace(lines[i]))
				i++
			}
			out = append(out, mdWrapSpans(mdInline(strings.Join(para, " "), mdPlain), w)...)
		}
	}
	for len(out) > 0 && out[len(out)-1] == "" {
		out = out[:len(out)-1]
	}
	return out
}

func mdStartsBlock(lines []string, i int) bool {
	l, t := lines[i], strings.TrimSpace(lines[i])
	return mdReFence.MatchString(l) || mdReHead.MatchString(t) || mdReList.MatchString(l) ||
		strings.HasPrefix(t, ">") || mdReHR.MatchString(t) ||
		(strings.HasPrefix(t, "|") && i+1 < len(lines) && mdReTblSep.MatchString(lines[i+1]))
}

// list renders a run of list items with nesting from indentation.
func mdList(lines []string, i, w int, out *[]string) int {
	base := -1
	var levels []int // indent columns seen, one per nesting level
	for i < len(lines) {
		m := mdReList.FindStringSubmatch(lines[i])
		if m == nil {
			break
		}
		ind := len(m[1])
		if base < 0 {
			base = ind
		}
		for len(levels) > 0 && ind < levels[len(levels)-1] {
			levels = levels[:len(levels)-1]
		}
		if len(levels) == 0 || ind > levels[len(levels)-1] {
			levels = append(levels, ind)
		}
		lvl := len(levels) - 1
		text := m[3]
		i++
		// Lazy continuation: indented non-blank lines that do not start a block.
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" && !mdReList.MatchString(lines[i]) &&
			!mdStartsBlock(lines, i) {
			text += " " + strings.TrimSpace(lines[i])
			i++
		}
		marker := []string{"•", "◦", "▪"}[lvl%3]
		if m[2][0] >= '0' && m[2][0] <= '9' {
			marker = m[2]
		}
		pad := strings.Repeat("  ", lvl)
		mw := ansi.StringWidth(marker) + 1
		body := mdWrapSpans(mdInline(text, mdPlain), w-len(pad)-mw)
		for j, bl := range body {
			if j == 0 {
				*out = append(*out, pad+mdAccent.Render(marker)+" "+bl)
			} else {
				*out = append(*out, pad+strings.Repeat(" ", mw)+bl)
			}
		}
		// A blank line between items of one list does not end it.
		if i+1 < len(lines) && strings.TrimSpace(lines[i]) == "" && mdReList.MatchString(lines[i+1]) {
			i++
		}
	}
	return i
}

func mdCodeBox(code []string, lang string, w int) []string {
	inner := max(w-4, 1)
	out := make([]string, 0, len(code)+2)
	label := ""
	if lang != "" {
		label = " " + lang + " "
	}
	top := max(0, w-3-ansi.StringWidth(label))
	out = append(out, mdDim.Render("╭─")+mdAccent.Render(label)+mdDim.Render(strings.Repeat("─", top)+"╮"))
	for _, c := range code {
		c = ansi.Truncate(c, inner, "…")
		pad := strings.Repeat(" ", max(0, inner-ansi.StringWidth(c)))
		out = append(out, mdDim.Render("│ ")+lipgloss.NewStyle().Foreground(mdYellow).Render(c)+pad+mdDim.Render(" │"))
	}
	out = append(out, mdDim.Render("╰"+strings.Repeat("─", max(0, w-2))+"╯"))
	return out
}

func mdCells(l string) []string {
	t := strings.TrimSpace(l)
	t = strings.TrimSuffix(strings.TrimPrefix(t, "|"), "|")
	var out []string
	var cur strings.Builder
	inCode := false
	t = strings.ReplaceAll(t, `\|`, "\x00")
	for _, r := range t {
		switch {
		case r == '`':
			inCode = !inCode
			cur.WriteRune(r)
		case r == '|' && !inCode:
			out = append(out, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	out = append(out, strings.TrimSpace(cur.String()))
	for i := range out {
		out[i] = strings.ReplaceAll(out[i], "\x00", "|")
	}
	return out
}

// table lays columns out to fit w, wrapping the widest cells.
func mdTable(rows [][]string, w int) []string {
	n := 0
	for _, r := range rows {
		n = max(n, len(r))
	}
	natural := make([]int, n)
	for _, r := range rows {
		for c, cell := range r {
			natural[c] = max(natural[c], ansi.StringWidth(ansi.Strip(mdRenderInline(cell, mdPlain))))
		}
	}
	widths := append([]int{}, natural...)
	avail := w - 3*(n-1)
	for mdSum(widths) > avail {
		big := 0
		for c := range widths {
			if widths[c] > widths[big] {
				big = c
			}
		}
		if widths[big] <= 6 {
			break
		}
		widths[big]--
	}
	var out []string
	sep := mdDim.Render(" │ ")
	for ri, r := range rows {
		st := mdPlain
		if ri == 0 {
			st = mdBold
		}
		cols := make([][]string, n)
		h := 1
		for c := 0; c < n; c++ {
			txt := ""
			if c < len(r) {
				txt = r[c]
			}
			cols[c] = mdWrapSpans(mdInline(txt, st), widths[c])
			h = max(h, len(cols[c]))
		}
		for k := 0; k < h; k++ {
			var b strings.Builder
			for c := 0; c < n; c++ {
				cell := ""
				if k < len(cols[c]) {
					cell = cols[c][k]
				}
				if c > 0 {
					b.WriteString(sep)
				}
				b.WriteString(cell + strings.Repeat(" ", max(0, widths[c]-ansi.StringWidth(cell))))
			}
			out = append(out, strings.TrimRight(b.String(), " "))
		}
		if ri == 0 {
			parts := make([]string, n)
			for c := range parts {
				parts[c] = strings.Repeat("─", widths[c])
			}
			out = append(out, mdDim.Render(strings.Join(parts, "─┼─")))
		}
	}
	return out
}

func mdSum(xs []int) int {
	s := 0
	for _, x := range xs {
		s += x
	}
	return s
}

func mdMaxWidth(ls []string) int {
	m := 0
	for _, l := range ls {
		m = max(m, ansi.StringWidth(l))
	}
	return m
}

// inline splits text into styled spans: `code`, **bold**, *em*, [text](url).
func mdInline(s string, base lipgloss.Style) []mdSpan {
	var out []mdSpan
	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, mdSpan{text: cur.String(), st: base})
			cur.Reset()
		}
	}
	for i := 0; i < len(s); {
		switch {
		case s[i] == '`':
			if j := strings.IndexByte(s[i+1:], '`'); j >= 0 {
				flush()
				out = append(out, mdSpan{s[i+1 : i+1+j], lipgloss.NewStyle().Foreground(a1Prompt).Background(a1SelectedBg)})
				i += j + 2
				continue
			}
		case strings.HasPrefix(s[i:], "**"):
			if j := strings.Index(s[i+2:], "**"); j > 0 {
				flush()
				out = append(out, mdInline(s[i+2:i+2+j], base.Bold(true))...)
				i += j + 4
				continue
			}
		case (s[i] == '*' || s[i] == '_') && i+1 < len(s) && s[i+1] != ' ' && (i == 0 || s[i-1] == ' '):
			if j := strings.IndexByte(s[i+1:], s[i]); j > 0 {
				flush()
				out = append(out, mdInline(s[i+1:i+1+j], base.Italic(true))...)
				i += j + 2
				continue
			}
		case s[i] == '[':
			if j := strings.Index(s[i:], "]("); j > 0 {
				if k := strings.IndexByte(s[i+j:], ')'); k > 0 {
					flush()
					text, url := s[i+1:i+j], s[i+j+2:i+j+k]
					out = append(out, mdSpan{text, lipgloss.NewStyle().Foreground(a1Work).Underline(true)})
					if url != text && len(url) <= 40 {
						out = append(out, mdSpan{" ‹" + url + "›", mdDim})
					}
					i += j + k + 1
					continue
				}
			}
		}
		cur.WriteByte(s[i])
		i++
	}
	flush()
	return out
}

func mdRenderInline(s string, base lipgloss.Style) string {
	var b strings.Builder
	for _, sp := range mdInline(s, base) {
		b.WriteString(sp.st.Render(sp.text))
	}
	return b.String()
}

// wrapSpans word-wraps styled spans to w; each word is styled on its own so
// no style runs across a line break. Over-long words are hard-broken.
func mdWrapSpans(spans []mdSpan, w int) []string {
	type word struct {
		parts       []mdSpan // a word may straddle spans (e.g. "foo**bar**")
		width       int
		first, last int // span indexes, so a space inside one span keeps its style
	}
	var words []word
	cur := word{}
	push := func() {
		if cur.width > 0 {
			words = append(words, cur)
		}
		cur = word{}
	}
	for si, sp := range spans {
		for k, f := range strings.Split(sp.text, " ") {
			if k > 0 {
				push()
			}
			if f != "" {
				if len(cur.parts) == 0 {
					cur.first = si
				}
				cur.last = si
				cur.parts = append(cur.parts, mdSpan{f, sp.st})
				cur.width += ansi.StringWidth(f)
			}
		}
	}
	push()
	var lines []string
	var line strings.Builder
	lw := 0
	emit := func() {
		lines = append(lines, line.String())
		line.Reset()
		lw = 0
	}
	prev := -1
	for _, wd := range words {
		if lw > 0 && lw+1+wd.width > w {
			emit()
		}
		if lw > 0 {
			if prev >= 0 && prev < len(spans) && prev == wd.first {
				line.WriteString(spans[prev].st.Render(" "))
			} else {
				line.WriteString(" ")
			}
			lw++
		}
		prev = wd.last
		for _, p := range wd.parts {
			t := p.text
			for lw+ansi.StringWidth(t) > w && w > 0 {
				room := w - lw
				if room <= 0 {
					emit()
					continue
				}
				head := ansi.Truncate(t, room, "")
				if head == "" {
					_, n := utf8.DecodeRuneInString(t)
					head = t[:n]
				}
				line.WriteString(p.st.Render(head))
				emit()
				t = t[len(head):]
			}
			line.WriteString(p.st.Render(t))
			lw += ansi.StringWidth(t)
		}
	}
	if lw > 0 || len(lines) == 0 {
		emit()
	}
	return lines
}
