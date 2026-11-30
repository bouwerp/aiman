//go:build acceptance_p2

package agent

import "testing"

// Acceptance tests for docs/specs/local-agents.md §3 (piece P2). Do not edit.

func TestP2ParseQwenSettingsModels(t *testing.T) {
	got := ParseQwenSettingsModels(`{"modelProviders":{"openai":[{"id":"Qwen3.6-35B","name":"Qwen3.6"},{"id":"user-model"}],"anthropic":[{"id":"claude-x"}]}}`)
	ids := map[string]bool{}
	for _, m := range got {
		ids[m.ID] = true
	}
	for _, want := range []string{"Qwen3.6-35B", "user-model", "claude-x"} {
		if !ids[want] {
			t.Errorf("missing %s in %v", want, got)
		}
	}
	if len(ParseQwenSettingsModels(`not json`)) != 0 {
		t.Error("bad JSON must give no models")
	}
}
