package usecase

// Acceptance tests for the jira-cli design (piece J3). Do not edit.

import (
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

func TestJiraRuntimeEnvIssue(t *testing.T) {
	env := SessionRuntimeEnv(&domain.Session{ID: "abc", IssueKey: " PROJ-12 "})
	if env["AIMAN_ISSUE"] != "PROJ-12" {
		t.Fatalf("AIMAN_ISSUE = %q, want PROJ-12", env["AIMAN_ISSUE"])
	}
	if env["AIMAN_ID"] != "abc" {
		t.Fatalf("AIMAN_ID = %q", env["AIMAN_ID"])
	}
	for _, key := range []string{"", "   "} {
		env := SessionRuntimeEnv(&domain.Session{ID: "abc", IssueKey: key})
		if v, ok := env["AIMAN_ISSUE"]; ok {
			t.Fatalf("issue key %q: AIMAN_ISSUE set to %q, want unset", key, v)
		}
	}
}
