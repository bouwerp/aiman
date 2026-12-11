package usecase

// Acceptance tests for the serve-revive design (piece P2). Do not edit.
//
// Contract assumed:
//
//	type ReviveLaunch struct {
//		Command        string // agent command with model flags and the resume flag
//		ResumeIDSource string // ResumeFromSidecar or ResumeFromStored
//	}
//	const ResumeFromSidecar = "sidecar"
//	const ResumeFromStored  = "stored"
//	var ErrReviveNeedsRestart error // no native id anywhere
//	func ReviveCommand(s domain.Session, sidecarID string, opts ReviveOptions) (ReviveLaunch, error)
//
// ReviveCommand is pure: it runs nothing. RevivePTYSession and serve's revive
// both build their command with it.

import (
	"errors"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

func reviveRow(agent, stored string) domain.Session {
	return domain.Session{
		ID: "rv-1", AgentName: agent, AgentSessionID: stored,
		WorkingDirectory: "/w/rv-1", Backend: domain.BackendPTY,
	}
}

func TestReviveCommandClaudeStoredID(t *testing.T) {
	got, err := ReviveCommand(reviveRow("claude", "stored-1"), "", ReviveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Command, "--resume stored-1") {
		t.Fatalf("command = %q, want --resume stored-1", got.Command)
	}
	if !strings.Contains(got.Command, "claude") {
		t.Fatalf("command = %q, want the claude binary", got.Command)
	}
	if got.ResumeIDSource != ResumeFromStored {
		t.Fatalf("source = %q, want %q", got.ResumeIDSource, ResumeFromStored)
	}
}

func TestReviveCommandSidecarWins(t *testing.T) {
	got, err := ReviveCommand(reviveRow("claude", "stored-1"), "side-1", ReviveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Command, "--resume side-1") || strings.Contains(got.Command, "stored-1") {
		t.Fatalf("command = %q, want the sidecar id only", got.Command)
	}
	if got.ResumeIDSource != ResumeFromSidecar {
		t.Fatalf("source = %q, want %q", got.ResumeIDSource, ResumeFromSidecar)
	}
}

func TestReviveCommandSidecarWithoutStored(t *testing.T) {
	got, err := ReviveCommand(reviveRow("claude", ""), "side-2", ReviveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Command, "--resume side-2") || got.ResumeIDSource != ResumeFromSidecar {
		t.Fatalf("got %+v", got)
	}
}

func TestReviveCommandResumeFlagPerAgent(t *testing.T) {
	for _, c := range []struct {
		agent, want, notWant string
	}{
		{"codex", "resume cx-1", "--resume"},
		{"Codex CLI", "resume cx-1", "--resume"},
		{"pi", "--session cx-1", "--resume"},
		{"claude", "--resume cx-1", ""},
	} {
		got, err := ReviveCommand(reviveRow(c.agent, "cx-1"), "", ReviveOptions{})
		if err != nil {
			t.Fatalf("%s: %v", c.agent, err)
		}
		if !strings.Contains(got.Command, c.want) {
			t.Errorf("%s: command = %q, want %q", c.agent, got.Command, c.want)
		}
		if c.notWant != "" && strings.Contains(got.Command, c.notWant) {
			t.Errorf("%s: command = %q must not hold %q", c.agent, got.Command, c.notWant)
		}
		if strings.Contains(got.Command, "CLI") {
			t.Errorf("%s: command = %q uses the display name, not the binary", c.agent, got.Command)
		}
	}
}

func TestReviveCommandKeepsLaunchModel(t *testing.T) {
	row := reviveRow("claude", "stored-1")
	row.LaunchModel = "opus"
	got, err := ReviveCommand(row, "", ReviveOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got.Command, "--model") || !strings.Contains(got.Command, "opus") {
		t.Fatalf("command = %q, want the launch model", got.Command)
	}
	if !strings.Contains(got.Command, "--resume stored-1") {
		t.Fatalf("command = %q, want the resume flag too", got.Command)
	}
}

func TestReviveCommandNoIDNeedsRestart(t *testing.T) {
	_, err := ReviveCommand(reviveRow("claude", ""), "", ReviveOptions{})
	if !errors.Is(err, ErrReviveNeedsRestart) {
		t.Fatalf("err = %v, want ErrReviveNeedsRestart", err)
	}
}

func TestReviveCommandNoAgentIsAnError(t *testing.T) {
	if _, err := ReviveCommand(reviveRow("", "stored-1"), "", ReviveOptions{}); err == nil {
		t.Fatal("a row with no agent built a command")
	}
}
