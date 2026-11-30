//go:build acceptance_p3

package agenthook

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Acceptance tests for docs/specs/local-agents.md §4 (piece P3). Do not edit.

func TestP3EnsureWritesLauncherAndPlugin(t *testing.T) {
	home := t.TempDir()
	if _, err := EnsureOnHostWith(home, Options{}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(home, ".aiman", "hooks", "opencode-launch.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Errorf("launcher mode = %v", st.Mode().Perm())
	}
	plugin, err := os.ReadFile(filepath.Join(home, ".aiman", "opencode", "aiman", "server.ts"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"session.execution.started", "permission.asked", `"opencode"`, "report-agent-session"} {
		if !strings.Contains(string(plugin), want) {
			t.Errorf("plugin lacks %s", want)
		}
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "opencode", "plugins")); !os.IsNotExist(err) {
		t.Error("the plugin must not be installed globally")
	}
}

func TestP3OpenCodeCommand(t *testing.T) {
	cases := map[string]string{
		"opencode":                      OpenCodeLauncher,
		"opencode --model aiman-p4/q":   OpenCodeLauncher + " --model aiman-p4/q",
		OpenCodeLauncher + " --model x": OpenCodeLauncher + " --model x",
		"claude":                        "claude",
	}
	for in, want := range cases {
		if got := OpenCodeCommand(in); got != want {
			t.Errorf("OpenCodeCommand(%q) = %q, want %q", in, got, want)
		}
	}
}

func p3WriteProviders(t *testing.T, home string) {
	t.Helper()
	dir := filepath.Join(home, ".aiman", "opencode")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	body := `{"providers":{"aiman-p4":{"package":"@opencode/ai/providers/openai-compatible","settings":{"baseURL":"http://localhost:8080/v1","apiKey":"none"},"models":{"m":{"limit":{"context":1,"output":1}}}}},"lean":["aiman-p4"]}`
	if err := os.WriteFile(filepath.Join(dir, "providers.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestP3OpenCodeConfig(t *testing.T) {
	home := t.TempDir()
	p3WriteProviders(t, home)
	inherited := `{"model":"other/x","theme":"dark","plugins":["user-plugin"],"providers":{"user":{"settings":{}}}}`
	out, err := OpenCodeConfig(home, "aiman-p4/m", inherited, true)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(out), &cfg); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, out)
	}
	if cfg["model"] != "aiman-p4/m" || cfg["theme"] != "dark" || cfg["update"] != "disable" {
		t.Errorf("config = %v", cfg)
	}
	prov := cfg["providers"].(map[string]any)
	if prov["user"] == nil || prov["aiman-p4"] == nil {
		t.Errorf("providers = %v", prov)
	}
	plugins := cfg["plugins"].([]any)
	var sawUser, sawAiman bool
	for _, p := range plugins {
		switch v := p.(type) {
		case string:
			sawUser = sawUser || v == "user-plugin"
		case map[string]any:
			if v["package"] == filepath.Join(home, ".aiman", "opencode", "aiman") {
				sawAiman = true
				lean, _ := v["options"].(map[string]any)["lean"].([]any)
				if len(lean) != 1 || lean[0] != "aiman-p4" {
					t.Errorf("lean = %v", lean)
				}
			}
		}
	}
	if !sawUser || !sawAiman {
		t.Errorf("plugins = %v", plugins)
	}
	out, err = OpenCodeConfig(home, "", "", false)
	if err != nil {
		t.Fatal(err)
	}
	cfg = map[string]any{}
	_ = json.Unmarshal([]byte(out), &cfg)
	if _, ok := cfg["update"]; ok {
		t.Error("update must be absent when the guard is off")
	}
	if _, ok := cfg["model"]; ok {
		t.Error("an empty model must not be written")
	}
}

// TestP3LauncherExecsStandalone runs the launcher with fake aiman and opencode
// binaries on PATH.
func TestP3LauncherExecsStandalone(t *testing.T) {
	home := t.TempDir()
	if _, err := EnsureOnHostWith(home, Options{}); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(home, "calls.log")
	fakeAiman := "#!/bin/sh\necho \"aiman $*\" >> " + log + "\ncase \"$*\" in *opencode-config*) echo '{\"model\":\"from-aiman\"}';; esac\n"
	fakeOpenCode := "#!/bin/sh\necho \"opencode $*\" >> " + log + "\necho \"cfg=$OPENCODE_CONFIG_CONTENT\" >> " + log + "\n"
	for name, body := range map[string]string{"aiman": fakeAiman, "opencode": fakeOpenCode} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(filepath.Join(home, ".aiman", "hooks", "opencode-launch.sh"), "--model", "aiman-p4/m", "--session", "ses_1", "--prompt", "hello there")
	cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+bin+":/usr/bin:/bin", "AIMAN_BIN_PATH="+filepath.Join(bin, "aiman"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("launcher: %v\n%s", err, out)
	}
	raw, _ := os.ReadFile(log)
	calls := string(raw)
	for _, want := range []string{
		"aiman agents sync-keys --agent opencode",
		"opencode-config",
		"--model aiman-p4/m",
		"opencode --standalone --auto --session ses_1 --prompt hello there",
		`cfg={"model":"from-aiman"}`,
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("calls lack %q:\n%s", want, calls)
		}
	}
}

// TestP3PluginNode runs the node test against the installed plugin.
func TestP3PluginNode(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	home := t.TempDir()
	if _, err := EnsureOnHostWith(home, Options{}); err != nil {
		t.Fatal(err)
	}
	test, _ := filepath.Abs(filepath.Join("testdata", "opencode_plugin_test.mjs"))
	cmd := exec.Command("node", "--test", test)
	cmd.Env = append(os.Environ(), "AIMAN_PLUGIN="+filepath.Join(home, ".aiman", "opencode", "aiman", "server.ts"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node --test: %v\n%s", err, out)
	}
}
