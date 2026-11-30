//go:build acceptance_p1

package agentupdate

import "testing"

// Acceptance tests for docs/specs/local-agents.md §1 (piece P1). Do not edit.

func TestP1CatalogQwenAndOpenCode(t *testing.T) {
	q, ok := Lookup("qwen")
	if !ok {
		t.Fatal("qwen missing from the catalog")
	}
	if q.Package != "@qwen-code/qwen-code" || q.Latest.Kind != LatestNPM || q.Latest.Package != "@qwen-code/qwen-code" {
		t.Errorf("qwen entry = %+v", q)
	}
	if got := q.Update.String(); got != "npm install -g @qwen-code/qwen-code@latest" {
		t.Errorf("qwen update = %q", got)
	}
	o, ok := Lookup("opencode")
	if !ok {
		t.Fatal("opencode missing from the catalog")
	}
	if o.Package != "@opencode/cli" || o.Latest.Kind != LatestNPM || o.Latest.Package != "@opencode/cli" {
		t.Errorf("opencode entry = %+v", o)
	}
	if got := o.Update.String(); got != "npm install -g @opencode/cli@latest" {
		t.Errorf("opencode update = %q", got)
	}
	if o.GuardEnv["AIMAN_OPENCODE_NO_UPDATE"] != "1" {
		t.Errorf("opencode guard env = %v", o.GuardEnv)
	}
}
