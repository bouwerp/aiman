//go:build acceptance_p4a

// Acceptance tests for intel-feed P4a (docs/specs/intel-feed.md §7.5). Do not edit: the piece's child must make them pass.

package aimanskill

import (
	"strings"
	"testing"
)

// TestGoogleSkillSection names aiman google in the description an agent sees
// first and gives it a Google section with the commands of §7.4.
func TestGoogleSkillSection(t *testing.T) {
	head, _, _ := strings.Cut(Text, "\n---\n")
	if !strings.Contains(head, "aiman google") {
		t.Fatalf("description does not name aiman google:\n%s", head)
	}
	s := section(t, "## Google")
	for _, want := range []string{"aiman google meet list", "aiman google calendar list", "aiman google drive", "aiman google gmail", "aiman google auth login"} {
		if !strings.Contains(s, want) {
			t.Errorf("Google section missing %q", want)
		}
	}
}
