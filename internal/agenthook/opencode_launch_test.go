package agenthook

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestOpenCodeLauncherPassesThroughWithoutAiman checks the launcher still
// starts OpenCode standalone when no aiman binary is found, keeping unknown
// arguments and a prompt with spaces.
func TestOpenCodeLauncherPassesThroughWithoutAiman(t *testing.T) {
	home := t.TempDir()
	if _, err := EnsureOnHostWith(home, Options{}); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(home, "calls.log")
	fake := "#!/bin/sh\nfor a in \"$@\"; do echo \"[$a]\" >> " + log + "; done\necho \"cfg=${OPENCODE_CONFIG_CONTENT:-unset}\" >> " + log + "\n"
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(OpenCodeLauncherPath(home), "--log-level", "debug", "--prompt=fix the tests", "--model")
	cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+bin+":/usr/bin:/bin", "AIMAN_BIN_PATH=", "OPENCODE_CONFIG_CONTENT=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("launcher: %v\n%s", err, out)
	}
	raw, _ := os.ReadFile(log)
	want := "[--standalone]\n[--auto]\n[--prompt]\n[fix the tests]\n[--log-level]\n[debug]\ncfg=unset\n"
	if string(raw) != want {
		t.Fatalf("calls =\n%s\nwant\n%s", raw, want)
	}
}

func TestOpenCodeConfigRejectsBadInherited(t *testing.T) {
	if _, err := OpenCodeConfig(t.TempDir(), "", "{not json", false); err == nil || strings.Contains(err.Error(), "not json") {
		t.Fatalf("err = %v", err)
	}
}
