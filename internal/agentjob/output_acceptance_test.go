//go:build acceptance_fs1

// Acceptance tests for feed-stats P1 (docs/specs/feed-stats.md §2.1). Do not edit: the piece's child must make them pass.

package agentjob_test

import (
	"context"
	"slices"
	"testing"

	"github.com/bouwerp/aiman/internal/agentjob"
)

// The JSON output format swaps Claude's text flag and adds Codex's --json;
// the text format is today's argv byte for byte.
func TestFeedJobUsageOutputArgv(t *testing.T) {
	for _, mode := range []string{"oauth_copy", "api_key"} {
		cred := agentjob.Credential{Mode: mode}
		for _, agent := range []string{"claude", "codex"} {
			plain, _, err := agentjob.Entrypoint(agent, "m1", cred)
			if err != nil {
				t.Fatal(err)
			}
			text, _, err := agentjob.EntrypointOutput(agent, "m1", cred, agentjob.OutputText)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(plain, text) {
				t.Errorf("%s/%s text argv %q differs from Entrypoint %q", agent, mode, text, plain)
			}
		}
		claude, _, err := agentjob.EntrypointOutput("claude", "m1", cred, agentjob.OutputJSON)
		if err != nil {
			t.Fatal(err)
		}
		if !containsRun(claude, []string{"--output-format", "json"}) || containsRun(claude, []string{"--output-format", "text"}) {
			t.Errorf("claude json argv = %q, want --output-format json only", claude)
		}
		plainClaude, _, _ := agentjob.Entrypoint("claude", "m1", cred)
		if len(claude) != len(plainClaude) {
			t.Errorf("claude json argv %q changes more than the output flag of %q", claude, plainClaude)
		}
		codex, _, err := agentjob.EntrypointOutput("codex", "m1", cred, agentjob.OutputJSON)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(codex, "--json") || codex[len(codex)-1] != "-" {
			t.Errorf("codex json argv = %q, want --json and stdin last", codex)
		}
	}
	if _, _, err := agentjob.EntrypointOutput("claude", "", agentjob.Credential{}, "yaml"); err == nil {
		t.Error("an unknown output format was accepted")
	}
}

// Run passes Job.Output to the container's entrypoint.
func TestFeedJobUsageRunUsesJobOutput(t *testing.T) {
	h := newJobHost(t)
	j := newJob(t, "claude", "opus")
	j.Output = agentjob.OutputJSON
	if _, err := agentjob.Run(context.Background(), h.opts, j); err != nil {
		t.Fatal(err)
	}
	j2 := newJob(t, "claude", "opus")
	if _, err := agentjob.Run(context.Background(), h.opts, j2); err != nil {
		t.Fatal(err)
	}
	if len(h.runner.runs) != 2 {
		t.Fatalf("runs = %d, want 2", len(h.runner.runs))
	}
	if !containsRun(h.runner.runs[0].Entrypoint, []string{"--output-format", "json"}) {
		t.Errorf("json job entrypoint = %q", h.runner.runs[0].Entrypoint)
	}
	if !containsRun(h.runner.runs[1].Entrypoint, []string{"--output-format", "text"}) {
		t.Errorf("text job entrypoint = %q, want the image review's text output", h.runner.runs[1].Entrypoint)
	}
}
