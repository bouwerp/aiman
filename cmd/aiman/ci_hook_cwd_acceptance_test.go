//go:build acceptance_ra2

// Acceptance tests for repo-attach P2 (docs/specs/repo-attach.md §3.1). Do not edit: the piece's child must make them pass.

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// The hook passes the payload's cwd to ci.gate, so a bare command is judged
// for the repository it runs in.
func TestAttachedGateHookSendsCwd(t *testing.T) {
	b, _ := json.Marshal(map[string]any{
		"tool_name":  "Bash",
		"cwd":        "/r/b@host-tab",
		"tool_input": map[string]any{"command": "git push"},
	})
	var calls []gateCall
	var stderr bytes.Buffer
	code := ciGateHook(strings.NewReader(string(b)), hookEnv(map[string]string{"AIMAN_ID": "s1"}),
		gateCaller(`{"type":"ci_gate","allow":true}`, nil, &calls), &stderr)
	if code != 0 || len(calls) != 1 {
		t.Fatalf("exit %d calls %+v (%s)", code, calls, stderr.String())
	}
	if calls[0].params["cwd"] != "/r/b@host-tab" {
		t.Fatalf("params %v, want cwd /r/b@host-tab", calls[0].params)
	}

	calls = nil
	code = ciGateHook(strings.NewReader(claudePayload("git push")), hookEnv(map[string]string{"AIMAN_ID": "s1"}),
		gateCaller(`{"type":"ci_gate","allow":true}`, nil, &calls), &stderr)
	if code != 0 || len(calls) != 1 {
		t.Fatalf("exit %d calls %+v", code, calls)
	}
	if _, ok := calls[0].params["cwd"]; ok {
		t.Fatalf("params %v, want no cwd when the payload has none", calls[0].params)
	}
}
