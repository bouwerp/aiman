package agenthook

// Acceptance tests for the todo-steer design (piece P2). Do not edit.
//
// Design: .aiman_design_todo_steer.md rev 3 (F9, Decisions 7, 9, 12), spec
// docs/specs/todo-steer.md. Vendors in steerPromptVendors also claim queued
// notes on UserPromptSubmit, so held notes ride along with the operator's
// next prompt.
//
// Contract assumed:
//
//	var steerPromptVendors = []string{SteerVendorClaude} // codex after a live check
//	func SteerHookOutput(vendor, event, text string) ([]byte, error)
//	    // event is the payload's hook_event_name

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSteerPromptVendorsIsClaudeOnly(t *testing.T) {
	if !slices.Equal(steerPromptVendors, []string{SteerVendorClaude}) {
		t.Fatalf("steerPromptVendors = %v, want [claude]", steerPromptVendors)
	}
}

func TestSteerPromptGroupInstalledForClaude(t *testing.T) {
	home := t.TempDir()
	steerHookInstall(t, home, true, ".claude", ".codex", ".grok")
	settings := filepath.Join(home, ".claude", "settings.json")

	prompt := steerGroups(t, settings, "UserPromptSubmit")
	if len(prompt) != 1 {
		t.Fatalf("claude UserPromptSubmit: %d steer groups, want 1", len(prompt))
	}
	cmd := toString(prompt[0])
	if !strings.Contains(cmd, steerHookCommand(home, SteerVendorClaude)) {
		t.Errorf("group %s, want %q", cmd, steerHookCommand(home, SteerVendorClaude))
	}
	if n := len(steerGroups(t, settings, "PostToolUse")); n != 1 {
		t.Errorf("claude PostToolUse: %d steer groups, want 1 beside the prompt group", n)
	}

	steerHookInstall(t, home, true)
	if n := len(steerGroups(t, settings, "UserPromptSubmit")); n != 1 {
		t.Errorf("after a second install: %d prompt groups, want 1", n)
	}
}

func TestSteerPromptGroupNotForCodexOrGrok(t *testing.T) {
	home := t.TempDir()
	steerHookInstall(t, home, true, ".claude", ".codex", ".grok")
	for _, p := range []string{".codex/hooks.json", ".grok/hooks/aiman.json"} {
		path := filepath.Join(home, p)
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("%s not written: %v", p, err)
		}
		if n := len(steerGroups(t, path, "UserPromptSubmit")); n != 0 {
			t.Errorf("%s: %d UserPromptSubmit steer groups, want 0", p, n)
		}
		if n := len(steerGroups(t, path, "PostToolUse")); n != 1 {
			t.Errorf("%s: %d PostToolUse steer groups, want 1", p, n)
		}
	}
}

const userPromptSubmit = `{"hooks":{` +
	`"PostToolUse":[{"matcher":"Edit","hooks":[{"type":"command","command":"/usr/local/bin/lint.sh"}]}],` +
	`"UserPromptSubmit":[{"hooks":[{"type":"command","command":"/usr/local/bin/prompt-log.sh"}]}]}}`

func TestSteerHooksOffRemovesPromptAndToolGroups(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.WriteFile(settings, []byte(userPromptSubmit), 0o600); err != nil {
		t.Fatal(err)
	}
	steerHookInstall(t, home, true)
	if n := len(steerGroups(t, settings, "UserPromptSubmit")); n != 1 {
		t.Fatalf("on: %d prompt groups, want 1", n)
	}
	steerHookInstall(t, home, false)
	for _, ev := range []string{"UserPromptSubmit", "PostToolUse"} {
		if n := len(steerGroups(t, settings, ev)); n != 0 {
			t.Errorf("off: %d %s steer groups left", n, ev)
		}
	}
	body := toString(readJSONMap(t, settings))
	for _, user := range []string{"/usr/local/bin/lint.sh", "/usr/local/bin/prompt-log.sh"} {
		if !strings.Contains(body, user) {
			t.Errorf("off dropped the user's group %s", user)
		}
	}
}

func steerOutputDoc(t *testing.T, vendor, event, text string) map[string]any {
	t.Helper()
	out, err := SteerHookOutput(vendor, event, text)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(out, &doc); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out)
	}
	return doc
}

func TestSteerHookOutputUserPromptSubmit(t *testing.T) {
	const text = "[aiman] notes queued for you while you worked:\n✓ t1 done"
	doc := steerOutputDoc(t, SteerVendorClaude, "UserPromptSubmit", text)
	hso, _ := doc["hookSpecificOutput"].(map[string]any)
	if hso["hookEventName"] != "UserPromptSubmit" || hso["additionalContext"] != text {
		t.Fatalf("output %v, want hookEventName UserPromptSubmit and the text", doc)
	}
}

func TestSteerHookOutputPostToolUseThreeArgs(t *testing.T) {
	const text = "rebase now"
	for _, v := range []string{SteerVendorClaude, SteerVendorCodex, SteerVendorGrok} {
		doc := steerOutputDoc(t, v, "PostToolUse", text)
		hso, _ := doc["hookSpecificOutput"].(map[string]any)
		if hso["hookEventName"] != "PostToolUse" || hso["additionalContext"] != text {
			t.Errorf("%s: output %v, want PostToolUse with the text", v, doc)
		}
	}
	if out, err := SteerHookOutput(SteerVendorClaude, "UserPromptSubmit", ""); err != nil || len(out) != 0 {
		t.Fatalf("empty text = %q %v, want empty output", out, err)
	}
	if out, err := SteerHookOutput(SteerVendorText, "UserPromptSubmit", text); err != nil || string(out) != text {
		t.Fatalf("text vendor = %q %v, want the text as it is", out, err)
	}
}
