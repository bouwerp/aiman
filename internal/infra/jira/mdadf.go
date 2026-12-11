package jira

import (
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// mdMaxBytes is the largest Markdown input MarkdownToADF accepts.
const mdMaxBytes = 1 << 20

// mdNode is one ADF node. Field order and omitempty keep absent keys absent.
type mdNode struct {
	Type    string         `json:"type"`
	Attrs   map[string]any `json:"attrs,omitempty"`
	Content []mdNode       `json:"content,omitempty"`
	Text    string         `json:"text,omitempty"`
	Marks   []mdMarkJSON   `json:"marks,omitempty"`
}

type mdMarkJSON struct {
	Type  string         `json:"type"`
	Attrs map[string]any `json:"attrs,omitempty"`
}

type mdDoc struct {
	Type    string   `json:"type"`
	Version int      `json:"version"`
	Content []mdNode `json:"content"`
}

// MarkdownToADF converts the Markdown subset in docs/specs/jira-cli.md
// ("Markdown to ADF") into an Atlassian Document Format document.
func MarkdownToADF(md string) (json.RawMessage, error) {
	if len(md) > mdMaxBytes {
		return nil, errors.New("markdown is over 1 MiB")
	}
	if !utf8.ValidString(md) {
		return nil, errors.New("markdown is not valid UTF-8")
	}
	md = strings.ReplaceAll(md, "\r\n", "\n")
	md = strings.ReplaceAll(md, "\r", "\n")
	content := mdBlocks(strings.Split(md, "\n"))
	if content == nil {
		content = []mdNode{}
	}
	return json.Marshal(mdDoc{Type: "doc", Version: 1, Content: content})
}

// ---- blocks ----

var (
	mdHeadLineRe  = regexp.MustCompile(`^(#{1,6})(?:[ \t]+(.*))?$`)
	mdHeadTailRe  = regexp.MustCompile(`(?:^|[ \t]+)#+$`)
	mdMarkerRe    = regexp.MustCompile(`^([-*+]|\d{1,9}[.)])(?:[ \t]+(.*))?$`)
	mdFenceOpenRe = regexp.MustCompile("^(`{3,}|~{3,})(.*)$")
)

func mdBlank(line string) bool { return strings.TrimSpace(line) == "" }

// mdIndent returns the width of the leading whitespace, a tab counting 4.
func mdIndent(line string) int {
	n := 0
	for _, r := range line {
		switch r {
		case ' ':
			n++
		case '\t':
			n += 4
		default:
			return n
		}
	}
	return n
}

func mdIsRule(line string) bool {
	t := strings.TrimSpace(line)
	return t == "---" || t == "***" || t == "___"
}

func mdIsQuote(line string) bool {
	return strings.HasPrefix(strings.TrimLeft(line, " \t"), ">")
}

func mdIsHeading(line string) bool {
	return mdHeadLineRe.MatchString(strings.TrimSpace(line))
}

func mdIsFence(line string) bool {
	return mdFenceOpenRe.MatchString(strings.TrimLeft(line, " \t"))
}

// mdMarker describes a list marker line.
type mdMarker struct {
	indent  int
	ordered bool
	number  int
	text    string
}

func mdParseMarker(line string) (mdMarker, bool) {
	if mdIsRule(line) {
		return mdMarker{}, false
	}
	m := mdMarkerRe.FindStringSubmatch(strings.TrimLeft(line, " \t"))
	if m == nil {
		return mdMarker{}, false
	}
	mk := mdMarker{indent: mdIndent(line), text: m[2]}
	if c := m[1][0]; c >= '0' && c <= '9' {
		mk.ordered = true
		mk.number, _ = strconv.Atoi(m[1][:len(m[1])-1])
	}
	return mk, true
}

// mdStartsBlock reports whether line starts a block that ends a paragraph.
func mdStartsBlock(line string) bool {
	if mdIsRule(line) || mdIsQuote(line) || mdIsHeading(line) || mdIsFence(line) {
		return true
	}
	_, ok := mdParseMarker(line)
	return ok
}

func mdBlocks(lines []string) []mdNode {
	var out []mdNode
	for i := 0; i < len(lines); {
		node, next, ok := mdBlock(lines, i)
		if ok {
			out = append(out, node)
		}
		i = next
	}
	return out
}

// mdBlock parses the block starting at lines[i] and returns the next index.
func mdBlock(lines []string, i int) (mdNode, int, bool) {
	line := lines[i]
	switch {
	case mdBlank(line):
		return mdNode{}, i + 1, false
	case mdIsFence(line):
		n, next := mdCodeBlock(lines, i)
		return n, next, true
	case mdIsRule(line):
		return mdNode{Type: "rule"}, i + 1, true
	case mdIsHeading(line):
		return mdHeading(line), i + 1, true
	case mdIsQuote(line):
		n, next := mdQuote(lines, i)
		return n, next, true
	}
	if mk, ok := mdParseMarker(line); ok {
		n, next := mdList(lines, i, mk.indent)
		return n, next, true
	}
	n, next := mdParagraph(lines, i)
	return n, next, true
}

func mdHeading(line string) mdNode {
	m := mdHeadLineRe.FindStringSubmatch(strings.TrimSpace(line))
	text := strings.TrimSpace(mdHeadTailRe.ReplaceAllString(m[2], ""))
	return mdNode{
		Type:    "heading",
		Attrs:   map[string]any{"level": len(m[1])},
		Content: mdInline(text),
	}
}

func mdCodeBlock(lines []string, i int) (mdNode, int) {
	m := mdFenceOpenRe.FindStringSubmatch(strings.TrimLeft(lines[i], " \t"))
	fence := m[1]
	node := mdNode{Type: "codeBlock"}
	if fields := strings.Fields(m[2]); len(fields) > 0 {
		node.Attrs = map[string]any{"language": fields[0]}
	}
	var body []string
	j := i + 1
	for ; j < len(lines); j++ {
		if mdClosesFence(lines[j], fence) {
			j++
			break
		}
		body = append(body, lines[j])
	}
	if text := strings.Join(body, "\n"); text != "" {
		node.Content = []mdNode{{Type: "text", Text: text}}
	}
	return node, j
}

func mdClosesFence(line, fence string) bool {
	t := strings.TrimSpace(line)
	if len(t) < len(fence) {
		return false
	}
	return strings.Trim(t, fence[:1]) == ""
}

func mdQuote(lines []string, i int) (mdNode, int) {
	var inner []string
	j := i
	for ; j < len(lines) && mdIsQuote(lines[j]); j++ {
		rest := strings.TrimLeft(lines[j], " \t")[1:]
		inner = append(inner, strings.TrimPrefix(rest, " "))
	}
	return mdNode{Type: "blockquote", Content: mdBlocks(inner)}, j
}

func mdParagraph(lines []string, i int) (mdNode, int) {
	paraLines := []string{lines[i]}
	j := i + 1
	for ; j < len(lines) && !mdBlank(lines[j]) && !mdStartsBlock(lines[j]); j++ {
		paraLines = append(paraLines, lines[j])
	}
	return mdParaNode(paraLines), j
}

// mdParaNode joins paragraph lines: a soft break is a space, a hard break
// is '\n', which mdInline turns into a hardBreak node.
func mdParaNode(lines []string) mdNode {
	var b strings.Builder
	for k, line := range lines {
		text, hard := mdLineBreak(line)
		b.WriteString(text)
		if k == len(lines)-1 {
			break
		}
		if hard {
			b.WriteByte('\n')
		} else {
			b.WriteByte(' ')
		}
	}
	return mdNode{Type: "paragraph", Content: mdInline(b.String())}
}

// mdLineBreak trims a line and reports whether it ends in a hard break.
func mdLineBreak(line string) (string, bool) {
	hard := strings.HasSuffix(line, "  ")
	t := strings.TrimSpace(line)
	trailing := len(t) - len(strings.TrimRight(t, `\`))
	if trailing%2 == 1 {
		hard = true
		t = strings.TrimSpace(t[:len(t)-1])
	}
	return t, hard
}

// ---- lists ----

type mdListState struct {
	node    mdNode
	ordered bool
	base    int
}

// mdList parses a list whose markers sit at indent base.
func mdList(lines []string, i, base int) (mdNode, int) {
	first, _ := mdParseMarker(lines[i])
	st := mdListState{ordered: first.ordered, base: base}
	st.node = mdNode{Type: "bulletList"}
	if first.ordered {
		st.node.Type = "orderedList"
		if first.number != 1 {
			st.node.Attrs = map[string]any{"order": first.number}
		}
	}
	var para []string
	j := i
	for j < len(lines) {
		next, ok := st.step(lines, j, &para)
		if !ok {
			break
		}
		j = next
	}
	st.flush(&para)
	return st.node, j
}

// step consumes the line at j and reports whether the list goes on.
func (st *mdListState) step(lines []string, j int, para *[]string) (int, bool) {
	line := lines[j]
	if mdBlank(line) {
		k := mdNextNonBlank(lines, j)
		mk, ok := mdParseMarker(mdLineAt(lines, k))
		if !ok || mk.indent < st.base {
			return j, false
		}
		return k, true
	}
	mk, isMarker := mdParseMarker(line)
	if !isMarker {
		if mdIndent(line) <= st.base || len(st.node.Content) == 0 {
			return j, false
		}
		*para = append(*para, line)
		return j + 1, true
	}
	switch {
	case mk.indent < st.base:
		return j, false
	case mk.indent >= st.base+2:
		st.flush(para)
		nested, next := mdList(lines, j, mk.indent)
		st.appendToItem(nested)
		return next, true
	case mk.ordered != st.ordered:
		return j, false
	}
	st.flush(para)
	st.node.Content = append(st.node.Content, mdNode{Type: "listItem"})
	*para = []string{mk.text}
	return j + 1, true
}

func mdLineAt(lines []string, k int) string {
	if k < len(lines) {
		return lines[k]
	}
	return ""
}

func mdNextNonBlank(lines []string, j int) int {
	for j < len(lines) && mdBlank(lines[j]) {
		j++
	}
	return j
}

// flush writes the pending paragraph lines into the current item.
func (st *mdListState) flush(para *[]string) {
	if *para == nil {
		return
	}
	item := st.lastItem()
	p := mdParaNode(*para)
	if n := len(item.Content); n > 0 && item.Content[n-1].Type == "paragraph" {
		// Continuation after a nested list: join with the item's paragraph.
		prev := &item.Content[n-1]
		prev.Content = mdMergeNodes(append(append(prev.Content, mdNode{Type: "text", Text: " "}), p.Content...))
	} else {
		item.Content = append(item.Content, p)
	}
	*para = nil
}

func (st *mdListState) lastItem() *mdNode {
	if len(st.node.Content) == 0 {
		st.node.Content = append(st.node.Content, mdNode{Type: "listItem"})
	}
	return &st.node.Content[len(st.node.Content)-1]
}

func (st *mdListState) appendToItem(n mdNode) {
	item := st.lastItem()
	if len(item.Content) == 0 {
		item.Content = append(item.Content, mdNode{Type: "paragraph"})
	}
	item.Content = append(item.Content, n)
}

// ---- inline ----

type mdMarks struct {
	strong, em, strike, code bool
	link                     string
}

func (m mdMarks) json() []mdMarkJSON {
	var out []mdMarkJSON
	add := func(on bool, t string) {
		if on {
			out = append(out, mdMarkJSON{Type: t})
		}
	}
	add(m.strong, "strong")
	add(m.em, "em")
	add(m.strike, "strike")
	add(m.code, "code")
	if m.link != "" {
		out = append(out, mdMarkJSON{Type: "link", Attrs: map[string]any{"href": m.link}})
	}
	return out
}

var (
	mdMentionRe  = regexp.MustCompile(`^@\[([A-Za-z0-9:_-]+)(?:\|([^\]\n]+))?\]`)
	mdAutoLinkRe = regexp.MustCompile(`^<((?:https?://|mailto:)[^\s<>]+)>`)
	mdLinkDestRe = regexp.MustCompile(`^\(([^\s()]+)\)`)
	mdSchemeRe   = regexp.MustCompile(`(?i)^(https?://|mailto:)`)
)

// mdInline parses inline Markdown into text, hardBreak and mention nodes.
func mdInline(s string) []mdNode {
	p := &mdInlineParser{}
	p.parse(s, mdMarks{})
	return mdMergeNodes(p.out)
}

type mdInlineParser struct {
	out []mdNode
	buf strings.Builder
	cur mdMarks
}

func (p *mdInlineParser) flush() {
	if p.buf.Len() == 0 {
		return
	}
	p.out = append(p.out, mdNode{Type: "text", Text: p.buf.String(), Marks: p.cur.json()})
	p.buf.Reset()
}

func (p *mdInlineParser) emit(n mdNode) {
	p.flush()
	p.out = append(p.out, n)
}

func (p *mdInlineParser) parse(s string, marks mdMarks) {
	p.flush()
	saved := p.cur
	p.cur = marks
	for i := 0; i < len(s); {
		i = p.step(s, i, marks)
	}
	p.flush()
	p.cur = saved
}

// step handles the construct at s[i] and returns the next index.
func (p *mdInlineParser) step(s string, i int, marks mdMarks) int {
	switch s[i] {
	case '\\':
		if i+1 < len(s) && mdIsASCIIPunct(s[i+1]) {
			p.buf.WriteByte(s[i+1])
			return i + 2
		}
	case '\n':
		p.emit(mdNode{Type: "hardBreak"})
		return i + 1
	case '`':
		if next, ok := p.codeSpan(s, i, marks); ok {
			return next
		}
	case '<':
		if m := mdAutoLinkRe.FindStringSubmatch(s[i:]); m != nil {
			p.parse(m[1], mdWithLink(marks, m[1]))
			return i + len(m[0])
		}
	case '[':
		if next, ok := p.link(s, i, marks); ok {
			return next
		}
	case '@':
		if next, ok := p.mention(s, i); ok {
			return next
		}
	case '*', '_', '~':
		if next, ok := p.emphasis(s, i, marks); ok {
			return next
		}
	}
	_, size := utf8.DecodeRuneInString(s[i:])
	p.buf.WriteString(s[i : i+size])
	return i + size
}

func mdWithLink(m mdMarks, href string) mdMarks {
	m.link = href
	return m
}

func mdIsASCIIPunct(c byte) bool {
	return c < 0x80 && unicode.IsPunct(rune(c)) || strings.ContainsRune("$+<=>^`|~", rune(c))
}

func (p *mdInlineParser) codeSpan(s string, i int, marks mdMarks) (int, bool) {
	n := mdRunLen(s, i, '`')
	delim := s[i : i+n]
	end := mdFindRun(s, i+n, delim)
	if end < 0 || end == i+n {
		return 0, false
	}
	code := marks
	code.code = true
	p.flush()
	p.out = append(p.out, mdNode{Type: "text", Text: s[i+n : end], Marks: code.json()})
	return end + n, true
}

// mdFindRun finds an exact run of '`' equal to delim at or after from.
func mdFindRun(s string, from int, delim string) int {
	for j := from; j < len(s); {
		if s[j] != '`' {
			j++
			continue
		}
		n := mdRunLen(s, j, '`')
		if n == len(delim) {
			return j
		}
		j += n
	}
	return -1
}

func mdRunLen(s string, i int, c byte) int {
	n := 0
	for i+n < len(s) && s[i+n] == c {
		n++
	}
	return n
}

func (p *mdInlineParser) link(s string, i int, marks mdMarks) (int, bool) {
	rb := mdMatchBracket(s, i)
	if rb < 0 {
		return 0, false
	}
	m := mdLinkDestRe.FindStringSubmatch(s[rb+1:])
	if m == nil {
		return 0, false
	}
	end := rb + 1 + len(m[0])
	if !mdSchemeRe.MatchString(m[1]) || rb == i+1 {
		p.buf.WriteString(s[i:end])
		return end, true
	}
	p.parse(s[i+1:rb], mdWithLink(marks, m[1]))
	return end, true
}

// mdMatchBracket returns the index of the ']' matching the '[' at i.
func mdMatchBracket(s string, i int) int {
	depth := 0
	for j := i; j < len(s); j++ {
		switch s[j] {
		case '\\':
			j++
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return j
			}
		case '\n':
			return -1
		}
	}
	return -1
}

func (p *mdInlineParser) mention(s string, i int) (int, bool) {
	if i > 0 {
		r, _ := utf8.DecodeLastRuneInString(s[:i])
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return 0, false
		}
	}
	m := mdMentionRe.FindStringSubmatch(s[i:])
	if m == nil {
		return 0, false
	}
	attrs := map[string]any{"id": m[1]}
	if m[2] != "" {
		attrs["text"] = "@" + m[2]
	}
	p.emit(mdNode{Type: "mention", Attrs: attrs})
	return i + len(m[0]), true
}

func (p *mdInlineParser) emphasis(s string, i int, marks mdMarks) (int, bool) {
	c := s[i]
	run := mdRunLen(s, i, c)
	n := 1
	if run >= 2 {
		n = 2
	}
	if c == '~' && n != 2 {
		return 0, false
	}
	if !mdCanOpen(s, i, n, c) {
		return 0, false
	}
	end := mdFindClose(s, i+n, n, c)
	if end < 0 {
		return 0, false
	}
	inner := marks
	switch {
	case c == '~':
		inner.strike = true
	case n == 2:
		inner.strong = true
	default:
		inner.em = true
	}
	p.parse(s[i+n:end], inner)
	return end + n, true
}

func mdCanOpen(s string, i, n int, c byte) bool {
	if i+n >= len(s) || mdIsSpace(s[i+n]) {
		return false
	}
	if c == '_' && i > 0 {
		r, _ := utf8.DecodeLastRuneInString(s[:i])
		return !mdIsWordRune(r)
	}
	return true
}

// mdFindClose finds the closing delimiter of n c's after a non-space,
// skipping escapes, code spans and (for a single delimiter) double runs.
func mdFindClose(s string, from, n int, c byte) int {
	for j := from; j < len(s); {
		switch s[j] {
		case '\\':
			j += 2
			continue
		case '`':
			if end := mdFindRun(s, j+mdRunLen(s, j, '`'), s[j:j+mdRunLen(s, j, '`')]); end >= 0 {
				j = end + mdRunLen(s, end, '`')
				continue
			}
		case c:
			run := mdRunLen(s, j, c)
			if j > from && mdClosesAt(s, j, run, n, c) {
				return j
			}
			j += run
			continue
		}
		j++
	}
	return -1
}

func mdClosesAt(s string, j, run, n int, c byte) bool {
	if mdIsSpace(s[j-1]) {
		return false
	}
	if n == 1 && run != 1 || n == 2 && run < 2 {
		return false
	}
	if c == '_' && j+n < len(s) {
		r, _ := utf8.DecodeRuneInString(s[j+n:])
		return !mdIsWordRune(r)
	}
	return true
}

func mdIsSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' }

func mdIsWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// mdMergeNodes merges neighbouring text nodes with equal marks and drops
// empty text nodes.
func mdMergeNodes(nodes []mdNode) []mdNode {
	var out []mdNode
	for _, n := range nodes {
		if n.Type == "text" && n.Text == "" {
			continue
		}
		if k := len(out); k > 0 && n.Type == "text" && out[k-1].Type == "text" && mdSameMarks(out[k-1].Marks, n.Marks) {
			out[k-1].Text += n.Text
			continue
		}
		out = append(out, n)
	}
	return out
}

func mdSameMarks(a, b []mdMarkJSON) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Type != b[i].Type || a[i].Attrs["href"] != b[i].Attrs["href"] {
			return false
		}
	}
	return true
}
