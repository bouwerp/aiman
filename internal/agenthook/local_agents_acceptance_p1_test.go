//go:build acceptance_p1

package agenthook

import (
	"os"
	"testing"
)

// Acceptance tests for docs/specs/local-agents.md §1 (piece P1). Do not edit.

func TestP1WithResumeOpenCodeAndQwen(t *testing.T) {
	cases := []struct{ cmd, id, want string }{
		{"opencode", "ses_abc", "opencode --session ses_abc"},
		{"opencode --auto", "ses_abc", "opencode --session ses_abc --auto"},
		{"qwen", "7d3c2c1e-1111-4222-8333-944455556666", "qwen --resume 7d3c2c1e-1111-4222-8333-944455556666"},
		{"qwen --approval-mode yolo", "id1", "qwen --resume id1 --approval-mode yolo"},
	}
	for _, c := range cases {
		if got := WithResume(c.cmd, c.id); got != c.want {
			t.Errorf("WithResume(%q, %q) = %q, want %q", c.cmd, c.id, got, c.want)
		}
	}
}

func TestP1QwenPathFitsOnlyQwen(t *testing.T) {
	qwenPath := "/home/u/.qwen/projects/-home-u-repo/chats/7d3c2c1e.jsonl"
	if !NativeIdentityFitsCommand("qwen", qwenPath) {
		t.Error("a qwen transcript must fit qwen")
	}
	if !NativeIdentityFitsCommand("qwen --approval-mode yolo", qwenPath) {
		t.Error("a qwen transcript must fit qwen with flags")
	}
	if NativeIdentityFitsCommand("claude", qwenPath) {
		t.Error("a qwen transcript must not fit claude")
	}
	if NativeIdentityFitsCommand("qwen", "/home/u/.claude/projects/x/abc.jsonl") {
		t.Error("a claude transcript must not fit qwen")
	}
	if NativeIdentityFitsCommand("opencode", "/home/u/.pi/agent/sessions/x/a.jsonl") {
		t.Error("a pi transcript must not fit opencode")
	}
}

func TestP1ReportVendor(t *testing.T) {
	r := ExtractReport([]byte(`{"source":"lifecycle","vendor":"opencode","seq":5,"session_id":"ses_abc","state":"working"}`))
	if r.Vendor != "opencode" {
		t.Fatalf("Vendor = %q, want opencode", r.Vendor)
	}
	if r.ID != "ses_abc" {
		t.Fatalf("ID = %q", r.ID)
	}
	if !NativeVendorFitsCommand("opencode", "opencode") {
		t.Error("opencode vendor must fit opencode")
	}
	if !NativeVendorFitsCommand("/home/u/.aiman/hooks/opencode-launch.sh --model a/b", "opencode") {
		t.Error("opencode vendor must fit the opencode launcher")
	}
	if NativeVendorFitsCommand("claude", "opencode") {
		t.Error("opencode vendor must not fit claude")
	}
	if !NativeVendorFitsCommand("claude", "") {
		t.Error("an empty vendor is unknown and fits")
	}
}

func TestP1StoredReportKeepsVendor(t *testing.T) {
	dir := t.TempDir()
	r := ExtractReport([]byte(`{"vendor":"opencode","session_id":"ses_abc","state":"idle"}`))
	if err := WriteStored(dir, "11111111-2222-3333-4444-555555555555", r); err != nil {
		t.Fatal(err)
	}
	path, _ := StoredPath(dir, "11111111-2222-3333-4444-555555555555")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got := ParseStored(raw)
	if got.Vendor != "opencode" || got.ID != "ses_abc" {
		t.Fatalf("stored report = %+v", got)
	}
}

func TestP1OpenCodeLauncherResumeAndVendor(t *testing.T) {
	launcher := `"$HOME/.aiman/hooks/opencode-launch.sh"`
	if OpenCodeLauncher != launcher {
		t.Fatalf("OpenCodeLauncher = %q", OpenCodeLauncher)
	}
	got := WithResume(launcher+" --model aiman-p4/q", "ses_1")
	if got != launcher+" --session ses_1 --model aiman-p4/q" {
		t.Fatalf("WithResume(launcher) = %q", got)
	}
	if !NativeVendorFitsCommand(launcher, "opencode") {
		t.Error("opencode vendor must fit the quoted launcher")
	}
}
