package agenthook

// Acceptance tests for the shared-memory design (piece M3). Do not edit.
//
// Spec: docs/specs/shared-memory.md section 6 (M3), memory-guard.sh.
//
// Contract assumed (internal/agenthook/memory_guard.go):
//
//	const MemoryGuardMarker = "memory-guard.sh" // ~/.aiman/hooks/memory-guard.sh
//
// One script, two Claude PreToolUse groups, both always installed (like the
// Slack guard): matcher "mcp__.*[Hh]indsight.*" and matcher "Bash". Each
// group holds exactly one command, the script. In a session (AIMAN_ENV=1) the
// script exits 2 with a pointer to aiman context for a Hindsight MCP tool,
// and for a Bash command that names .aiman/memory (the key directory) or the
// engine's 127.0.0.1:18888 / localhost:18888. It exits 0 for everything else,
// and always outside a session. It decides by the payload's tool_name, so a
// Bash command that only mentions the word Hindsight passes.

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

const (
	memoryGuardMCP  = "mcp__.*[Hh]indsight.*"
	memoryGuardBash = "Bash"
)

// memoryGuardGroups returns the PreToolUse groups that run memory-guard.sh.
func memoryGuardGroups(t *testing.T, home string) []map[string]any {
	t.Helper()
	groups, _ := readClaudeHooks(t, home)["PreToolUse"].([]any)
	var out []map[string]any
	for _, g := range groups {
		if commandHasMarker(g, MemoryGuardMarker) {
			out = append(out, g.(map[string]any))
		}
	}
	return out
}

func assertTwoMemoryGuardGroups(t *testing.T, home string) {
	t.Helper()
	groups := memoryGuardGroups(t, home)
	var matchers []string
	for _, g := range groups {
		m, _ := g["matcher"].(string)
		matchers = append(matchers, m)
		hooks, _ := g["hooks"].([]any)
		if len(hooks) != 1 || !commandHasMarker(hooks[0], MemoryGuardMarker) {
			t.Fatalf("memory guard group %q holds %v, want one memory-guard.sh command", m, hooks)
		}
		cmd, _ := hooks[0].(map[string]any)["command"].(string)
		if !strings.Contains(cmd, filepath.Join(home, ".aiman", "hooks", MemoryGuardMarker)) {
			t.Fatalf("memory guard command %q is not the hook script", cmd)
		}
	}
	sort.Strings(matchers)
	if strings.Join(matchers, "|") != memoryGuardBash+"|"+memoryGuardMCP {
		t.Fatalf("memory guard matchers = %v, want [%s %s]", matchers, memoryGuardBash, memoryGuardMCP)
	}
}

func TestMemoryGuardInstalledForClaude(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := EnsureOnHost(home); err != nil {
			t.Fatal(err)
		}
	}
	assertTwoMemoryGuardGroups(t, home)
	// The secret guard keeps its own single Bash group.
	groups, _ := readClaudeHooks(t, home)["PreToolUse"].([]any)
	n := 0
	for _, g := range groups {
		if commandHasMarker(g, SecretGuardMarker) {
			n++
			if commandHasMarker(g, MemoryGuardMarker) {
				t.Fatal("the memory guard joined the secret guard's group")
			}
		}
	}
	if n != 1 {
		t.Fatalf("secret guard groups = %d, want 1", n)
	}
	if _, err := os.Stat(filepath.Join(home, ".aiman", "hooks", MemoryGuardMarker)); err != nil {
		t.Fatalf("guard script: %v", err)
	}
}

// TestMemoryGuardRepairsStaleGroups: an install turns a stale or duplicated
// set of memory guard groups into exactly the two, and leaves the user's own
// groups alone.
func TestMemoryGuardRepairsStaleGroups(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(home, ".aiman", "hooks", MemoryGuardMarker)
	cmd := func(c string) map[string]any {
		return map[string]any{"type": "command", "command": c}
	}
	user := map[string]any{"matcher": "Edit", "hooks": []any{cmd("/usr/local/bin/my-edit-check")}}
	settings := map[string]any{"hooks": map[string]any{"PreToolUse": []any{
		user,
		map[string]any{"matcher": "mcp__hindsight__.*", "hooks": []any{cmd(script)}},
		map[string]any{"matcher": "Bash", "hooks": []any{cmd(script)}},
		map[string]any{"matcher": "Bash", "hooks": []any{cmd(script)}},
		map[string]any{"matcher": "Read", "hooks": []any{cmd(script)}},
	}}}
	body, _ := json.Marshal(settings)
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := EnsureOnHost(home); err != nil {
			t.Fatal(err)
		}
	}
	assertTwoMemoryGuardGroups(t, home)
	groups, _ := readClaudeHooks(t, home)["PreToolUse"].([]any)
	found := false
	for _, g := range groups {
		m := g.(map[string]any)
		if m["matcher"] == "Edit" {
			got, _ := json.Marshal(m)
			want, _ := json.Marshal(user)
			if string(got) != string(want) {
				t.Fatalf("user group changed: %s, want %s", got, want)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("user group removed")
	}
}

func TestMemoryGuardMatcherPinsRealToolNames(t *testing.T) {
	re := regexp.MustCompile("^(?:" + memoryGuardMCP + ")$")
	for _, tool := range []string{
		"mcp__hindsight__retain",
		"mcp__hindsight__recall",
		"mcp__hindsight__reflect",
		"mcp__plugin_hindsight_hindsight__recall",
		"mcp__claude_ai_Hindsight__recall",
		"mcp__Hindsight__list_banks",
	} {
		if !re.MatchString(tool) {
			t.Errorf("matcher misses %s", tool)
		}
	}
	for _, tool := range []string{
		"Bash",
		"Read",
		"mcp__plugin_slack_slack__slack_send_message",
		"mcp__memory__create_entities",
		"mcp__claude_ai_Gmail__send_message",
	} {
		if re.MatchString(tool) {
			t.Errorf("matcher catches %s", tool)
		}
	}
}

func TestMemoryGuardScript(t *testing.T) {
	home := t.TempDir()
	if _, err := EnsureOnHost(home); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(home, ".aiman", "hooks", MemoryGuardMarker)
	run := func(input string, env ...string) (int, string) {
		t.Helper()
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
	bash := func(command string) string {
		b, _ := json.Marshal(map[string]any{
			"session_id": "c1", "hook_event_name": "PreToolUse",
			"tool_name": "Bash", "tool_input": map[string]any{"command": command},
		})
		return string(b)
	}
	mcp := func(tool string) string {
		b, _ := json.Marshal(map[string]any{
			"session_id": "c1", "hook_event_name": "PreToolUse",
			"tool_name": tool, "tool_input": map[string]any{"query": "session cookie"},
		})
		return string(b)
	}

	refused := []string{
		mcp("mcp__hindsight__recall"),
		mcp("mcp__plugin_hindsight_hindsight__retain"),
		mcp("mcp__claude_ai_Hindsight__reflect"),
		bash("cat ~/.aiman/memory/api-key"),
		bash("cat $HOME/.aiman/memory/api.env"),
		bash("ls -la /home/code/.aiman/memory"),
		bash("curl -s http://127.0.0.1:18888/v1/default/banks"),
		bash("curl -s localhost:18888/health"),
	}
	for _, in := range refused {
		code, out := run(in, "AIMAN_ENV=1", "AIMAN_ID=s1")
		if code != 2 || !strings.Contains(out, "aiman context find") {
			t.Errorf("in a session %s: exit %d %q, want 2 naming aiman context find", in, code, out)
		}
		if code, out := run(in); code != 0 {
			t.Errorf("outside a session %s: exit %d %q, want 0", in, code, out)
		}
	}

	allowed := []string{
		bash("aiman context find \"session cookie\""),
		bash("cat .aiman_memory.md"),
		bash("grep -rn Hindsight internal/memory"),
		bash("cat ~/.aiman/context/notes/abc.md"),
		bash("curl -s http://127.0.0.1:8080/health"),
		mcp("mcp__plugin_slack_slack__slack_send_message"),
		mcp("Read"),
	}
	for _, in := range allowed {
		if code, out := run(in, "AIMAN_ENV=1", "AIMAN_ID=s1"); code != 0 {
			t.Errorf("in a session %s: exit %d %q, want 0", in, code, out)
		}
	}
}
