package jira

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func mdCheck(t *testing.T, md, wantContent string) {
	t.Helper()
	raw, err := MarkdownToADF(md)
	if err != nil {
		t.Fatalf("MarkdownToADF(%q): %v", md, err)
	}
	var got, want any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if err := json.Unmarshal([]byte(`{"type":"doc","version":1,"content":`+wantContent+`}`), &want); err != nil {
		t.Fatalf("bad golden: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("MarkdownToADF(%q)\n got: %s\nwant: %s", md, raw, wantContent)
	}
}

func mdItem(text string) string {
	return `{"type":"listItem","content":[{"type":"paragraph","content":[{"type":"text","text":"` + text + `"}]}]}`
}

func TestMarkdownADFTooLarge(t *testing.T) {
	if _, err := MarkdownToADF(strings.Repeat("a", 1<<20+1)); err == nil {
		t.Fatal("accepted input over 1 MiB")
	}
	if _, err := MarkdownToADF(strings.Repeat("a", 1<<20)); err != nil {
		t.Fatalf("rejected input of exactly 1 MiB: %v", err)
	}
}

func TestMarkdownADFCodeBlockEdges(t *testing.T) {
	mdCheck(t, "```\n```", `[{"type":"codeBlock"}]`)
	mdCheck(t, "~~~py\nx = 1\n\nstill", `[{"type":"codeBlock","attrs":{"language":"py"},"content":[{"type":"text","text":"x = 1\n\nstill"}]}]`)
}

func TestMarkdownADFListEdges(t *testing.T) {
	// A blank line keeps the list when a marker follows.
	mdCheck(t, "- a\n\n- b", `[{"type":"bulletList","content":[`+mdItem("a")+`,`+mdItem("b")+`]}]`)
	// Kind change at one indent starts a new list.
	mdCheck(t, "- a\n1. b", `[{"type":"bulletList","content":[`+mdItem("a")+`]},{"type":"orderedList","content":[`+mdItem("b")+`]}]`)
	// Continuation line and tab nesting.
	mdCheck(t, "1) a\n   more\n\t- b", `[{"type":"orderedList","content":[{"type":"listItem","content":[
		{"type":"paragraph","content":[{"type":"text","text":"a more"}]},
		{"type":"bulletList","content":[`+mdItem("b")+`]}]}]}]`)
	// A blank line then a paragraph ends the list.
	mdCheck(t, "- a\n\ntext", `[{"type":"bulletList","content":[`+mdItem("a")+`]},{"type":"paragraph","content":[{"type":"text","text":"text"}]}]`)
}

func TestMarkdownADFInlineEdges(t *testing.T) {
	mdCheck(t, "visit https://x.y now", `[{"type":"paragraph","content":[{"type":"text","text":"visit https://x.y now"}]}]`)
	mdCheck(t, "end\\", `[{"type":"paragraph","content":[{"type":"text","text":"end"}]}]`)
	mdCheck(t, "end  ", `[{"type":"paragraph","content":[{"type":"text","text":"end"}]}]`)
	mdCheck(t, "a * b * c", `[{"type":"paragraph","content":[{"type":"text","text":"a * b * c"}]}]`)
	mdCheck(t, "[*x*](mailto:a@b.c)", `[{"type":"paragraph","content":[
		{"type":"text","text":"x","marks":[{"type":"em"},{"type":"link","attrs":{"href":"mailto:a@b.c"}}]}]}]`)
	mdCheck(t, "**a `c` b**", `[{"type":"paragraph","content":[
		{"type":"text","text":"a ","marks":[{"type":"strong"}]},
		{"type":"text","text":"c","marks":[{"type":"strong"},{"type":"code"}]},
		{"type":"text","text":" b","marks":[{"type":"strong"}]}]}]`)
	mdCheck(t, "@[a1]", `[{"type":"paragraph","content":[{"type":"mention","attrs":{"id":"a1"}}]}]`)
}

func TestMarkdownADFRulesAndQuotes(t *testing.T) {
	mdCheck(t, "***\n___", `[{"type":"rule"},{"type":"rule"}]`)
	mdCheck(t, "> # H\n> - a", `[{"type":"blockquote","content":[
		{"type":"heading","attrs":{"level":1},"content":[{"type":"text","text":"H"}]},
		{"type":"bulletList","content":[`+mdItem("a")+`]}]}]`)
}
