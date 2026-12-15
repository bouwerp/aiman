package agenthook

// Acceptance tests for the steer-inject design (piece P2). Do not edit.
//
// Design: .aiman_design_steer.md rev 2 (Contract rows "steer-hook.sh" and
// "Hook installs", Decisions 6, 7, 11, 13, 14, 16). One script serves every
// hook agent: it exits 0 at once unless it runs in a session and the
// session's pending flag exists, lets one parallel hook through with
// flock -n, and hands the hook payload to aiman steer claim --hook <vendor>
// under timeout 15, passing its stdout through to the agent.
//
// Contract assumed (identifiers P2 adds):
//
//	const SteerHookMarker = "steer-hook.sh" // ~/.aiman/hooks/steer-hook.sh
//	Options.SteerHooks bool                 // sessions.steer_hooks; false removes only aiman's steer groups
//	func SteerHookOutput(vendor, event, text string) ([]byte, error)
//	    // claude, codex, grok: {"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":text}}
//	    // copilot:             {"additionalContext":text}
//	    // agy:                 {"injectSteps":[{"systemMessage":{"systemMessage":text}}]}
//	    // text:                text as it is
//	    // empty text: empty output, no error; an unknown vendor: an error
//
// The hook command each agent runs is the script path followed by the vendor
// name (`<home>/.aiman/hooks/steer-hook.sh claude`), and the script runs
// `aiman steer claim --hook <vendor>` (finding aiman like ci-gate.sh:
// AIMAN_BIN_PATH, then PATH, then ~/.local/bin/aiman).
//
// Installed groups: PostToolUse (all tools) for Claude (~/.claude/settings.json),
// Codex (~/.codex/hooks.json) and Grok (~/.grok/hooks/aiman.json), postToolUse
// for Copilot (~/.copilot/settings.json), and a PreInvocation entry for agy in
// a hooks file under ~/.gemini. None for Qwen, Cursor, Muse or Kilo.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func steerHookInstall(t *testing.T, home string, on bool, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := EnsureOnHostWith(home, Options{SteerHooks: on}); err != nil {
		t.Fatal(err)
	}
}

func steerHookScriptPath(home string) string {
	return filepath.Join(home, ".aiman", "hooks", SteerHookMarker)
}

func readJSONMap(t *testing.T, path string) map[string]any {
	t.Helper()
	body, err := os.ReadFile(path) //nolint:gosec // G304: test temp dir
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return root
}

// steerGroups returns the groups under hooks[event] that run the steer hook.
func steerGroups(t *testing.T, path, event string) []map[string]any {
	t.Helper()
	hooks, _ := readJSONMap(t, path)["hooks"].(map[string]any)
	arr, _ := hooks[event].([]any)
	var out []map[string]any
	for _, g := range arr {
		if commandHasMarker(g, SteerHookMarker) {
			m, _ := g.(map[string]any)
			out = append(out, m)
		}
	}
	return out
}

func allToolsMatcher(g map[string]any) bool {
	m, ok := g["matcher"]
	if !ok {
		return true
	}
	s, _ := m.(string)
	return s == "" || s == "*" || s == ".*"
}

func TestSteerHookScriptContent(t *testing.T) {
	home := t.TempDir()
	steerHookInstall(t, home, true)
	body, err := os.ReadFile(steerHookScriptPath(home))
	if err != nil {
		t.Fatalf("steer hook script not written: %v", err)
	}
	script := string(body)
	for _, want := range []string{
		`[ "${AIMAN_ENV:-}" = 1 ] || exit 0`,
		`[ -n "${AIMAN_ID:-}" ] || exit 0`,
		".aiman/steer/pending/",
		".aiman/steer/lock/",
		"flock -n",
		"command -v timeout",
		"timeout 15",
		"steer claim --hook",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q:\n%s", want, script)
		}
	}
	fi, err := os.Stat(steerHookScriptPath(home))
	if err != nil || fi.Mode().Perm()&0o100 == 0 {
		t.Fatalf("script mode %v %v, want executable", fi, err)
	}
}

type steerHookRun struct {
	code   int
	stdout string
	args   string // the fake aiman's argv, "" when it never ran
	stdin  string
}

// runSteerHook runs the installed script with a fake aiman that records its
// argv and stdin, prints out and exits aimanExit.
func runSteerHook(t *testing.T, home string, env []string, vendor, payload, out string, aimanExit int) steerHookRun {
	t.Helper()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(home, "aiman-args")
	stdinFile := filepath.Join(home, "aiman-stdin")
	outFile := filepath.Join(home, "aiman-out")
	_ = os.Remove(argsFile)
	_ = os.Remove(stdinFile)
	if err := os.WriteFile(outFile, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := "#!/bin/sh\necho \"$@\" > " + argsFile + "\ncat > " + stdinFile + "\ncat " + outFile + "\nexit " + itoa(aimanExit) + "\n"
	bin := filepath.Join(binDir, "aiman")
	if err := os.WriteFile(bin, []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", steerHookScriptPath(home), vendor)
	cmd.Env = append([]string{"HOME=" + home, "PATH=" + binDir + ":/usr/bin:/bin", "AIMAN_BIN_PATH=" + bin}, env...)
	cmd.Stdin = strings.NewReader(payload)
	stdout, err := cmd.Output()
	var res steerHookRun
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		res.code = exit.ExitCode()
	default:
		t.Fatal(err)
	}
	res.stdout = string(stdout)
	a, _ := os.ReadFile(argsFile)  //nolint:gosec // G304: test temp dir
	s, _ := os.ReadFile(stdinFile) //nolint:gosec // G304: test temp dir
	res.args = strings.TrimSpace(string(a))
	res.stdin = string(s)
	return res
}

func touchSteerFlag(t *testing.T, home, id string) {
	t.Helper()
	dir := filepath.Join(home, ".aiman", "steer", "pending")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, id), nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

const steerPayload = `{"session_id":"x","hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"ls"}}`

var steerSessionEnv = []string{"AIMAN_ENV=1", "AIMAN_ID=s1"}

func TestSteerHookScriptOutsideASessionCallsNothing(t *testing.T) {
	home := t.TempDir()
	steerHookInstall(t, home, true)
	touchSteerFlag(t, home, "s1")
	for _, env := range [][]string{
		nil,
		{"AIMAN_ENV=1"},
		{"AIMAN_ENV=1", "AIMAN_ID="},
		{"AIMAN_ID=s1"},
	} {
		r := runSteerHook(t, home, env, "claude", steerPayload, `{"x":1}`, 0)
		if r.code != 0 || r.args != "" || r.stdout != "" {
			t.Fatalf("env %v: exit %d, aiman %q, stdout %q; want 0, no call, nothing printed", env, r.code, r.args, r.stdout)
		}
	}
}

func TestSteerHookScriptWithoutFlagCallsNothing(t *testing.T) {
	home := t.TempDir()
	steerHookInstall(t, home, true)
	touchSteerFlag(t, home, "other-session")
	r := runSteerHook(t, home, steerSessionEnv, "claude", steerPayload, `{"x":1}`, 0)
	if r.code != 0 || r.args != "" || r.stdout != "" {
		t.Fatalf("no flag: exit %d, aiman %q, stdout %q; want 0 and no call", r.code, r.args, r.stdout)
	}
}

func TestSteerHookScriptWithFlagClaimsAndPassesStdout(t *testing.T) {
	for _, vendor := range []string{"claude", "codex", "copilot", "grok", "agy"} {
		t.Run(vendor, func(t *testing.T) {
			home := t.TempDir()
			steerHookInstall(t, home, true)
			touchSteerFlag(t, home, "s1")
			out := `{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"[aiman] notes queued for you while you worked:\nrebase"}}`
			r := runSteerHook(t, home, steerSessionEnv, vendor, steerPayload, out, 0)
			if r.code != 0 {
				t.Fatalf("exit %d", r.code)
			}
			if r.args != "steer claim --hook "+vendor {
				t.Fatalf("aiman args %q, want %q", r.args, "steer claim --hook "+vendor)
			}
			if r.stdin != steerPayload {
				t.Fatalf("aiman stdin %q, want the hook payload", r.stdin)
			}
			if r.stdout != out {
				t.Fatalf("stdout %q, want aiman's output passed through", r.stdout)
			}
		})
	}
}

func TestSteerHookScriptAlwaysExitsZero(t *testing.T) {
	home := t.TempDir()
	steerHookInstall(t, home, true)
	touchSteerFlag(t, home, "s1")
	if r := runSteerHook(t, home, steerSessionEnv, "claude", steerPayload, "", 3); r.code != 0 {
		t.Fatalf("aiman exit 3: script exit %d, want 0", r.code)
	}

	// No aiman anywhere: still 0.
	cmd := exec.Command("/bin/sh", steerHookScriptPath(home), "claude")
	cmd.Env = append([]string{"HOME=" + home, "PATH=/usr/bin:/bin", "AIMAN_BIN_PATH=/nonexistent"}, steerSessionEnv...)
	cmd.Stdin = strings.NewReader(steerPayload)
	if err := cmd.Run(); err != nil {
		t.Fatalf("missing aiman: %v, want exit 0", err)
	}
}

// A second parallel hook of the same session finds the lock held and exits 0
// without asking serve (Decision 13).
func TestSteerHookScriptLockHeldCallsNothing(t *testing.T) {
	if _, err := exec.LookPath("flock"); err != nil {
		t.Skip("flock not on PATH")
	}
	home := t.TempDir()
	steerHookInstall(t, home, true)
	touchSteerFlag(t, home, "s1")
	lockDir := filepath.Join(home, ".aiman", "steer", "lock")
	if err := os.MkdirAll(lockDir, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(lockDir, "s1"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	r := runSteerHook(t, home, steerSessionEnv, "claude", steerPayload, `{"x":1}`, 0)
	if r.code != 0 || r.args != "" || r.stdout != "" {
		t.Fatalf("lock held: exit %d, aiman %q, stdout %q; want 0 and no call", r.code, r.args, r.stdout)
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	if r := runSteerHook(t, home, steerSessionEnv, "claude", steerPayload, `{"x":1}`, 0); r.args == "" {
		t.Fatal("lock released: aiman not called")
	}
}

func TestSteerHookInstallsPostToolUseGroups(t *testing.T) {
	home := t.TempDir()
	steerHookInstall(t, home, true, ".claude", ".codex", ".grok", ".copilot")
	for _, c := range []struct {
		vendor, path, event string
	}{
		{"claude", ".claude/settings.json", "PostToolUse"},
		{"codex", ".codex/hooks.json", "PostToolUse"},
		{"grok", ".grok/hooks/aiman.json", "PostToolUse"},
	} {
		t.Run(c.vendor, func(t *testing.T) {
			groups := steerGroups(t, filepath.Join(home, c.path), c.event)
			if len(groups) != 1 {
				t.Fatalf("%s %s: %d steer groups, want 1", c.path, c.event, len(groups))
			}
			if !allToolsMatcher(groups[0]) {
				t.Errorf("matcher %v, want all tools", groups[0]["matcher"])
			}
			cmd := toString(groups[0])
			if !strings.Contains(cmd, steerHookScriptPath(home)) || !strings.Contains(cmd, c.vendor) {
				t.Errorf("group %s, want the script with vendor %s", cmd, c.vendor)
			}
		})
	}
}

// findKeyWithMarker reports whether any object key named key anywhere in v
// holds a command with the marker.
func findKeyWithMarker(v any, key, marker string) bool {
	switch t := v.(type) {
	case map[string]any:
		for k, child := range t {
			if k == key && commandHasMarker(child, marker) {
				return true
			}
			if findKeyWithMarker(child, key, marker) {
				return true
			}
		}
	case []any:
		for _, child := range t {
			if findKeyWithMarker(child, key, marker) {
				return true
			}
		}
	}
	return false
}

// agyPreInvocationFiles lists the JSON files under ~/.gemini whose
// PreInvocation entry runs the steer hook.
func agyPreInvocationFiles(t *testing.T, home string) []string {
	t.Helper()
	var found []string
	_ = filepath.WalkDir(filepath.Join(home, ".gemini"), func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".json") {
			return nil
		}
		body, rerr := os.ReadFile(path) //nolint:gosec // G304: test temp dir
		if rerr != nil {
			return nil
		}
		var root any
		if json.Unmarshal(body, &root) == nil && findKeyWithMarker(root, "PreInvocation", SteerHookMarker) {
			found = append(found, path)
		}
		return nil
	})
	return found
}

// Copilot (unverified: the account is refused by policy) and agy (its hook
// never fired in the live check) stay off until a live check passes
// (Decision 7).
func TestSteerHookNotInstalledForUncheckedVendors(t *testing.T) {
	home := t.TempDir()
	steerHookInstall(t, home, true, ".copilot", ".gemini")
	if groups := steerGroups(t, filepath.Join(home, ".copilot/settings.json"), "postToolUse"); len(groups) != 0 {
		t.Errorf("copilot has %d steer groups, want 0", len(groups))
	}
	if files := agyPreInvocationFiles(t, home); len(files) != 0 {
		t.Errorf("agy PreInvocation steer entries in %v, want none", files)
	}
}

// Qwen puts additionalContext inside the tool result (Decision 11); Cursor,
// Muse and Kilo have no verified channel (Decision 18). None gets the hook.
func TestSteerHookNotInstalledForTypedAgents(t *testing.T) {
	home := t.TempDir()
	steerHookInstall(t, home, true, ".qwen", ".cursor", ".config/muse", ".config/kilo", ".pi")
	for _, dir := range []string{".qwen", ".cursor", ".config/muse", ".config/kilo"} {
		_ = filepath.WalkDir(filepath.Join(home, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			body, _ := os.ReadFile(path) //nolint:gosec // G304: test temp dir
			if strings.Contains(string(body), SteerHookMarker) {
				t.Errorf("%s runs the steer hook", path)
			}
			return nil
		})
	}
}

const userPostToolUse = `{"hooks":{"PostToolUse":[{"matcher":"Edit","hooks":[{"type":"command","command":"/usr/local/bin/lint.sh"}]}]}}`

func TestSteerHookInstallKeepsUserEntriesAndIsIdempotent(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.WriteFile(settings, []byte(userPostToolUse), 0o600); err != nil {
		t.Fatal(err)
	}
	steerHookInstall(t, home, true)
	steerHookInstall(t, home, true)
	if n := len(steerGroups(t, settings, "PostToolUse")); n != 1 {
		t.Fatalf("after two installs: %d steer groups, want 1", n)
	}
	if !strings.Contains(toString(readJSONMap(t, settings)), "/usr/local/bin/lint.sh") {
		t.Fatal("install dropped the user's PostToolUse entry")
	}
}

// sessions.steer_hooks off removes only aiman's steer groups (Decision 14).
func TestSteerHookOffRemovesOnlyOurGroups(t *testing.T) {
	home := t.TempDir()
	for _, d := range []string{".claude", ".codex", ".grok", ".copilot", ".gemini"} {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.WriteFile(settings, []byte(userPostToolUse), 0o600); err != nil {
		t.Fatal(err)
	}
	steerHookInstall(t, home, true)
	steerHookInstall(t, home, false)
	for _, c := range []struct{ path, event string }{
		{".claude/settings.json", "PostToolUse"},
		{".codex/hooks.json", "PostToolUse"},
		{".grok/hooks/aiman.json", "PostToolUse"},
		{".copilot/settings.json", "postToolUse"},
	} {
		if n := len(steerGroups(t, filepath.Join(home, c.path), c.event)); n != 0 {
			t.Errorf("%s: %d steer groups left with steer_hooks off", c.path, n)
		}
	}
	if files := agyPreInvocationFiles(t, home); len(files) != 0 {
		t.Errorf("agy PreInvocation steer entries left in %v", files)
	}
	claude := toString(readJSONMap(t, settings))
	if !strings.Contains(claude, "/usr/local/bin/lint.sh") {
		t.Error("steer_hooks off dropped the user's PostToolUse entry")
	}
	if !strings.Contains(claude, TodoMarker) {
		t.Error("steer_hooks off dropped aiman's to-do reporter group")
	}
}

func TestSteerHookOutputVendorShapes(t *testing.T) {
	const text = "[aiman] notes queued for you while you worked:\nrebase <now> & \"push\""
	hookSpecific := map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PostToolUse", "additionalContext": text}}
	for _, c := range []struct {
		vendor string
		want   any
	}{
		{"claude", hookSpecific},
		{"codex", hookSpecific},
		{"grok", hookSpecific},
		{"copilot", map[string]any{"additionalContext": text}},
		{"agy", map[string]any{"injectSteps": []any{map[string]any{"systemMessage": map[string]any{"systemMessage": text}}}}},
	} {
		t.Run(c.vendor, func(t *testing.T) {
			out, err := SteerHookOutput(c.vendor, "PostToolUse", text)
			if err != nil {
				t.Fatal(err)
			}
			var got any
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("output is not JSON: %v\n%s", err, out)
			}
			if toString(got) != toString(c.want) {
				t.Fatalf("output %s, want %s", toString(got), toString(c.want))
			}
		})
	}
	out, err := SteerHookOutput("text", "PostToolUse", text)
	if err != nil || string(out) != text {
		t.Fatalf("text = %q %v, want the text as it is", out, err)
	}
	for _, vendor := range []string{"claude", "codex", "grok", "copilot", "agy", "text"} {
		if out, err := SteerHookOutput(vendor, "PostToolUse", ""); err != nil || len(out) != 0 {
			t.Errorf("%s with empty text = %q %v, want empty output", vendor, out, err)
		}
	}
	if _, err := SteerHookOutput("qwen", "PostToolUse", text); err == nil {
		t.Error("an unknown vendor gave no error")
	}
}
