//go:build acceptance_p2

package usecase

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// Acceptance tests for docs/specs/local-agents.md §3 (piece P2). Do not edit.

func TestP2QwenLocalKeyEnv(t *testing.T) {
	env := ptyCreateEnv(t, PTYSpec{ID: "sid", Command: "qwen --approval-mode yolo --model m"})
	if env["AIMAN_LOCAL_KEY"] != "none" {
		t.Fatalf("qwen env = %v", env)
	}
	env = ptyCreateEnv(t, PTYSpec{ID: "sid", Command: "qwen", Env: map[string]string{"AIMAN_LOCAL_KEY": "set"}})
	if env["AIMAN_LOCAL_KEY"] != "set" {
		t.Fatalf("caller value must win: %v", env)
	}
	if env := ptyCreateEnv(t, PTYSpec{ID: "sid", Command: "claude"}); env["AIMAN_LOCAL_KEY"] != "" {
		t.Fatalf("only qwen gets the key: %v", env)
	}
}

func TestP2QwenReadyScreen(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "bootdialogs", "qwen_ready.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(composerReadyRe).Match(b) {
		t.Fatal("composerReadyRe must match the Qwen Code ready screen")
	}
}
