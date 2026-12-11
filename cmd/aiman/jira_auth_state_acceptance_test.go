//go:build !windows

package main

// Acceptance tests for the jira-cli design (piece J3). Do not edit.

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/jira"
)

// TestProbeJiraAuthState is what the serve probe runs: one word on stdout,
// exit 0, no network.
func TestProbeJiraAuthState(t *testing.T) {
	home := jiraAccHome(t, "")
	run := func() string {
		t.Helper()
		out, errOut, err := jiraAccRun(t, "", "auth", "state")
		if err != nil {
			t.Fatalf("auth state: %v (stderr %q)", err, errOut)
		}
		jiraAccNoToken(t, "stdout", out)
		jiraAccNoToken(t, "stderr", errOut)
		return out
	}
	if got := run(); got != "missing\n" {
		t.Fatalf("no file: %q, want missing", got)
	}
	if err := jira.StoreAuth(jiraAccAuthPath(home), jira.Auth{Kind: jira.KindScoped, Site: "https://example.atlassian.net", CloudID: "c", Email: "e@example.com", Token: jiraAccToken}); err != nil {
		t.Fatal(err)
	}
	if got := run(); got != "ok\n" {
		t.Fatalf("scoped file: %q, want ok", got)
	}
	if err := os.WriteFile(jiraAccAuthPath(home), []byte(`{"kind":"classic","token":"`+jiraAccToken+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := run(); got != "invalid\n" {
		t.Fatalf("bad file: %q, want invalid", got)
	}

	other := filepath.Join(t.TempDir(), "other.json")
	if err := jira.StoreAuth(other, jira.Auth{Kind: jira.KindClassic, Site: "https://example.atlassian.net", Email: "e@example.com", Token: jiraAccToken}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIMAN_JIRA_AUTH_FILE", other)
	if got := run(); got != "classic\n" {
		t.Fatalf("AIMAN_JIRA_AUTH_FILE: %q, want classic", got)
	}
}
