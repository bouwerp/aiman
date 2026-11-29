package aimanskill

import (
	"os"
	"strings"
	"testing"
)

// The design template and the skill's Design first section ask for a terse,
// diagram-led page: tables and rich Mermaid with one-line captions.
func TestDesignTemplateIsDiagramLed(t *testing.T) {
	b, err := os.ReadFile(TemplateName)
	if err != nil {
		t.Fatal(err)
	}
	tpl := string(b)
	for _, want := range []string{"sequenceDiagram", "stateDiagram-v2", "| # | Decision | From |", "## Explain it back", "## Breakdown"} {
		if !strings.Contains(tpl, want) {
			t.Errorf("design template lacks %q", want)
		}
	}
	// No prose paragraph runs longer than two lines outside code fences.
	inFence, run := false, 0
	for i, line := range strings.Split(tpl, "\n") {
		trim := strings.TrimSpace(line)
		if strings.HasPrefix(trim, "```") {
			inFence = !inFence
			run = 0
			continue
		}
		prose := !inFence && trim != "" && !strings.HasPrefix(trim, "|") && !strings.HasPrefix(trim, "#") &&
			!strings.HasPrefix(trim, "-") && !strings.HasPrefix(trim, ">") && !strings.HasPrefix(trim, "<!--") && !strings.HasPrefix(trim, "1.")
		if prose {
			run++
			if run > 2 {
				t.Errorf("line %d: prose paragraph longer than two lines", i+1)
			}
		} else {
			run = 0
		}
	}
}

func TestSkillDesignFirstAsksForTerseDiagrams(t *testing.T) {
	b, err := os.ReadFile("SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i := strings.Index(s, "## Design first")
	j := strings.Index(s[i+1:], "\n## ")
	sec := strings.ToLower(s[i : i+1+j])
	for _, want := range []string{"terse", "diagram", "table"} {
		if !strings.Contains(sec, want) {
			t.Errorf("Design first section lacks %q", want)
		}
	}
}
