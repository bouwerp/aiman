package agenthook_test

// Acceptance tests for the jira-cli design (piece J3). Do not edit.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/agenthook"
)

const jiraGuardMCPMatcher = `mcp__.*([Aa]tlassian|[Jj]ira).*`

// jiraGuardGroups returns the Claude PreToolUse groups that run jira-guard.sh.
func jiraGuardGroups(t *testing.T, home string) []map[string]any {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var root struct {
		Hooks map[string][]map[string]any `json:"hooks"`
	}
	if err := json.Unmarshal(body, &root); err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	for _, g := range root.Hooks["PreToolUse"] {
		raw, _ := json.Marshal(g)
		if strings.Contains(string(raw), agenthook.JiraGuardMarker) {
			out = append(out, g)
		}
	}
	return out
}

func checkJiraGuardGroups(t *testing.T, home string) {
	t.Helper()
	groups := jiraGuardGroups(t, home)
	if len(groups) != 2 {
		t.Fatalf("jira guard groups = %d, want 2: %v", len(groups), groups)
	}
	matchers := map[string]bool{}
	script := filepath.Join(home, ".aiman", "hooks", "jira-guard.sh")
	for _, g := range groups {
		m, _ := g["matcher"].(string)
		matchers[m] = true
		raw, _ := json.Marshal(g)
		if !strings.Contains(string(raw), script) {
			t.Errorf("group %s does not run %s", raw, script)
		}
	}
	if !matchers[jiraGuardMCPMatcher] || !matchers["Bash"] {
		t.Fatalf("matchers = %v, want %q and Bash", matchers, jiraGuardMCPMatcher)
	}
}

func TestJiraGuardConstants(t *testing.T) {
	if agenthook.JiraGuardMarker != "jira-guard.sh" {
		t.Fatalf("JiraGuardMarker = %q", agenthook.JiraGuardMarker)
	}
	if agenthook.JiraGuardMCPMatcher != jiraGuardMCPMatcher {
		t.Fatalf("JiraGuardMCPMatcher = %q", agenthook.JiraGuardMCPMatcher)
	}
}

func TestJiraGuardInstalledForClaude(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := agenthook.EnsureOnHostWith(home, agenthook.Options{}); err != nil {
			t.Fatal(err)
		}
	}
	checkJiraGuardGroups(t, home)
	if _, err := os.Stat(filepath.Join(home, ".aiman", "hooks", "jira-guard.sh")); err != nil {
		t.Fatalf("script not written: %v", err)
	}
	body, _ := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	for _, marker := range []string{"slack-guard.sh", "google-guard.sh", "artifact-guard.sh", "secret-guard.sh"} {
		if !strings.Contains(string(body), marker) {
			t.Errorf("settings lost %s", marker)
		}
	}
}

// TestJiraGuardInstallRepairsOldGroup rewrites a marked group with an old
// matcher instead of adding a third one, and keeps the user's own groups.
func TestJiraGuardInstallRepairsOldGroup(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(home, ".aiman", "hooks", "jira-guard.sh")
	seed := map[string]any{"hooks": map[string]any{"PreToolUse": []any{
		map[string]any{"matcher": "mcp__.*[Jj]ira.*", "hooks": []any{map[string]any{"type": "command", "command": script}}},
		map[string]any{"matcher": "Write", "hooks": []any{map[string]any{"type": "command", "command": "/usr/local/bin/my-own-hook"}}},
	}}}
	raw, _ := json.Marshal(seed)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := agenthook.EnsureOnHost(home); err != nil {
			t.Fatal(err)
		}
	}
	checkJiraGuardGroups(t, home)
	body, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	if !strings.Contains(string(body), "/usr/local/bin/my-own-hook") {
		t.Fatalf("user group lost: %s", body)
	}
}

func TestJiraGuardMatcher(t *testing.T) {
	re := regexp.MustCompile("^(?:" + jiraGuardMCPMatcher + ")$")
	for _, tool := range []string{
		"mcp__plugin_atlassian_atlassian__getJiraIssue",
		"mcp__plugin_atlassian_atlassian__search",
		"mcp__plugin_atlassian_atlassian__getConfluencePage",
		"mcp__claude_ai_Atlassian__createJiraIssue",
		"mcp__claude_ai_Atlassian_MCP__authenticate",
		"mcp__jira__jira_get_issue",
	} {
		if !re.MatchString(tool) {
			t.Errorf("matcher misses %s", tool)
		}
	}
	for _, tool := range []string{"Bash", "mcp__plugin_slack_slack__slack_send_message", "mcp__claude_ai_Gmail__send_message"} {
		if re.MatchString(tool) {
			t.Errorf("matcher catches %s", tool)
		}
	}
}

func runJiraGuard(t *testing.T, script string, payload []byte, env ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command("bash", script)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
	cmd.Stdin = strings.NewReader(string(payload))
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), stdout.String(), stderr.String()
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0, stdout.String(), stderr.String()
}

func jiraMCPPayload(tool string, input map[string]any) []byte {
	if input == nil {
		input = map[string]any{}
	}
	raw, _ := json.Marshal(map[string]any{
		"session_id":      "s-1",
		"hook_event_name": "PreToolUse",
		"tool_name":       tool,
		"tool_input":      input,
	})
	return raw
}

func jiraBashPayload(command string, indent bool) []byte {
	v := map[string]any{
		"session_id":      "s-1",
		"hook_event_name": "PreToolUse",
		"tool_name":       "Bash",
		"tool_input":      map[string]any{"command": command, "description": "run it"},
	}
	if indent {
		raw, _ := json.MarshalIndent(v, "", "  ")
		return raw
	}
	raw, _ := json.Marshal(v)
	return raw
}

func checkJiraRefusal(t *testing.T, name string, code int, stdout, stderr string) {
	t.Helper()
	if code != 2 {
		t.Errorf("%s: exit %d, want 2 (stderr %q)", name, code, stderr)
		return
	}
	if stdout != "" {
		t.Errorf("%s: stdout %q, want empty", name, stdout)
	}
	for _, want := range []string{"use aiman jira", "the aiman skill's Jira section", "tell the operator"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("%s: stderr %q lacks %q", name, stderr, want)
		}
	}
}

func TestJiraGuardScriptMCP(t *testing.T) {
	home := t.TempDir()
	if _, err := agenthook.EnsureOnHost(home); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(home, ".aiman", "hooks", "jira-guard.sh")

	refused := []string{
		"mcp__plugin_atlassian_atlassian__getJiraIssue",
		"mcp__plugin_atlassian_atlassian__search",
		"mcp__plugin_atlassian_atlassian__fetch",
		"mcp__plugin_atlassian_atlassian__getAccessibleAtlassianResources",
		"mcp__plugin_atlassian_atlassian__atlassianUserInfo",
		"mcp__plugin_atlassian_atlassian__searchJiraIssuesUsingJql",
		"mcp__claude_ai_Atlassian__createJiraIssue",
		"mcp__claude_ai_Atlassian_MCP__authenticate",
		"mcp__jira__jira_get_issue",
	}
	for _, tool := range refused {
		code, out, errOut := runJiraGuard(t, script, jiraMCPPayload(tool, nil), "AIMAN_ENV=1")
		checkJiraRefusal(t, tool, code, out, errOut)
		if code, out, errOut := runJiraGuard(t, script, jiraMCPPayload(tool, nil)); code != 0 || out != "" || errOut != "" {
			t.Errorf("%s outside a session: exit %d %q %q", tool, code, out, errOut)
		}
	}

	// The decision is on tool_name: a Jira tool whose input mentions
	// confluence or cql is still refused.
	code, out, errOut := runJiraGuard(t, script, jiraMCPPayload("mcp__plugin_atlassian_atlassian__searchJiraIssuesUsingJql",
		map[string]any{"jql": `text ~ "confluence cql"`, "cloudId": "Confluence-Cql"}), "AIMAN_ENV=1")
	checkJiraRefusal(t, "jira tool with confluence input", code, out, errOut)

	allowed := []string{
		"mcp__plugin_atlassian_atlassian__searchConfluenceUsingCql",
		"mcp__plugin_atlassian_atlassian__getConfluencePage",
		"mcp__claude_ai_Atlassian__createConfluencePage",
	}
	for _, tool := range allowed {
		if code, out, errOut := runJiraGuard(t, script, jiraMCPPayload(tool, map[string]any{"cql": "type = page"}), "AIMAN_ENV=1"); code != 0 || out != "" || errOut != "" {
			t.Errorf("%s in a session: exit %d %q %q, want 0 and no output", tool, code, out, errOut)
		}
	}
}

func TestJiraGuardScriptBash(t *testing.T) {
	home := t.TempDir()
	if _, err := agenthook.EnsureOnHost(home); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(home, ".aiman", "hooks", "jira-guard.sh")

	refused := []string{
		"acli jira workitem view PROJ-1",
		"acli  jira workitem search --jql 'project = PROJ'",
		"cd /tmp && acli jira workitem comment create --key PROJ-1 --body hi",
		"/usr/local/bin/acli jira auth status",
		"true; acli jira project list",
	}
	for _, c := range refused {
		for _, indent := range []bool{false, true} {
			code, out, errOut := runJiraGuard(t, script, jiraBashPayload(c, indent), "AIMAN_ENV=1")
			checkJiraRefusal(t, c, code, out, errOut)
		}
		if code, out, errOut := runJiraGuard(t, script, jiraBashPayload(c, false)); code != 0 || out != "" || errOut != "" {
			t.Errorf("%q outside a session: exit %d %q %q", c, code, out, errOut)
		}
	}

	allowed := []string{
		"aiman jira issue PROJ-1",
		"aiman jira search 'project = PROJ'",
		"acli confluence page view --id 1",
		"go test ./internal/infra/jira",
		"myacli jira x",
		"git log --grep jira",
	}
	for _, c := range allowed {
		if code, out, errOut := runJiraGuard(t, script, jiraBashPayload(c, false), "AIMAN_ENV=1"); code != 0 || out != "" || errOut != "" {
			t.Errorf("%q in a session: exit %d %q %q, want 0 and no output", c, code, out, errOut)
		}
	}
}

// TestJiraGuardSecretGuardPath refuses a Bash command that names the Jira auth
// file inside a session and points at aiman jira.
func TestJiraGuardSecretGuardPath(t *testing.T) {
	home := t.TempDir()
	if _, err := agenthook.EnsureOnHost(home); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(home, ".aiman", "hooks", agenthook.SecretGuardMarker)
	for _, c := range []string{
		"cat ~/.aiman/jira-auth.json",
		"jq -r .token $HOME/.aiman/jira-auth.json",
		"base64 /home/code/.aiman/jira-auth.json",
	} {
		code, _, errOut := runJiraGuard(t, script, jiraBashPayload(c, false), "AIMAN_ENV=1")
		if code != 2 || !strings.Contains(errOut, "aiman jira") {
			t.Errorf("%q in a session: exit %d %q, want 2 naming aiman jira", c, code, errOut)
		}
		if code, _, _ := runJiraGuard(t, script, jiraBashPayload(c, false)); code != 0 {
			t.Errorf("%q outside a session: exit %d", c, code)
		}
	}
	if code, _, errOut := runJiraGuard(t, script, jiraBashPayload("aiman jira auth status", false), "AIMAN_ENV=1"); code != 0 {
		t.Errorf("aiman jira auth status: exit %d %q", code, errOut)
	}
}
