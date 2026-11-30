//go:build acceptance_p3

package agentupdate

import "testing"

// Acceptance tests for docs/specs/local-agents.md §4 (piece P3). Do not edit.

func TestP3BelowMinMajor(t *testing.T) {
	if StatusNeedsV2 != "needs v2" {
		t.Fatalf("StatusNeedsV2 = %q", StatusNeedsV2)
	}
	cases := []struct {
		agent, version string
		want           bool
	}{
		{"opencode", "1.17.16", true},
		{"opencode", "2.4.3", false},
		{"opencode", "", false},
		{"opencode", "garbage", false},
		{"qwen", "0.29.1", false},
		{"codex", "0.1.0", false},
	}
	for _, c := range cases {
		if got := BelowMinMajor(c.agent, c.version); got != c.want {
			t.Errorf("BelowMinMajor(%q, %q) = %v, want %v", c.agent, c.version, got, c.want)
		}
	}
}
