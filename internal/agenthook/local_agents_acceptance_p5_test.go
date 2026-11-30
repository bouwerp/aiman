//go:build acceptance_p5

package agenthook

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// Acceptance test for docs/specs/local-agents.md §6 (piece P5). Do not edit.

func TestP5LeanNode(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not installed")
	}
	home := t.TempDir()
	if _, err := EnsureOnHostWith(home, Options{}); err != nil {
		t.Fatal(err)
	}
	test, _ := filepath.Abs(filepath.Join("testdata", "opencode_lean_test.mjs"))
	cmd := exec.Command("node", "--test", test)
	cmd.Env = append(os.Environ(), "AIMAN_PLUGIN="+filepath.Join(home, ".aiman", "opencode", "aiman", "server.ts"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("node --test: %v\n%s", err, out)
	}
}
