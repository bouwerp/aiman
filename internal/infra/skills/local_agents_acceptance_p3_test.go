//go:build acceptance_p3

package skills

import (
	"context"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// Acceptance tests for docs/specs/local-agents.md §4 (piece P3). Do not edit.

func TestP3PrepareOpenCodeUsesLauncher(t *testing.T) {
	cfg := &config.Config{AgentDefaults: map[string]config.AgentDefaults{
		"opencode": {Model: "aiman-p4/Qwen3.6-35B"},
	}}
	agent := domain.Agent{Name: "OpenCode", Command: "opencode"}
	ps, err := NewEngine(cfg).PrepareSession(context.Background(), newMockRemote(), "/home/user/code/repo", agent, nil, false, nil, nil, domain.QualityKit{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ps.Command, agenthook.OpenCodeLauncher) {
		t.Fatalf("command must start with the launcher: %q", ps.Command)
	}
	if !strings.Contains(ps.Command, "--model aiman-p4/Qwen3.6-35B") {
		t.Fatalf("model missing: %q", ps.Command)
	}
	if strings.Contains(ps.Command, "--session") {
		t.Fatalf("a fresh launch must not name a session: %q", ps.Command)
	}
}

func TestP3OpenCodeReviveUsesLauncher(t *testing.T) {
	for _, in := range []string{"opencode", agenthook.OpenCodeLauncher} {
		got := InteractiveLaunch(in, "/w", true)
		if !strings.HasPrefix(got, agenthook.OpenCodeLauncher) {
			t.Errorf("InteractiveLaunch(%q) = %q", in, got)
		}
	}
	resumed := agenthook.WithResume(InteractiveLaunch("opencode", "/w", true), "ses_9")
	if !strings.Contains(resumed, "--session ses_9") || !strings.HasPrefix(resumed, agenthook.OpenCodeLauncher) {
		t.Errorf("resume = %q", resumed)
	}
}
