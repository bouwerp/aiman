package skills

import (
	"context"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

func TestFreehandPrepareUsesLauncher(t *testing.T) {
	cfg := &config.Config{AgentDefaults: map[string]config.AgentDefaults{
		"freehand": {Model: "claude-sonnet-5-5"},
	}}
	remote := newMockRemote()
	agent := domain.Agent{Name: "FreeHand", Command: "freehand"}
	ps, err := NewEngine(cfg).PrepareSession(context.Background(), remote, "/home/user/code/repo", agent, nil, false, nil, nil, domain.QualityKit{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(ps.Command, agenthook.FreehandLauncher) {
		t.Fatalf("command must start with the launcher: %q", ps.Command)
	}
	if !strings.Contains(ps.Command, "--model claude-sonnet-5-5") {
		t.Fatalf("model missing: %q", ps.Command)
	}
	if strings.Contains(ps.Command, "--resume") {
		t.Fatalf("a fresh launch must not resume: %q", ps.Command)
	}
	got, ok := remote.writtenFiles["/home/user/.aiman/hooks/freehand-launch.sh"]
	if !ok || string(got) != agenthook.FreehandLaunchScript {
		t.Fatal("launcher not installed on the remote")
	}
	chmod := false
	for _, c := range remote.cmds {
		if strings.HasPrefix(c, "chmod 700 ") && strings.Contains(c, "freehand-launch.sh") {
			chmod = true
		}
	}
	if !chmod {
		t.Fatalf("launcher not made executable: %v", remote.cmds)
	}
}

func TestFreehandReviveUsesLauncher(t *testing.T) {
	for _, in := range []string{"freehand", agenthook.FreehandLauncher} {
		got := InteractiveLaunch(in, "/w", true)
		if !strings.HasPrefix(got, agenthook.FreehandLauncher) {
			t.Errorf("InteractiveLaunch(%q) = %q", in, got)
		}
	}
	cmd := WithLaunchModel(InteractiveLaunch("freehand", "/w", true), "freehand", "claude-opus-5-5", "")
	resumed := agenthook.WithResume(cmd, "abc")
	want := agenthook.FreehandLauncher + " --resume abc --model claude-opus-5-5"
	if resumed != want {
		t.Errorf("resume = %q, want %q", resumed, want)
	}
}
