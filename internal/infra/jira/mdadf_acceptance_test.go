package jira_test

// Acceptance tests for the jira-cli design (piece J1). Do not edit.

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/jira"
)

// accADF converts md and compares the result with the doc whose content is
// wantContent (a JSON array), as decoded JSON values.
func accADF(t *testing.T, md, wantContent string) {
	t.Helper()
	raw, err := jira.MarkdownToADF(md)
	if err != nil {
		t.Fatalf("MarkdownToADF(%q): %v", md, err)
	}
	var got, want any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, raw)
	}
	if err := json.Unmarshal([]byte(`{"type":"doc","version":1,"content":`+wantContent+`}`), &want); err != nil {
		t.Fatalf("bad golden: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		g, _ := json.MarshalIndent(got, "", "  ")
		w, _ := json.MarshalIndent(want, "", "  ")
		t.Errorf("MarkdownToADF(%q)\n got: %s\nwant: %s", md, g, w)
	}
}

func TestMarkdownADFEmpty(t *testing.T) {
	accADF(t, "", `[]`)
	accADF(t, "  \n\n\t\n", `[]`)
}

func TestMarkdownADFParagraphs(t *testing.T) {
	accADF(t, "First line\nsame paragraph\n\n  Second paragraph  ", `[
		{"type":"paragraph","content":[{"type":"text","text":"First line same paragraph"}]},
		{"type":"paragraph","content":[{"type":"text","text":"Second paragraph"}]}
	]`)
	accADF(t, "| a | b |", `[
		{"type":"paragraph","content":[{"type":"text","text":"| a | b |"}]}
	]`)
}

func TestMarkdownADFHeadings(t *testing.T) {
	accADF(t, "# One\n## Two ##\ntext under\n###### Six\n####### Seven\n\n#NoSpace", `[
		{"type":"heading","attrs":{"level":1},"content":[{"type":"text","text":"One"}]},
		{"type":"heading","attrs":{"level":2},"content":[{"type":"text","text":"Two"}]},
		{"type":"paragraph","content":[{"type":"text","text":"text under"}]},
		{"type":"heading","attrs":{"level":6},"content":[{"type":"text","text":"Six"}]},
		{"type":"paragraph","content":[{"type":"text","text":"####### Seven"}]},
		{"type":"paragraph","content":[{"type":"text","text":"#NoSpace"}]}
	]`)
}

func TestMarkdownADFBulletList(t *testing.T) {
	accADF(t, "- a\n* b\n  - b1\n  + b2\n- c", `[
		{"type":"bulletList","content":[
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"a"}]}]},
			{"type":"listItem","content":[
				{"type":"paragraph","content":[{"type":"text","text":"b"}]},
				{"type":"bulletList","content":[
					{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"b1"}]}]},
					{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"b2"}]}]}
				]}
			]},
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"c"}]}]}
		]}
	]`)
}

func TestMarkdownADFOrderedList(t *testing.T) {
	accADF(t, "1. one\n2. two\n   1) two-a\n   - two-b\n3. three", `[
		{"type":"orderedList","content":[
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"one"}]}]},
			{"type":"listItem","content":[
				{"type":"paragraph","content":[{"type":"text","text":"two"}]},
				{"type":"orderedList","content":[
					{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"two-a"}]}]}
				]},
				{"type":"bulletList","content":[
					{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"two-b"}]}]}
				]}
			]},
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"three"}]}]}
		]}
	]`)
	accADF(t, "3. c\n4. d", `[
		{"type":"orderedList","attrs":{"order":3},"content":[
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"c"}]}]},
			{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"d"}]}]}
		]}
	]`)
}

func TestMarkdownADFCodeBlock(t *testing.T) {
	accADF(t, "```go\nfunc main() {\n\tfmt.Println(\"*x*\")\n}\n```\n\n```\nplain\n```", `[
		{"type":"codeBlock","attrs":{"language":"go"},"content":[{"type":"text","text":"func main() {\n\tfmt.Println(\"*x*\")\n}"}]},
		{"type":"codeBlock","content":[{"type":"text","text":"plain"}]}
	]`)
}

func TestMarkdownADFBlockquote(t *testing.T) {
	accADF(t, "> quoted **bold**\n> more\n>\n> second", `[
		{"type":"blockquote","content":[
			{"type":"paragraph","content":[
				{"type":"text","text":"quoted "},
				{"type":"text","text":"bold","marks":[{"type":"strong"}]},
				{"type":"text","text":" more"}
			]},
			{"type":"paragraph","content":[{"type":"text","text":"second"}]}
		]}
	]`)
}

func TestMarkdownADFLinks(t *testing.T) {
	accADF(t, "see [the docs](https://example.com/a?b=c) and <https://x.y/z>", `[
		{"type":"paragraph","content":[
			{"type":"text","text":"see "},
			{"type":"text","text":"the docs","marks":[{"type":"link","attrs":{"href":"https://example.com/a?b=c"}}]},
			{"type":"text","text":" and "},
			{"type":"text","text":"https://x.y/z","marks":[{"type":"link","attrs":{"href":"https://x.y/z"}}]}
		]}
	]`)
	accADF(t, "[bad](ftp://x)", `[
		{"type":"paragraph","content":[{"type":"text","text":"[bad](ftp://x)"}]}
	]`)
	accADF(t, "**[x](https://a.b)**", `[
		{"type":"paragraph","content":[
			{"type":"text","text":"x","marks":[{"type":"strong"},{"type":"link","attrs":{"href":"https://a.b"}}]}
		]}
	]`)
}

func TestMarkdownADFMarks(t *testing.T) {
	accADF(t, "a **b** *c* _d_ `e` ~~f~~ __g__", `[
		{"type":"paragraph","content":[
			{"type":"text","text":"a "},
			{"type":"text","text":"b","marks":[{"type":"strong"}]},
			{"type":"text","text":" "},
			{"type":"text","text":"c","marks":[{"type":"em"}]},
			{"type":"text","text":" "},
			{"type":"text","text":"d","marks":[{"type":"em"}]},
			{"type":"text","text":" "},
			{"type":"text","text":"e","marks":[{"type":"code"}]},
			{"type":"text","text":" "},
			{"type":"text","text":"f","marks":[{"type":"strike"}]},
			{"type":"text","text":" "},
			{"type":"text","text":"g","marks":[{"type":"strong"}]}
		]}
	]`)
	accADF(t, "keep snake_case_name and `**raw**` and \\*lit\\*", `[
		{"type":"paragraph","content":[
			{"type":"text","text":"keep snake_case_name and "},
			{"type":"text","text":"**raw**","marks":[{"type":"code"}]},
			{"type":"text","text":" and *lit*"}
		]}
	]`)
}

func TestMarkdownADFHardBreaks(t *testing.T) {
	accADF(t, "one\\\ntwo\n\nthree  \nfour", `[
		{"type":"paragraph","content":[
			{"type":"text","text":"one"},{"type":"hardBreak"},{"type":"text","text":"two"}
		]},
		{"type":"paragraph","content":[
			{"type":"text","text":"three"},{"type":"hardBreak"},{"type":"text","text":"four"}
		]}
	]`)
}

func TestMarkdownADFMentions(t *testing.T) {
	accADF(t, "ping @[557058:abc-123] and @[5b10ac8d82e05b22cc7d4ef5|Ann Lee], not me@[x]", `[
		{"type":"paragraph","content":[
			{"type":"text","text":"ping "},
			{"type":"mention","attrs":{"id":"557058:abc-123"}},
			{"type":"text","text":" and "},
			{"type":"mention","attrs":{"id":"5b10ac8d82e05b22cc7d4ef5","text":"@Ann Lee"}},
			{"type":"text","text":", not me@[x]"}
		]}
	]`)
}

func TestMarkdownADFRule(t *testing.T) {
	accADF(t, "a\n\n---\n\nb", `[
		{"type":"paragraph","content":[{"type":"text","text":"a"}]},
		{"type":"rule"},
		{"type":"paragraph","content":[{"type":"text","text":"b"}]}
	]`)
}

func TestMarkdownADFRejectsInvalidUTF8(t *testing.T) {
	if raw, err := jira.MarkdownToADF("bad \xff byte"); err == nil {
		t.Fatalf("MarkdownToADF accepted invalid UTF-8: %s", raw)
	}
}
