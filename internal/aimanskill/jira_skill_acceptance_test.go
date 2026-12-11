package aimanskill

// Acceptance tests for the jira-cli design (piece J3). Do not edit.

import (
	"strings"
	"testing"
)

// TestJiraSkillDescription names aiman jira in the description an agent sees
// first and rules out every other Jira integration.
func TestJiraSkillDescription(t *testing.T) {
	head, _, _ := strings.Cut(Text, "\n---\n")
	if !strings.Contains(head, "only through aiman jira, never another Jira integration") {
		t.Fatalf("description does not route Jira through aiman jira:\n%s", head)
	}
}

// TestJiraSkillSection gives the skill a Jira section that rules out other
// integrations, sends a failure to the operator and names the commands.
func TestJiraSkillSection(t *testing.T) {
	s := section(t, "## Jira")
	for _, want := range []string{
		"Do not use any other Jira integration",
		"even when your tools list one",
		"acli",
		"stop and tell the operator",
		"jira_writes_off",
		"$AIMAN_ISSUE",
		"aiman jira issue",
		"aiman jira search",
		"aiman jira comment",
		"aiman jira transition",
		"aiman jira auth",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("Jira section missing %q", want)
		}
	}
	if strings.Contains(strings.ToLower(s), "fall back to your own jira") {
		t.Error("Jira section allows a fallback to another integration")
	}
	for _, line := range strings.Split(s, "\n") {
		l := strings.ToLower(line)
		if strings.Contains(l, "jira-auth.json") && !strings.Contains(l, "do not") && !strings.Contains(l, "never") {
			t.Errorf("Jira section points at the auth file without forbidding it: %q", line)
		}
	}
}
