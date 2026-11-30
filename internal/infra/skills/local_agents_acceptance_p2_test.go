//go:build acceptance_p2

package skills

import (
	"context"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// Acceptance tests for docs/specs/local-agents.md §3 (piece P2). Do not edit.

func TestP2PrepareQwen(t *testing.T) {
	cfg := &config.Config{AgentDefaults: map[string]config.AgentDefaults{
		"qwen": {Model: "Qwen3.6-35B-A3B-UD-Q4_K_M.gguf"},
	}}
	engine := NewEngine(cfg)
	agent := domain.Agent{Name: "Qwen Code", Command: "qwen"}
	ps, err := engine.PrepareSession(context.Background(), newMockRemote(), "/home/user/code/repo", agent, nil, false, nil, nil, domain.QualityKit{})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"qwen", "--approval-mode yolo", "--model Qwen3.6-35B-A3B-UD-Q4_K_M.gguf"} {
		if !strings.Contains(ps.Command, want) {
			t.Errorf("command %q lacks %q", ps.Command, want)
		}
	}
	if strings.Contains(ps.Command, "--session-id") || strings.Contains(ps.Command, "--resume") {
		t.Errorf("a fresh qwen launch must not name a session: %q", ps.Command)
	}
}

func TestP2QwenReviveKeepsYolo(t *testing.T) {
	got := InteractiveLaunch("qwen", "/w", true)
	if !strings.Contains(got, "--approval-mode yolo") {
		t.Fatalf("InteractiveLaunch(qwen) = %q", got)
	}
	if strings.Count(InteractiveLaunch("qwen --approval-mode yolo", "/w", true), "--approval-mode") != 1 {
		t.Fatal("the approval flag must not repeat")
	}
}
