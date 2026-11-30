//go:build acceptance_p1

package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// Acceptance tests for docs/specs/local-agents.md §1 (piece P1). Do not edit.

func TestP1FindKnownQwenAndOpenCode(t *testing.T) {
	cases := map[string]string{
		"qwen":      "Qwen Code",
		"Qwen Code": "Qwen Code",
		"opencode":  "OpenCode",
		"OpenCode":  "OpenCode",
	}
	for in, wantName := range cases {
		a, ok := FindKnown(in)
		if !ok {
			t.Fatalf("FindKnown(%q) not found", in)
		}
		if a.Name != wantName {
			t.Errorf("FindKnown(%q).Name = %q, want %q", in, a.Name, wantName)
		}
		if wantName == "Qwen Code" && a.Command != "qwen" {
			t.Errorf("Qwen Code command = %q, want qwen", a.Command)
		}
		if wantName == "OpenCode" && a.Command != "opencode" {
			t.Errorf("OpenCode command = %q, want opencode", a.Command)
		}
	}
}

func TestP1OpenCodeMajor(t *testing.T) {
	cases := map[string]int{
		"opencode v2.4.3\n": 2,
		"2.4.3":             2,
		"v1.17.16":          1,
		"10.0.1":            10,
		"":                  0,
		"command not found": 0,
	}
	for in, want := range cases {
		if got := OpenCodeMajor(in); got != want {
			t.Errorf("OpenCodeMajor(%q) = %d, want %d", in, got, want)
		}
	}
}

// versionExecutor answers command -v for the binaries in has, and
// "<bin> --version" probes with the version in versions.
type versionExecutor struct {
	has      map[string]bool
	versions map[string]string
}

func (e *versionExecutor) Execute(_ context.Context, cmd string) (string, error) {
	if cmd == "echo 1" {
		return "1", nil
	}
	for bin, v := range e.versions {
		if strings.Contains(cmd, bin+" --version") {
			return v, nil
		}
	}
	if strings.Contains(cmd, "command -v") {
		for bin := range e.has {
			if strings.Contains(cmd, "command -v "+bin+" ") {
				return "", nil
			}
		}
	}
	return "", fmt.Errorf("command failed")
}

func scanNames(t *testing.T, exec Executor) map[string]string {
	t.Helper()
	agents, err := NewScanner(exec).ScanAgents(context.Background())
	if err != nil {
		t.Fatalf("ScanAgents: %v", err)
	}
	out := map[string]string{}
	for _, a := range agents {
		out[a.Name] = a.Command
	}
	return out
}

func TestP1ScanFindsQwen(t *testing.T) {
	got := scanNames(t, &versionExecutor{has: map[string]bool{"qwen": true}})
	if got["Qwen Code"] != "qwen" {
		t.Fatalf("Qwen Code not scanned: %v", got)
	}
}

func TestP1ScanKeepsOpenCodeV2Only(t *testing.T) {
	v2 := scanNames(t, &versionExecutor{
		has:      map[string]bool{"opencode": true},
		versions: map[string]string{"opencode": "opencode v2.4.3"},
	})
	if v2["OpenCode"] != "opencode" {
		t.Fatalf("OpenCode 2 not scanned: %v", v2)
	}
	v1 := scanNames(t, &versionExecutor{
		has:      map[string]bool{"opencode": true},
		versions: map[string]string{"opencode": "1.17.16"},
	})
	if _, ok := v1["OpenCode"]; ok {
		t.Fatalf("OpenCode v1 must not be scanned: %v", v1)
	}
}

func TestP1LaunchCatalogsHaveNoEffort(t *testing.T) {
	for _, base := range []string{"qwen", "opencode"} {
		if LaunchCatalogFor(base).SupportsEffort() {
			t.Errorf("%s catalog must have no effort control", base)
		}
	}
}

func TestP1FamilyQwenFromModel(t *testing.T) {
	cases := []struct{ cmd, model, want string }{
		{"qwen", "Qwen3.6-35B-A3B-UD-Q4_K_M.gguf", FamilyQwen},
		{"qwen", "gpt-5.6-sol", FamilyOpenAI},
		{"qwen", "", ""},
		{"opencode", "aiman-p4/Qwen3.6-35B-A3B", FamilyQwen},
		{"opencode", "anthropic/claude-haiku-4-5", FamilyAnthropic},
		{"pi", "llamacpp/Qwen3.6-35B-A3B-UD-Q4_K_M", FamilyQwen},
		{"claude", "qwen-anything", FamilyAnthropic},
	}
	for _, c := range cases {
		if got := Family(c.cmd, c.model); got != c.want {
			t.Errorf("Family(%q, %q) = %q, want %q", c.cmd, c.model, got, c.want)
		}
	}
	if FamilyQwen != "qwen" {
		t.Errorf("FamilyQwen = %q", FamilyQwen)
	}
}

func TestP1UpdateGuards(t *testing.T) {
	g := GuardFor("opencode")
	if g.Env["AIMAN_OPENCODE_NO_UPDATE"] != "1" {
		t.Errorf("opencode guard env = %v", g.Env)
	}
	if !GuardFor("qwen").Empty() {
		t.Errorf("qwen guard must be empty: %+v", GuardFor("qwen"))
	}
}

func TestP1OpenCodeLauncherGuard(t *testing.T) {
	if GuardFor("opencode-launch.sh").Env["AIMAN_OPENCODE_NO_UPDATE"] != "1" {
		t.Errorf("launcher guard = %+v", GuardFor("opencode-launch.sh"))
	}
}
