package slack

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var updateRichText = flag.Bool("update-richtext", false, "rewrite testdata/draft_repro.golden.json")

func richJSON(t *testing.T, text string) string {
	t.Helper()
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(RichText(text).Elements); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

func TestRichText(t *testing.T) {
	sec := func(els string) string { return `[{"type":"rich_text_section","elements":[` + els + `]}]` }
	cases := []struct{ name, in, want string }{
		{"plain", "line 1\nline 2", sec(`{"type":"text","text":"line 1\nline 2"}`)},
		{"user", "hi <@U0B6L20KNAH>!", sec(`{"type":"text","text":"hi "},{"type":"user","user_id":"U0B6L20KNAH"},{"type":"text","text":"!"}`)},
		{"user with label", "<@U1|ann>", sec(`{"type":"user","user_id":"U1"}`)},
		{"channel", "in <#C0BB7ML1DRQ|ops>", sec(`{"type":"text","text":"in "},{"type":"channel","channel_id":"C0BB7ML1DRQ"}`)},
		{"here", "<!here> go", sec(`{"type":"broadcast","range":"here"},{"type":"text","text":" go"}`)},
		{"channel broadcast", "<!channel>", sec(`{"type":"broadcast","range":"channel"}`)},
		{"usergroup", "<!subteam^S123|@devs>", sec(`{"type":"usergroup","usergroup_id":"S123"}`)},
		{"link with label", "<https://x.io/a|docs>", sec(`{"type":"link","text":"docs","url":"https://x.io/a"}`)},
		{"link bare angle", "<https://x.io/a>", sec(`{"type":"link","url":"https://x.io/a"}`)},
		{"bare url", "see https://x.io/a.", sec(`{"type":"text","text":"see "},{"type":"link","url":"https://x.io/a"},{"type":"text","text":"."}`)},
		{"markdown link", "[docs](https://x.io)", sec(`{"type":"link","text":"docs","url":"https://x.io"}`)},
		{"bold", "a *b* c", sec(`{"type":"text","text":"a "},{"type":"text","text":"b","style":{"bold":true}},{"type":"text","text":" c"}`)},
		{"double bold", "**b**", sec(`{"type":"text","text":"b","style":{"bold":true}}`)},
		{"italic", "_i_", sec(`{"type":"text","text":"i","style":{"italic":true}}`)},
		{"strike", "~s~", sec(`{"type":"text","text":"s","style":{"strike":true}}`)},
		{"code", "run `go test ./...`", sec(`{"type":"text","text":"run "},{"type":"text","text":"go test ./...","style":{"code":true}}`)},
		{"code keeps markers", "`*x* <@U1>`", sec(`{"type":"text","text":"*x* <@U1>","style":{"code":true}}`)},
		{"nested", "*bold _both_*", sec(`{"type":"text","text":"bold ","style":{"bold":true}},{"type":"text","text":"both","style":{"bold":true,"italic":true}}`)},
		{"snake case", "snake_case_name", sec(`{"type":"text","text":"snake_case_name"}`)},
		{"arithmetic", "2*3*4", sec(`{"type":"text","text":"2*3*4"}`)},
		{"unclosed", "a *b", sec(`{"type":"text","text":"a *b"}`)},
		{"space after marker", "a * b *", sec(`{"type":"text","text":"a * b *"}`)},
		{"entities", "a &lt; b &amp; c", sec(`{"type":"text","text":"a < b & c"}`)},
		{"literal angle", "a < b > c", sec(`{"type":"text","text":"a < b > c"}`)},
		{"bullets", "• one\n- two",
			`[{"type":"rich_text_list","style":"bullet","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"one"}]},{"type":"rich_text_section","elements":[{"type":"text","text":"two"}]}]}]`},
		{"nested bullets", "- a\n  - b",
			`[{"type":"rich_text_list","style":"bullet","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a"}]}]},{"type":"rich_text_list","style":"bullet","indent":1,"elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"b"}]}]}]`},
		{"ordered", "1. a\n2. *b*",
			`[{"type":"rich_text_list","style":"ordered","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a"}]},{"type":"rich_text_section","elements":[{"type":"text","text":"b","style":{"bold":true}}]}]}]`},
		{"ordered offset", "3. c",
			`[{"type":"rich_text_list","style":"ordered","offset":2,"elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"c"}]}]}]`},
		{"fence", "```\ngo *test*\n```",
			`[{"type":"rich_text_preformatted","elements":[{"type":"text","text":"go *test*"}]}]`},
		{"one line fence", "```x```",
			`[{"type":"rich_text_preformatted","elements":[{"type":"text","text":"x"}]}]`},
		{"unclosed fence", "```\na\nb",
			`[{"type":"rich_text_preformatted","elements":[{"type":"text","text":"a\nb"}]}]`},
		{"quote", "> a\n&gt; *b*",
			`[{"type":"rich_text_quote","elements":[{"type":"text","text":"a\n"},{"type":"text","text":"b","style":{"bold":true}}]}]`},
		{"text around list", "intro\n- a\nafter",
			`[{"type":"rich_text_section","elements":[{"type":"text","text":"intro"}]},{"type":"rich_text_list","style":"bullet","elements":[{"type":"rich_text_section","elements":[{"type":"text","text":"a"}]}]},{"type":"rich_text_section","elements":[{"type":"text","text":"after"}]}]`},
		{"empty", "", sec(`{"type":"text"}`)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := richJSON(t, c.in); got != c.want {
				t.Fatalf("RichText(%q)\n got %s\nwant %s", c.in, got, c.want)
			}
		})
	}
}

// TestRichTextDraftRepro is the text whose draft (Dr0CN1DXDNBE, 2026-11-30)
// showed raw mrkdwn.
func TestRichTextDraftRepro(t *testing.T) {
	in, err := os.ReadFile(filepath.Join("testdata", "draft_repro.md"))
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(RichText(string(in)), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	golden := filepath.Join("testdata", "draft_repro.golden.json")
	if *updateRichText {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("got\n%s", got)
	}
}
