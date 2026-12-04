// Acceptance tests for the FreeHand design (piece P2). Do not edit.

package agenthook

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// freehandLaunchEnv writes a fake freehand into a bin directory under home
// that logs each argument as [arg], and returns the bin directory and log.
func freehandLaunchEnv(t *testing.T, home string) (bin, log string) {
	t.Helper()
	bin = filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	log = filepath.Join(home, "freehand.log")
	fake := "#!/bin/sh\nfor a in \"$@\"; do echo \"[$a]\" >> " + log + "; done\n"
	if err := os.WriteFile(filepath.Join(bin, "freehand"), []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin, log
}

// writeFakeAiman writes an aiman that logs its arguments on one line and
// exits with code.
func writeFakeAiman(t *testing.T, dir, log, code string) string {
	t.Helper()
	path := filepath.Join(dir, "aiman")
	script := "#!/bin/sh\necho \"$*\" >> " + log + "\nexit " + code + "\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func runFreehandLauncher(t *testing.T, home, bin, aimanBin string, args ...string) {
	t.Helper()
	path, err := WriteFreehandLauncher(home)
	if err != nil {
		t.Fatalf("WriteFreehandLauncher: %v", err)
	}
	want := filepath.Join(home, ".aiman", "hooks", "freehand-launch.sh")
	if path != want {
		t.Fatalf("launcher path = %q, want %q", path, want)
	}
	if got := FreehandLauncherPath(home); got != want {
		t.Fatalf("FreehandLauncherPath = %q, want %q", got, want)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Errorf("launcher mode = %v, want 0700", st.Mode().Perm())
	}
	cmd := exec.Command(path, args...)
	cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+bin+":/usr/bin:/bin", "AIMAN_BIN_PATH="+aimanBin, "ANTHROPIC_API_KEY=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("launcher: %v\n%s", err, out)
	}
}

func TestFreehandLauncherSyncsKeysAndPassesArgs(t *testing.T) {
	home := t.TempDir()
	bin, log := freehandLaunchEnv(t, home)
	aimanLog := filepath.Join(home, "aiman.log")
	tools := filepath.Join(home, "tools")
	if err := os.MkdirAll(tools, 0o700); err != nil {
		t.Fatal(err)
	}
	aiman := writeFakeAiman(t, tools, aimanLog, "0")
	runFreehandLauncher(t, home, bin, aiman, "--model", "claude-opus-5-5", "--effort", "high", "--resume", "abc", "fix the tests")
	raw, _ := os.ReadFile(aimanLog)
	if string(raw) != "agents sync-keys --agent freehand\n" {
		t.Fatalf("aiman calls = %q", raw)
	}
	got, _ := os.ReadFile(log)
	want := "[--provider]\n[anthropic]\n[--model]\n[claude-opus-5-5]\n[--effort]\n[high]\n[--resume]\n[abc]\n[fix the tests]\n"
	if string(got) != want {
		t.Fatalf("freehand args =\n%s\nwant\n%s", got, want)
	}
}

func TestFreehandLauncherWithoutAiman(t *testing.T) {
	home := t.TempDir()
	bin, log := freehandLaunchEnv(t, home)
	runFreehandLauncher(t, home, bin, "", "--model", "claude-sonnet-5-5", "fix the tests")
	got, _ := os.ReadFile(log)
	want := "[--provider]\n[anthropic]\n[--model]\n[claude-sonnet-5-5]\n[fix the tests]\n"
	if string(got) != want {
		t.Fatalf("freehand args =\n%s\nwant\n%s", got, want)
	}
}

func TestFreehandLauncherSurvivesFailingAiman(t *testing.T) {
	home := t.TempDir()
	bin, log := freehandLaunchEnv(t, home)
	aimanLog := filepath.Join(home, "aiman.log")
	// On PATH this time, with AIMAN_BIN_PATH empty, so the launcher finds it
	// the way it does on a host.
	writeFakeAiman(t, bin, aimanLog, "1")
	runFreehandLauncher(t, home, bin, "", "--resume", "abc")
	raw, _ := os.ReadFile(aimanLog)
	if string(raw) != "agents sync-keys --agent freehand\n" {
		t.Fatalf("aiman calls = %q", raw)
	}
	got, _ := os.ReadFile(log)
	want := "[--provider]\n[anthropic]\n[--resume]\n[abc]\n"
	if string(got) != want {
		t.Fatalf("freehand args =\n%s\nwant\n%s", got, want)
	}
}

func TestFreehandIdentityFits(t *testing.T) {
	path := "/home/x/.freehand/sessions/0f3c9a/session.json"
	fits := []string{"freehand", "/home/x/.aiman/hooks/freehand-launch.sh --provider anthropic"}
	for _, cmd := range fits {
		if !NativeIdentityFitsCommand(cmd, path) {
			t.Errorf("NativeIdentityFitsCommand(%q, %q) = false, want true", cmd, path)
		}
		if !NativeVendorFitsCommand(cmd, "freehand") {
			t.Errorf("NativeVendorFitsCommand(%q, freehand) = false, want true", cmd)
		}
		if NativeIdentityFitsCommand(cmd, "/home/x/.claude/projects/x/a.jsonl") {
			t.Errorf("a Claude transcript must not fit %q", cmd)
		}
	}
	if NativeIdentityFitsCommand("claude", path) {
		t.Errorf("a FreeHand session path must not fit claude")
	}
	if NativeVendorFitsCommand("claude", "freehand") {
		t.Errorf("vendor freehand must not fit claude")
	}
}
