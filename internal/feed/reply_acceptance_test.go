package feed_test

import (
	"testing"

	"github.com/bouwerp/aiman/internal/feed"
)

func TestParseReplyTakesTheLastObject(t *testing.T) {
	stdout := "Thinking about it.\n" +
		`{"summary":"draft one"}` + "\nOn reflection:\n```json\n" +
		`{
  "digest": [{"event": 812, "line": "deploy finished"}],
  "summary": "one question"
}` + "\n```\nDone.\n"
	r, err := feed.ParseReply(stdout)
	if err != nil {
		t.Fatal(err)
	}
	if r.Summary != "one question" {
		t.Errorf("Summary = %q, want the last object's", r.Summary)
	}
	if len(r.Digest) != 1 || r.Digest[0].Event != 812 || r.Digest[0].Line != "deploy finished" {
		t.Errorf("Digest = %+v", r.Digest)
	}
}

func TestParseReplyRefuses(t *testing.T) {
	cases := map[string]string{
		"no json":     "I could not decide.",
		"broken json": `{"actions": [`,
	}
	for name, stdout := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := feed.ParseReply(stdout); err == nil {
				t.Error("ParseReply succeeded, want an error")
			}
		})
	}
}
