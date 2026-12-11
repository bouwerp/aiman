package remotesvc

// Acceptance tests for the jira-cli design (piece J3). Do not edit.

import (
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

func TestJiraProbeScriptReportsAuth(t *testing.T) {
	s := ProbeScript(KindServe)
	at := strings.Index(s, "JIRA_AUTH=")
	logsAt := strings.Index(s, "---LOGS---")
	if at < 0 || at > logsAt {
		t.Fatalf("serve probe must print JIRA_AUTH= before ---LOGS---:\n%s", s)
	}
	if !strings.Contains(s, "jira auth state") {
		t.Fatalf("serve probe does not run aiman jira auth state:\n%s", s)
	}
	if strings.Contains(ProbeScript(KindTrigger), "JIRA_AUTH=") {
		t.Fatal("trigger probe should not report JIRA_AUTH")
	}
}

func TestJiraProbeParse(t *testing.T) {
	cases := []struct {
		line   string
		want   string
		onHost bool
	}{
		{"JIRA_AUTH=ok", "ok", true},
		{"JIRA_AUTH=classic", "classic", true},
		{"JIRA_AUTH=missing", "missing", false},
		{"JIRA_AUTH=invalid", "invalid", false},
		{"JIRA_AUTH=", "", false},
		{"JIRA_AUTH=garbage", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		out := "DRIVER=systemd\nACTIVE=active\n" + c.line + "\n---LOGS---\n"
		d := ParseProbe(KindServe, "h", out)
		if d.JiraAuth != c.want {
			t.Errorf("%q: JiraAuth = %q, want %q", c.line, d.JiraAuth, c.want)
		}
		if d.JiraAuthOnHost() != c.onHost {
			t.Errorf("%q: JiraAuthOnHost = %v, want %v", c.line, d.JiraAuthOnHost(), c.onHost)
		}
	}
	d := ParseProbe(KindServe, "h", "DRIVER=systemd\nACTIVE=active\nJIRA_AUTH=missing\n---LOGS---\nJIRA_AUTH=ok\n")
	if d.JiraAuth != "missing" {
		t.Fatalf("a log line changed JiraAuth to %q", d.JiraAuth)
	}
	if (domain.Daemon{}).JiraAuthOnHost() {
		t.Fatal("a daemon with no probe reports a Jira auth file")
	}
}
