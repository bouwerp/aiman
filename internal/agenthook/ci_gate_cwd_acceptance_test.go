//go:build acceptance_ra2

// Acceptance tests for repo-attach P2 (docs/specs/repo-attach.md §3.1). Do not edit: the piece's child must make them pass.

package agenthook

import (
	"encoding/json"
	"testing"
)

func TestAttachedGateHookReadsCwd(t *testing.T) {
	b, _ := json.Marshal(map[string]any{
		"tool_name":  "Bash",
		"cwd":        "/r/b@host-tab",
		"tool_input": map[string]any{"command": "git push"},
	})
	q, ok := GateQuestionFor(b)
	if !ok || q.Kind != "push" || q.Cwd != "/r/b@host-tab" {
		t.Fatalf("question = %+v ok %v, want a push with cwd /r/b@host-tab", q, ok)
	}
	q, ok = GateQuestionFor(hookPayload("git push"))
	if !ok || q.Cwd != "" {
		t.Fatalf("no cwd in the payload: %+v", q)
	}
	if q, _ := GateQuestionForCommand("git push"); q.Cwd != "" {
		t.Fatalf("GateQuestionForCommand set cwd: %+v", q)
	}
}
