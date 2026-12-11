package feed_test

import (
	"testing"

	"github.com/bouwerp/aiman/internal/feed"
)

func TestParseReplyTakesTheLastObject(t *testing.T) {
	stdout := "Thinking about it.\n" +
		`{"summary":"draft one"}` + "\nOn reflection:\n```json\n" +
		`{
  "topics": [{"topic": "repo:acme/api", "text": "deploy finished", "events": [812]}],
  "summary": "one question"
}` + "\n```\nDone.\n"
	r, err := feed.ParseReply(stdout)
	if err != nil {
		t.Fatal(err)
	}
	if r.Summary != "one question" {
		t.Errorf("Summary = %q, want the last object's", r.Summary)
	}
	if len(r.Topics) != 1 || r.Topics[0].Events[0] != 812 || r.Topics[0].Text != "deploy finished" {
		t.Errorf("Topics = %+v", r.Topics)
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
