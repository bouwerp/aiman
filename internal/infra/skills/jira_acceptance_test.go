package skills

// Acceptance tests for the jira-cli design (piece J3). Do not edit.

import (
	"context"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

// TestJiraFirstLine is the task file guardrail for Jira, shaped like
// SlackFirstLine: one list item that routes Jira through aiman jira.
func TestJiraFirstLine(t *testing.T) {
	if !strings.HasPrefix(JiraFirstLine, "- **Jira.**") || !strings.HasSuffix(JiraFirstLine, "\n") || strings.Count(JiraFirstLine, "\n") != 1 {
		t.Fatalf("JiraFirstLine = %q", JiraFirstLine)
	}
	for _, want := range []string{"`aiman jira`", "the aiman skill's Jira section", "Do not use any other Jira integration", "acli", "tell the operator"} {
		if !strings.Contains(JiraFirstLine, want) {
			t.Errorf("JiraFirstLine missing %q", want)
		}
	}
}

// TestJiraTaskFileGuardrail writes the line into the task file's Guardrails,
// after the Slack line.
func TestJiraTaskFileGuardrail(t *testing.T) {
	remote := newMockRemote()
	issue := &domain.Issue{Key: "PROJ-9", Summary: "s", Status: domain.IssueStatusTodo}
	if err := writeTaskFile(context.Background(), remote, "/work/repo", issue, nil, domain.QualityKit{}); err != nil {
		t.Fatal(err)
	}
	content := string(remote.writtenFiles["/work/repo/.aiman_task.md"])
	_, guard, ok := strings.Cut(content, "## Guardrails\n")
	if !ok {
		t.Fatalf("no Guardrails section:\n%s", content)
	}
	if end := strings.Index(guard, "\n## "); end >= 0 {
		guard = guard[:end]
	}
	j := strings.Index(guard, JiraFirstLine)
	s := strings.Index(guard, SlackFirstLine)
	if j < 0 {
		t.Fatalf("Guardrails lack JiraFirstLine:\n%s", guard)
	}
	if s < 0 || j < s {
		t.Fatalf("JiraFirstLine should follow SlackFirstLine:\n%s", guard)
	}
}
