//go:build acceptance_p4a

// Acceptance tests for intel-feed P4a (docs/specs/intel-feed.md §7.5). Do not edit: the piece's child must make them pass.

package agenthook_test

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

const googleGuardScript = `#!/bin/sh
[ "${AIMAN_ENV:-}" = 1 ] || exit 0
echo "In an Aiman session, use aiman google for Google (the aiman skill's Google section), for example aiman google meet list, aiman google calendar list, aiman google drive read, aiman google gmail search. Do not use a Google MCP tool. If aiman google cannot do this, tell the operator the command you ran and its error." >&2
exit 2
`

const googleGuardMatcher = `mcp__.*([Gg]oogle|[Gg]mail).*`

func googlePreToolUse(t *testing.T, home string) []map[string]any {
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
		if strings.Contains(string(raw), "google-guard.sh") {
			out = append(out, g)
		}
	}
	return out
}

func TestGoogleGuardInstalledForClaude(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := agenthook.EnsureOnHostWith(home, agenthook.Options{}); err != nil {
			t.Fatal(err)
		}
	}
	groups := googlePreToolUse(t, home)
	if len(groups) != 1 {
		t.Fatalf("google guard groups after two installs = %d, want 1: %v", len(groups), groups)
	}
	if groups[0]["matcher"] != googleGuardMatcher {
		t.Fatalf("matcher = %v, want %s", groups[0]["matcher"], googleGuardMatcher)
	}
	raw, _ := json.Marshal(groups[0])
	if !strings.Contains(string(raw), filepath.Join(home, ".aiman", "hooks", "google-guard.sh")) {
		t.Fatalf("guard group does not run ~/.aiman/hooks/google-guard.sh: %s", raw)
	}

	re := regexp.MustCompile("^(?:" + googleGuardMatcher + ")$")
	for _, tool := range []string{"mcp__claude_ai_Gmail__send_message", "mcp__claude_ai_Google_Drive__read_file_content", "mcp__google__calendar"} {
		if !re.MatchString(tool) {
			t.Errorf("matcher misses %s", tool)
		}
	}
	for _, tool := range []string{"Bash", "mcp__plugin_slack_slack__slack_send_message"} {
		if re.MatchString(tool) {
			t.Errorf("matcher catches %s", tool)
		}
	}

	// The Slack and artifact guards stay beside it.
	body, _ := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	for _, marker := range []string{"slack-guard.sh", "artifact-guard.sh"} {
		if !strings.Contains(string(body), marker) {
			t.Errorf("settings lost %s", marker)
		}
	}
}

func TestGoogleGuardScript(t *testing.T) {
	home := t.TempDir()
	if _, err := agenthook.EnsureOnHost(home); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".aiman", "hooks", "google-guard.sh")
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != googleGuardScript {
		t.Fatalf("google-guard.sh is not the spec's script:\n%s", got)
	}
	run := func(env ...string) (int, string) {
		cmd := exec.Command("sh", path)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
		cmd.Stdin = strings.NewReader(`{"tool_name":"mcp__claude_ai_Gmail__search_threads"}`)
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(out)
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0, string(out)
	}
	if code, out := run("AIMAN_ENV=1"); code != 2 || !strings.Contains(out, "use aiman google") {
		t.Fatalf("in a session: exit %d %q", code, out)
	}
	if code, out := run(); code != 0 || out != "" {
		t.Fatalf("outside a session: exit %d %q", code, out)
	}
}
