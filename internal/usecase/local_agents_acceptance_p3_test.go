//go:build acceptance_p3

package usecase

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/bouwerp/aiman/internal/agenthook"
)

// Acceptance tests for docs/specs/local-agents.md §4 (piece P3). Do not edit.

func TestP3OpenCodeReadyScreen(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "bootdialogs", "opencode_ready.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(composerReadyRe).Match(b) {
		t.Fatal("composerReadyRe must match the OpenCode ready screen")
	}
}

func TestP3OpenCodeLauncherGuardEnv(t *testing.T) {
	env := ptyCreateEnv(t, PTYSpec{ID: "sid", Command: agenthook.OpenCodeLauncher + " --model a/b"})
	if env["AIMAN_OPENCODE_NO_UPDATE"] != "1" {
		t.Fatalf("launcher env = %v", env)
	}
	env = ptyCreateEnv(t, PTYSpec{ID: "sid", Command: agenthook.OpenCodeLauncher, NoUpdateGuard: true})
	if _, ok := env["AIMAN_OPENCODE_NO_UPDATE"]; ok {
		t.Fatalf("mode off must add no guard: %v", env)
	}
}
