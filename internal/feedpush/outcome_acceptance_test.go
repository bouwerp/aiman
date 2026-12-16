//go:build acceptance_fs2

// Acceptance tests for feed-stats P2 (docs/specs/feed-stats.md §3.2, §4.1, §5). Do not edit: the piece's child must make them pass.

package feedpush_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/feedpush"
	"github.com/bouwerp/aiman/internal/transcript"
)

var ocT0 = time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)

func TestPushOutcomeRuleOfAndFacts(t *testing.T) {
	cases := map[string]string{
		"issue.status":                   "issue.status",
		"pr.merged":                      "pr.merged",
		"stack.UPDATE_ROLLBACK_COMPLETE": "stack.failed",
		"stack.CREATE_FAILED":            "stack.failed",
		"alarm.ALARM":                    "alarm.ALARM",
	}
	for kind, want := range cases {
		if got := feedpush.RuleOf(domain.FeedEvent{Kind: kind}); got != want {
			t.Errorf("RuleOf(%s) = %q, want %q", kind, got, want)
		}
	}
	target := feedpush.Target{SessionID: "s1", IssueKey: "PROJ-12"}
	hits := feedpush.Match([]domain.FeedEvent{pushEv(1, "issue.status", "jira/wave", "PROJ-12 In Progress → Blocked", ent(domain.FeedEntityIssue, "PROJ-12"))}, []feedpush.Target{target}, allOn)
	if len(hits) != 1 || hits[0].Rule != "issue.status" {
		t.Errorf("hits = %+v, want Rule set", hits)
	}

	facts := feedpush.NoteFacts([]domain.FeedEvent{
		pushEv(912, "issue.status", "jira/wave", "PROJ-12 In Progress → Blocked", ent(domain.FeedEntityIssue, "PROJ-12")),
		pushEv(913, "pr.review.changes_requested", "github/notifications", "acme/api#42 changes requested", ent(domain.FeedEntityPR, "acme/api#42")),
		pushEv(914, "stack.UPDATE_ROLLBACK_COMPLETE", "aws_stacks/prod", "api UPDATE_ROLLBACK_COMPLETE", ent(domain.FeedEntityRepo, "acme/api")),
		pushEv(915, "alarm.ALARM", "aws_alarms/prod", "api-5xx OK → ALARM", ent(domain.FeedEntityRepo, "acme/api")),
		pushEv(916, "issue.assignee", "jira/wave", "PROJ-12 assigned to Ann Lee", ent(domain.FeedEntityIssue, "PROJ-12")),
		pushEv(917, "pr.merged", "github/notifications", "acme/api#42 merged", ent(domain.FeedEntityPR, "acme/api#42")),
	})
	for _, want := range []string{"912", "913", "914", "915", "916", "917", "Blocked", "changes requested", "UPDATE_ROLLBACK_COMPLETE", "ALARM", "Ann Lee", "merged"} {
		if !slices.Contains(facts, want) {
			t.Errorf("facts %q lack %q", facts, want)
		}
	}
	for _, never := range []string{"PROJ-12", "acme/api#42", "acme/api"} {
		if slices.Contains(facts, never) {
			t.Errorf("facts %q hold the standing entity %q", facts, never)
		}
	}
}

func ocNote() domain.FeedPushNote {
	return domain.FeedPushNote{Note: 7, SessionID: "s1", PushedAt: ocT0.Add(-time.Minute), DeliveredAt: ocT0,
		Events: []int64{912, 913}, Subs: []string{"jira/wave"}, Rules: []string{"issue.status"}, Facts: []string{"912", "913", "Blocked"}}
}

func at(min int) time.Time { return ocT0.Add(time.Duration(min) * time.Minute) }

func tool(min int, name, input string) transcript.Item {
	return transcript.Item{ID: "t" + name + input, Kind: transcript.KindToolCall, At: at(min), ToolCall: &transcript.ToolCall{Name: name, Input: input}}
}

func say(min int, text string) transcript.Item {
	return transcript.Item{ID: "a" + text, Kind: transcript.KindAssistant, At: at(min), Text: text}
}

func TestPushOutcomeRules(t *testing.T) {
	user := transcript.Item{ID: "u", Kind: transcript.KindUser, At: at(0), Text: "[aiman] feed: PROJ-12 In Progress → Blocked. Details: aiman feed show 912, 913."}
	cases := []struct {
		name     string
		source   string
		items    []transcript.Item
		idle     time.Time
		now      time.Time
		outcome  string
		evidence string
	}{
		{"pane only", transcript.SourcePane, nil, time.Time{}, at(1), feedpush.OutcomeUnknown, "pane"},
		{"bash opens a pushed id", transcript.SourceTranscript, []transcript.Item{user, tool(1, "Bash", `{"command":"aiman feed show 912"}`)}, time.Time{}, at(2), feedpush.OutcomeOpened, "Bash"},
		{"feed event names a pushed id", transcript.SourceTranscript, []transcript.Item{tool(1, "Bash", `aiman feed event 913 --json`)}, time.Time{}, at(2), feedpush.OutcomeOpened, "Bash"},
		{"pi summary", transcript.SourceTranscript, []transcript.Item{{ID: "p", Kind: transcript.KindToolCall, At: at(1), ToolCall: &transcript.ToolCall{Name: "bash", Summary: "aiman feed show 912,913"}}}, time.Time{}, at(2), feedpush.OutcomeOpened, "bash"},
		{"codex process", transcript.SourceTranscript, []transcript.Item{{ID: "c", Kind: transcript.KindProcess, At: at(1), Process: &transcript.Process{ID: "c", Command: "aiman feed show 913"}}}, time.Time{}, at(2), feedpush.OutcomeOpened, "process"},
		{"another id is not opened", transcript.SourceTranscript, []transcript.Item{tool(1, "Bash", "aiman feed show 9120")}, time.Time{}, at(16), feedpush.OutcomeIgnored, ""},
		{"the typed note itself never counts", transcript.SourceTranscript, []transcript.Item{user}, time.Time{}, at(16), feedpush.OutcomeIgnored, ""},
		{"referenced by id", transcript.SourceTranscript, []transcript.Item{say(2, "Event 912 says the ticket moved.")}, at(3), at(3), feedpush.OutcomeReferenced, "912"},
		{"referenced by new value", transcript.SourceTranscript, []transcript.Item{say(2, "The ticket is blocked now, so I stop.")}, at(3), at(4), feedpush.OutcomeReferenced, "Blocked"},
		{"the standing key is not a reference", transcript.SourceTranscript, []transcript.Item{say(2, "Working on PROJ-12 as before.")}, at(3), at(4), feedpush.OutcomeIgnored, ""},
		{"undecided while the window is open", transcript.SourceTranscript, []transcript.Item{say(2, "912")}, time.Time{}, at(5), "", ""},
		{"idle ends the window", transcript.SourceTranscript, []transcript.Item{say(5, "Blocked")}, at(3), at(6), feedpush.OutcomeIgnored, ""},
		{"fifteen minutes end the window", transcript.SourceTranscript, []transcript.Item{tool(16, "Bash", "aiman feed show 912")}, time.Time{}, at(17), feedpush.OutcomeIgnored, ""},
		{"items before delivery never count", transcript.SourceTranscript, []transcript.Item{tool(-2, "Bash", "aiman feed show 912")}, time.Time{}, at(16), feedpush.OutcomeIgnored, ""},
		{"opened wins over referenced", transcript.SourceTranscript, []transcript.Item{say(1, "912 again"), tool(2, "Bash", "aiman feed show 912")}, at(3), at(4), feedpush.OutcomeOpened, "Bash"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := feedpush.Classify(feedpush.OutcomeInput{Note: ocNote(), Source: c.source, Items: c.items, IdleAt: c.idle, Now: c.now})
			if got.Outcome != c.outcome || got.Evidence != c.evidence {
				t.Fatalf("Classify = %+v, want %q/%q", got, c.outcome, c.evidence)
			}
		})
	}
	if feedpush.OutcomeWindow != 15*time.Minute {
		t.Errorf("OutcomeWindow = %v", feedpush.OutcomeWindow)
	}
}

// Evidence is never transcript text.
func TestPushOutcomeEvidenceIsNeverTranscriptText(t *testing.T) {
	items := []transcript.Item{say(1, "SECRET words: Blocked by legal"), tool(2, "Bash", "SECRET=1 aiman feed show 913")}
	for _, now := range []time.Time{at(3), at(20)} {
		got := feedpush.Classify(feedpush.OutcomeInput{Note: ocNote(), Source: transcript.SourceTranscript, Items: items, Now: now})
		if strings.Contains(got.Evidence, "SECRET") || strings.Contains(got.Evidence, "legal") {
			t.Errorf("evidence %q holds transcript text", got.Evidence)
		}
	}
}

func TestIntelReadItems(t *testing.T) {
	wd := "/w/s1"
	items := []transcript.Item{
		tool(1, "Read", `{"file_path":"/w/s1/.aiman_intel.md"}`),
		tool(2, "Bash", "cat .aiman_intel.md | head"),
		{ID: "p", Kind: transcript.KindProcess, At: at(3), Process: &transcript.Process{ID: "p", Command: "sed -n 1,20p .aiman_intel.md"}},
		tool(4, "Read", `{"file_path":"/w/other/.aiman_intel.md"}`),
		tool(5, "Bash", "cat docs/.aiman_intel.md"),
		{ID: "u", Kind: transcript.KindUser, At: at(6), Text: "read .aiman_intel.md"},
		say(7, "I read .aiman_intel.md"),
	}
	got := feedpush.IntelReads(items, wd)
	var tools []string
	for _, r := range got {
		tools = append(tools, r.Tool)
	}
	if !slices.Equal(tools, []string{"Read", "Bash", "process"}) {
		t.Fatalf("reads = %+v, want the Read, the cat and the process only", got)
	}
	if !got[0].At.Equal(at(1)) {
		t.Errorf("first read at %v", got[0].At)
	}
}
