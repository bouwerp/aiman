// Acceptance tests for docs/specs/CHILD-CARE.md piece D. Do not edit.

package aimanskill

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func TestChildCareSkillText(t *testing.T) {
	checks := []struct {
		what string
		re   string
	}{
		{"the coordinator runs aiman session children", "aiman session children"},
		{"on an [aiman] children: note", `\[aiman\] children:`},
		{"before it reports a piece done", `(?is)aiman session children[^.]*before[^.]*(done|report)`},
		{"aiman ends only a landed child or an orphan helper", `(?is)(landed|tracker)[^.]*(orphan|parent is gone)`},
		{"a guessed finish is cleared by the coordinator or the operator's X", `(?is)finished\?[^.]*\bX\b`},
		{"the coordinator terminates a finished? child whose work is merged", `(?is)finished\?[^.]*merged[^.]*aiman session terminate`},
		{"the coordinator ends no task with a child still running", `(?is)terminate every child you started[^.]*merged or abandoned`},
	}
	for _, c := range checks {
		if !regexp.MustCompile(c.re).MatchString(Text) {
			t.Errorf("SKILL.md must say: %s (%s)", c.what, c.re)
		}
	}
}

func TestChildCareAgentsText(t *testing.T) {
	b, err := os.ReadFile("../../AGENTS.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for _, want := range []string{
		"session.children", "aiman session children", "coordinator.child_care",
		"blocked_after", "stalled_after", "silent_after", "finished_after",
		"child.verdict", "finished_guess", "ChildPass", "docs/specs/CHILD-CARE.md",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("AGENTS.md lacks %q", want)
		}
	}
}
