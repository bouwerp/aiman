package slack

import (
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// drafts.create takes rich_text blocks and does not parse mrkdwn, so a draft
// built from the same text `send` posts must be converted first. RichText
// reads Slack mrkdwn (and the common markdown spellings `**bold**` and
// `[label](url)`) into one rich_text block. Anything it does not recognise
// stays as literal text, newlines included.

// rtStyle is a rich_text text style.
type rtStyle struct {
	Bold   bool `json:"bold,omitempty"`
	Italic bool `json:"italic,omitempty"`
	Strike bool `json:"strike,omitempty"`
	Code   bool `json:"code,omitempty"`
}

// rtInline is one inline rich_text element: text, link, user, channel,
// usergroup or broadcast.
type rtInline struct {
	Type        string   `json:"type"`
	Text        string   `json:"text,omitempty"`
	URL         string   `json:"url,omitempty"`
	UserID      string   `json:"user_id,omitempty"`
	ChannelID   string   `json:"channel_id,omitempty"`
	UsergroupID string   `json:"usergroup_id,omitempty"`
	Range       string   `json:"range,omitempty"`
	Style       *rtStyle `json:"style,omitempty"`
}

// rtContainer is a rich_text_section, _preformatted or _quote.
type rtContainer struct {
	Type     string     `json:"type"`
	Elements []rtInline `json:"elements"`
}

// rtList is a rich_text_list of sections.
type rtList struct {
	Type     string        `json:"type"`
	Style    string        `json:"style"`
	Indent   int           `json:"indent,omitempty"`
	Offset   int           `json:"offset,omitempty"`
	Elements []rtContainer `json:"elements"`
}

// RichTextBlock is a rich_text block.
type RichTextBlock struct {
	Type     string `json:"type"`
	Elements []any  `json:"elements"`
}

var (
	rtListLine  = regexp.MustCompile(`^( *)(•|-|\*|(\d+)[.)])[ \t]+(.*)$`)
	rtQuoteLine = regexp.MustCompile(`^(?:>|&gt;) ?(.*)$`)
	rtEntities  = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&")
)

// RichText converts mrkdwn into one rich_text block.
func RichText(text string) RichTextBlock {
	b := &rtBuilder{}
	text = strings.TrimRight(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	lines := strings.Split(text, "\n")
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "```"):
			i = b.fence(lines, i)
		case rtListLine.MatchString(line):
			b.listItem(rtListLine.FindStringSubmatch(line))
		case rtQuoteLine.MatchString(line):
			b.quote(rtQuoteLine.FindStringSubmatch(line)[1])
		default:
			b.text(line)
		}
	}
	b.flush()
	if len(b.out) == 0 {
		b.out = append(b.out, rtContainer{Type: "rich_text_section", Elements: []rtInline{{Type: "text", Text: text}}})
	}
	return RichTextBlock{Type: "rich_text", Elements: b.out}
}

type rtBuilder struct {
	out    []any
	para   []string // plain lines waiting for a section
	quotes []string // quote lines waiting for a rich_text_quote
	list   *rtList
}

func (b *rtBuilder) flush() {
	b.flushPara()
	b.flushQuote()
	b.flushList()
}

func (b *rtBuilder) flushPara() {
	if len(b.para) == 0 {
		return
	}
	text := strings.Join(b.para, "\n")
	b.para = nil
	if els := parseInline(text); len(els) > 0 {
		b.out = append(b.out, rtContainer{Type: "rich_text_section", Elements: els})
	}
}

func (b *rtBuilder) flushQuote() {
	if len(b.quotes) == 0 {
		return
	}
	text := strings.Join(b.quotes, "\n")
	b.quotes = nil
	if els := parseInline(text); len(els) > 0 {
		b.out = append(b.out, rtContainer{Type: "rich_text_quote", Elements: els})
	}
}

func (b *rtBuilder) flushList() {
	if b.list != nil {
		b.out = append(b.out, *b.list)
		b.list = nil
	}
}

func (b *rtBuilder) text(line string) {
	b.flushQuote()
	b.flushList()
	b.para = append(b.para, line)
}

func (b *rtBuilder) quote(line string) {
	b.flushPara()
	b.flushList()
	b.quotes = append(b.quotes, line)
}

// listItem adds one item. Items of one style and indent join one list; a
// change of either starts the next list, which is how Slack nests them.
func (b *rtBuilder) listItem(m []string) {
	b.flushPara()
	b.flushQuote()
	indent := len(m[1]) / 2
	style, offset := "bullet", 0
	if m[3] != "" {
		style = "ordered"
		if n, err := strconv.Atoi(m[3]); err == nil && n > 1 {
			offset = n - 1
		}
	}
	if b.list == nil || b.list.Style != style || b.list.Indent != indent {
		b.flushList()
		b.list = &rtList{Type: "rich_text_list", Style: style, Indent: indent, Offset: offset}
	}
	els := parseInline(m[4])
	if len(els) == 0 {
		els = []rtInline{{Type: "text", Text: " "}}
	}
	b.list.Elements = append(b.list.Elements, rtContainer{Type: "rich_text_section", Elements: els})
}

// fence reads a ``` block starting at lines[i] and returns the index of its
// last line. An unclosed fence runs to the end of the text.
func (b *rtBuilder) fence(lines []string, i int) int {
	b.flush()
	first := strings.TrimPrefix(strings.TrimSpace(lines[i]), "```")
	if idx := strings.Index(first, "```"); idx >= 0 {
		b.pre(first[:idx])
		if rest := strings.TrimSpace(first[idx+3:]); rest != "" {
			b.para = append(b.para, rest)
		}
		return i
	}
	var body []string
	if first != "" {
		body = append(body, first)
	}
	j := i + 1
	for ; j < len(lines); j++ {
		t := strings.TrimRight(lines[j], " \t")
		if strings.HasSuffix(t, "```") {
			if last := strings.TrimSuffix(t, "```"); strings.TrimSpace(last) != "" {
				body = append(body, last)
			}
			break
		}
		body = append(body, lines[j])
	}
	b.pre(strings.Join(body, "\n"))
	if j >= len(lines) {
		return len(lines) - 1
	}
	return j
}

func (b *rtBuilder) pre(text string) {
	if text == "" {
		text = " "
	}
	b.out = append(b.out, rtContainer{Type: "rich_text_preformatted",
		Elements: []rtInline{{Type: "text", Text: rtEntities.Replace(text)}}})
}

// parseInline converts one run of mrkdwn into inline elements.
func parseInline(s string) []rtInline {
	var p inlineParser
	p.parse(s, rtStyle{})
	return p.out
}

type inlineParser struct {
	out []rtInline
	buf strings.Builder
	cur rtStyle
}

func (p *inlineParser) flushText() {
	if p.buf.Len() == 0 {
		return
	}
	p.emit(rtInline{Type: "text", Text: rtEntities.Replace(p.buf.String())}, p.cur)
	p.buf.Reset()
}

// emit appends el with style, merging adjacent text of the same style.
func (p *inlineParser) emit(el rtInline, st rtStyle) {
	if st != (rtStyle{}) {
		s := st
		el.Style = &s
	}
	if n := len(p.out); n > 0 && el.Type == "text" && p.out[n-1].Type == "text" && sameStyle(p.out[n-1].Style, el.Style) {
		p.out[n-1].Text += el.Text
		return
	}
	p.out = append(p.out, el)
}

func sameStyle(a, b *rtStyle) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func (p *inlineParser) parse(s string, st rtStyle) {
	p.flushText()
	prev := p.cur
	p.cur = st
	for i := 0; i < len(s); {
		if n := p.special(s, i, st); n > 0 {
			i += n
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		p.buf.WriteRune(r)
		i += size
	}
	p.flushText()
	p.cur = prev
}

// special handles an element starting at s[i] and returns the bytes it
// consumed, or 0 when s[i] is plain text.
func (p *inlineParser) special(s string, i int, st rtStyle) int {
	switch s[i] {
	case '<':
		return p.angle(s, i, st)
	case '`':
		return p.code(s, i, st)
	case '[':
		return p.mdLink(s, i, st)
	case '*', '_', '~':
		return p.styled(s, i, st)
	case 'h':
		return p.bareURL(s, i, st)
	}
	return 0
}

// angle handles <@U…>, <#C…|name>, <!here>, <!subteam^S…>, <url|label>.
func (p *inlineParser) angle(s string, i int, st rtStyle) int {
	end := strings.IndexByte(s[i:], '>')
	if end < 0 {
		return 0
	}
	body := s[i+1 : i+end]
	if body == "" || strings.ContainsAny(body, "<\n") {
		return 0
	}
	target, label, _ := strings.Cut(body, "|")
	if strings.ContainsAny(target, " \t") {
		return 0
	}
	var el rtInline
	switch {
	case strings.HasPrefix(target, "@U") || strings.HasPrefix(target, "@W"):
		el = rtInline{Type: "user", UserID: target[1:]}
	case strings.HasPrefix(target, "#C") || strings.HasPrefix(target, "#G"):
		el = rtInline{Type: "channel", ChannelID: target[1:]}
	case strings.HasPrefix(target, "!subteam^"):
		el = rtInline{Type: "usergroup", UsergroupID: strings.TrimPrefix(target, "!subteam^")}
	case target == "!here" || target == "!channel" || target == "!everyone":
		el = rtInline{Type: "broadcast", Range: target[1:]}
	case strings.Contains(target, "://") || strings.HasPrefix(target, "mailto:"):
		el = rtInline{Type: "link", URL: target, Text: rtEntities.Replace(label)}
	default:
		return 0
	}
	p.flushText()
	p.emit(el, st)
	return end + 1
}

// code handles `code`; its content is literal.
func (p *inlineParser) code(s string, i int, st rtStyle) int {
	end := strings.IndexByte(s[i+1:], '`')
	if end <= 0 || strings.Contains(s[i+1:i+1+end], "\n") {
		return 0
	}
	p.flushText()
	cs := st
	cs.Code = true
	p.emit(rtInline{Type: "text", Text: rtEntities.Replace(s[i+1 : i+1+end])}, cs)
	return end + 2
}

// mdLink handles markdown [label](url).
func (p *inlineParser) mdLink(s string, i int, st rtStyle) int {
	close := strings.Index(s[i:], "](")
	if close < 0 {
		return 0
	}
	label := s[i+1 : i+close]
	rest := s[i+close+2:]
	end := strings.IndexByte(rest, ')')
	if end <= 0 || strings.ContainsAny(label, "\n[]") {
		return 0
	}
	url := rest[:end]
	if strings.ContainsAny(url, " \t\n") || !strings.Contains(url, "://") && !strings.HasPrefix(url, "mailto:") {
		return 0
	}
	p.flushText()
	p.emit(rtInline{Type: "link", URL: url, Text: rtEntities.Replace(label)}, st)
	return close + 2 + end + 1
}

// bareURL handles http:// and https:// URLs written without brackets.
func (p *inlineParser) bareURL(s string, i int, st rtStyle) int {
	if !strings.HasPrefix(s[i:], "http://") && !strings.HasPrefix(s[i:], "https://") || wordBefore(s, i) {
		return 0
	}
	end := i
	for end < len(s) && !unicode.IsSpace(rune(s[end])) && !strings.ContainsRune("<>|", rune(s[end])) {
		end++
	}
	url := strings.TrimRight(s[i:end], ".,;:!?'\"")
	if strings.HasSuffix(url, ")") && !strings.Contains(url, "(") {
		url = strings.TrimSuffix(url, ")")
	}
	if !strings.Contains(url[strings.Index(url, "://")+3:], ".") && !strings.Contains(url, "localhost") {
		return 0
	}
	p.flushText()
	p.emit(rtInline{Type: "link", URL: url}, st)
	return len(url)
}

// styled handles *bold*, **bold**, _italic_ and ~strike~. A marker opens only
// after a non-word character and before a non-space, and closes on the same
// line before a non-word character, so snake_case and 2*3*4 stay text.
func (p *inlineParser) styled(s string, i int, st rtStyle) int {
	if wordBefore(s, i) {
		return 0
	}
	for _, m := range []string{"**", "*", "_", "~"} {
		if !strings.HasPrefix(s[i:], m) {
			continue
		}
		open := i + len(m)
		if open >= len(s) || unicode.IsSpace(rune(s[open])) || strings.HasPrefix(s[open:], m[:1]) {
			continue
		}
		close := findCloser(s, open, m)
		if close < 0 {
			continue
		}
		ns := st
		switch m[0] {
		case '*':
			ns.Bold = true
		case '_':
			ns.Italic = true
		case '~':
			ns.Strike = true
		}
		p.parse(s[open:close], ns)
		return close + len(m) - i
	}
	return 0
}

func findCloser(s string, from int, m string) int {
	for j := from + 1; j+len(m) <= len(s); j++ {
		if s[j] == '\n' {
			return -1
		}
		if !strings.HasPrefix(s[j:], m) || unicode.IsSpace(rune(s[j-1])) {
			continue
		}
		after := j + len(m)
		if after < len(s) && (s[after] == m[0] || isWord(s[after:])) {
			continue
		}
		return j
	}
	return -1
}

func wordBefore(s string, i int) bool {
	if i == 0 {
		return false
	}
	r, _ := utf8.DecodeLastRuneInString(s[:i])
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func isWord(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}
