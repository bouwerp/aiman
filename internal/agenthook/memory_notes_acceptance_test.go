// Acceptance tests for memory-notes piece P3. Do not edit.
//
// Contract: docs/specs/memory-notes.md sections 15.1-15.3 and 22.5.
//
// Run: go test ./internal/agenthook -run 'TestMemoryHook|TestMemoryGuardContextOnly|TestPluginSaveReminder'

package agenthook

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func mnReadHooks(t *testing.T, path string) map[string]any {
	t.Helper()
	body, err := os.ReadFile(path) //nolint:gosec // G304: test temp dir
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	hooks, _ := root["hooks"].(map[string]any)
	return hooks
}

func mnGroupsWith(hooks map[string]any, event, marker string) []map[string]any {
	arr, _ := hooks[event].([]any)
	var out []map[string]any
	for _, g := range arr {
		if commandHasMarker(g, marker) {
			out = append(out, g.(map[string]any))
		}
	}
	return out
}

func mnInstall(t *testing.T, home string, memory bool) {
	t.Helper()
	for _, d := range []string{".claude", ".codex", ".qwen", ".grok"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := EnsureOnHostWith(home, Options{MemoryHooks: memory}); err != nil {
		t.Fatal(err)
	}
}

func TestMemoryHookSessionStartOnly(t *testing.T) {
	home := t.TempDir()
	script := filepath.Join(home, ".aiman", "hooks", MemoryHookMarker)
	cmd := func(c string) map[string]any { return map[string]any{"type": "command", "command": c} }
	// An older install left retain groups behind; the user has a Stop hook.
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	old := map[string]any{"hooks": map[string]any{
		"Stop":       []any{map[string]any{"hooks": []any{cmd(script + " claude Stop")}}, map[string]any{"hooks": []any{cmd("/usr/local/bin/notify.sh")}}},
		"PreCompact": []any{map[string]any{"hooks": []any{cmd(script + " claude PreCompact")}}},
		"SessionEnd": []any{map[string]any{"hooks": []any{cmd(script + " claude SessionEnd")}}},
	}}
	body, _ := json.Marshal(old)
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	mnInstall(t, home, true)
	mnInstall(t, home, true)

	files := map[string]string{
		"claude": ".claude/settings.json",
		"codex":  ".codex/hooks.json",
		"qwen":   ".qwen/settings.json",
		"grok":   ".grok/hooks/aiman.json",
	}
	for vendor, rel := range files {
		hooks := mnReadHooks(t, filepath.Join(home, rel))
		start := mnGroupsWith(hooks, "SessionStart", MemoryHookMarker)
		if len(start) != 1 {
			t.Errorf("%s: %d SessionStart memory groups, want 1", vendor, len(start))
		} else if b, _ := json.Marshal(start[0]); !strings.Contains(string(b), script+" "+vendor+" SessionStart") {
			t.Errorf("%s: SessionStart group %s", vendor, b)
		}
		for _, ev := range []string{"Stop", "PreCompact", "SessionEnd"} {
			if n := len(mnGroupsWith(hooks, ev, MemoryHookMarker)); n != 0 {
				t.Errorf("%s: %d %s memory groups, want 0", vendor, n, ev)
			}
		}
	}
	stop, _ := mnReadHooks(t, filepath.Join(home, ".claude", "settings.json"))["Stop"].([]any)
	if b, _ := json.Marshal(stop); !strings.Contains(string(b), "/usr/local/bin/notify.sh") {
		t.Errorf("user Stop hook lost: %s", b)
	}
	if _, err := os.Stat(script); err != nil {
		t.Errorf("hook script: %v", err)
	}

	// Off removes the SessionStart groups and the script.
	mnInstall(t, home, false)
	if n := len(mnGroupsWith(mnReadHooks(t, filepath.Join(home, ".claude", "settings.json")), "SessionStart", MemoryHookMarker)); n != 0 {
		t.Errorf("off: %d SessionStart groups left", n)
	}
	if _, err := os.Stat(script); !os.IsNotExist(err) {
		t.Errorf("off: script still there (%v)", err)
	}
}

func TestMemoryGuardContextOnly(t *testing.T) {
	home := t.TempDir()
	script := filepath.Join(home, ".aiman", "hooks", MemoryGuardMarker)
	cmd := func(c string) map[string]any { return map[string]any{"type": "command", "command": c} }
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	stale := map[string]any{"hooks": map[string]any{"PreToolUse": []any{
		map[string]any{"matcher": "mcp__.*[Hh]indsight.*", "hooks": []any{cmd(script)}},
		map[string]any{"matcher": "Bash", "hooks": []any{cmd(script)}},
		map[string]any{"matcher": "Edit", "hooks": []any{cmd("/usr/local/bin/my-edit-check")}},
	}}}
	body, _ := json.Marshal(stale)
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := EnsureOnHost(home); err != nil {
			t.Fatal(err)
		}
	}
	groups := mnGroupsWith(readClaudeHooks(t, home), "PreToolUse", MemoryGuardMarker)
	if len(groups) != 1 || groups[0]["matcher"] != "Bash|Write|Edit" {
		t.Fatalf("memory guard groups = %v, want one with matcher Bash|Write|Edit", groups)
	}
	if hooks, _ := groups[0]["hooks"].([]any); len(hooks) != 1 {
		t.Errorf("guard group holds %d commands", len(hooks))
	}
	all, _ := readClaudeHooks(t, home)["PreToolUse"].([]any)
	if b, _ := json.Marshal(all); !strings.Contains(string(b), "/usr/local/bin/my-edit-check") {
		t.Error("user Edit group lost")
	}

	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not on PATH")
	}
	run := func(env []string, payload map[string]any) (int, string) {
		b, _ := json.Marshal(payload)
		c := exec.Command("bash", script) //nolint:gosec // G204: test script
		c.Env = append(os.Environ(), env...)
		c.Stdin = strings.NewReader(string(b))
		out, err := c.CombinedOutput()
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode(), string(out)
		}
		if err != nil {
			t.Fatal(err)
		}
		return 0, string(out)
	}
	in := []string{"AIMAN_ENV=1", "AIMAN_ID=s1"}
	outside := []string{"AIMAN_ENV=", "AIMAN_ID="}
	bash := func(c string) map[string]any {
		return map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": c}}
	}
	cases := []struct {
		name    string
		env     []string
		payload map[string]any
		code    int
	}{
		{"bash cat note", in, bash("cat ~/.aiman/context/repos/owner__app/x.md"), 2},
		{"bash sed note", in, bash("sed -i s/a/b/ $HOME/.aiman/context/host/host/y.md"), 2},
		{"write note", in, map[string]any{"tool_name": "Write", "tool_input": map[string]any{"file_path": "/home/u/.aiman/context/repos/a__b/n.md", "content": "x"}}, 2},
		{"edit note", in, map[string]any{"tool_name": "Edit", "tool_input": map[string]any{"file_path": "/home/u/.aiman/context/host/host/n.md", "old_string": "a", "new_string": "b"}}, 2},
		{"bash aiman context", in, bash("aiman context put --type fact --title T body"), 0},
		{"write other file", in, map[string]any{"tool_name": "Write", "tool_input": map[string]any{"file_path": "/w/app/main.go", "content": "x"}}, 0},
		{"hindsight tool", in, map[string]any{"tool_name": "mcp__hindsight__recall", "tool_input": map[string]any{}}, 0},
		{"outside a session", outside, bash("cat ~/.aiman/context/host/host/y.md"), 0},
	}
	for _, c := range cases {
		code, out := run(c.env, c.payload)
		if code != c.code {
			t.Errorf("%s: exit %d, want %d (%s)", c.name, code, c.code, out)
		}
		if c.code == 2 && !strings.Contains(out, "aiman context put") {
			t.Errorf("%s: message %q does not name aiman context put", c.name, out)
		}
	}
}

func TestPluginSaveReminder(t *testing.T) {
	if MemorySaveReminderTurns != 20 {
		t.Errorf("MemorySaveReminderTurns = %d, want 20", MemorySaveReminderTurns)
	}
	const want = "[aiman] notes: if you learned a durable lesson in this session, save it with aiman context put --type feedback|procedure|project|reference|user --title ... --path ..."
	if MemorySaveReminder != want {
		t.Errorf("MemorySaveReminder = %q", MemorySaveReminder)
	}
	quoted, _ := json.Marshal(MemorySaveReminder)
	for name, src := range map[string]string{"pi": piExtension, "opencode": OpenCodePluginSource} {
		if !strings.Contains(src, string(quoted)) && !strings.Contains(src, MemorySaveReminder) {
			t.Errorf("%s source does not hold the reminder text", name)
		}
		if !strings.Contains(src, "aiman context put") {
			t.Errorf("%s source does not look for aiman context put", name)
		}
		if !regexp.MustCompile(`\b20\b`).MatchString(src) {
			t.Errorf("%s source has no 20-turn threshold", name)
		}
		for _, ev := range []string{`"Stop"`, `"SessionEnd"`, `"PreCompact"`} {
			if strings.Contains(src, `memoryHook(`+ev+`)`) {
				t.Errorf("%s source still runs memory hook %s", name, ev)
			}
		}
		if !strings.Contains(src, `"SessionStart"`) {
			t.Errorf("%s source no longer runs the SessionStart pack", name)
		}
		if strings.Contains(src, "execSync") || strings.Contains(src, "spawnSync") {
			t.Errorf("%s source blocks the event thread", name)
		}
	}
	if !regexp.MustCompile(`deliverAs:\s*"nextTurn"`).MatchString(piExtension) {
		t.Error(`pi reminder is not delivered with deliverAs "nextTurn"`)
	}
	if !strings.Contains(piExtension, `"aiman-notes"`) || strings.Contains(piExtension, `"aiman-`+`memory"`) {
		t.Error(`pi extension does not send the pack as customType "aiman-notes"`)
	}
	if !regexp.MustCompile(`delivery:\s*"queue"`).MatchString(OpenCodePluginSource) {
		t.Error(`opencode reminder is not delivered with delivery "queue"`)
	}
}
