//go:build acceptance_p4a

// Acceptance tests for intel-feed P4a (docs/specs/intel-feed.md §7.5). Do not edit: the piece's child must make them pass.

package skills

import (
	"strings"
	"testing"
)

// TestGoogleFirstLine is the task file guardrail for Google, shaped like
// SlackFirstLine: one list item that routes Google through aiman google.
func TestGoogleFirstLine(t *testing.T) {
	if !strings.HasPrefix(GoogleFirstLine, "- **Google.**") || !strings.HasSuffix(GoogleFirstLine, "\n") || strings.Count(GoogleFirstLine, "\n") != 1 {
		t.Fatalf("GoogleFirstLine = %q", GoogleFirstLine)
	}
	for _, want := range []string{"`aiman google`", "the aiman skill's Google section", "tell the operator"} {
		if !strings.Contains(GoogleFirstLine, want) {
			t.Errorf("GoogleFirstLine missing %q", want)
		}
	}
}
