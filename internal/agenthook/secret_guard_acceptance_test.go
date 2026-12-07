package agenthook

// Acceptance tests for docs/specs/SHARE.md piece S (guard hook). Do not edit.

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSecretGuardInstalledForClaude(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := EnsureOnHost(home); err != nil {
			t.Fatal(err)
		}
	}
	groups, _ := readClaudeHooks(t, home)["PreToolUse"].([]any)
	n := 0
	for _, g := range groups {
		if commandHasMarker(g, SecretGuardMarker) {
			n++
			if g.(map[string]any)["matcher"] != "Bash" {
				t.Fatalf("matcher %v", g.(map[string]any)["matcher"])
			}
		}
	}
	if n != 1 {
		t.Fatalf("secret guard groups = %d", n)
	}
}

func TestSecretGuardScript(t *testing.T) {
	home := t.TempDir()
	if _, err := EnsureOnHost(home); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(home, ".aiman", "hooks", SecretGuardMarker)
	run := func(input string, env ...string) (int, string) {
		cmd := exec.Command("sh", script)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...)
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(out)
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0, string(out)
	}
	cat := `{"tool_name":"Bash","tool_input":{"command":"cat ~/.aiman/secrets/abc/GH_TOKEN"}}`
	if code, out := run(cat, "AIMAN_ENV=1"); code != 2 || !strings.Contains(out, "aiman secret run") {
		t.Fatalf("cat in session: %d %q", code, out)
	}
	if code, _ := run(cat); code != 0 {
		t.Fatalf("outside a session: %d", code)
	}
	ok := `{"tool_name":"Bash","tool_input":{"command":"aiman secret run GH_TOKEN -- gh api user"}}`
	if code, out := run(ok, "AIMAN_ENV=1"); code != 0 {
		t.Fatalf("secret run: %d %q", code, out)
	}
}
