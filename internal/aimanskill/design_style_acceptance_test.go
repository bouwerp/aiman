package aimanskill

import (
	"fmt"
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
	for _, want := range []string{"sequenceDiagram", "stateDiagram-v2", "| # | Decision | From |", "## Explain it back", "## Breakdown",
		`<svg class="d"`, `class="mk"`, `<ol class="notes">`, `<div class="legend">`, `class="chip`, `<figure class="kit-chart">`, "**Rev:**", "## Numbers"} {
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
			!strings.HasPrefix(trim, "-") && !strings.HasPrefix(trim, ">") && !strings.HasPrefix(trim, "<") && !strings.HasPrefix(trim, "1.") &&
			!strings.HasPrefix(trim, "{") && !strings.HasPrefix(trim, "\"") && !strings.HasPrefix(trim, "]")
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
	for _, want := range []string{"terse", "figure", "table", "page style", "graph", "marker"} {
		if !strings.Contains(sec, want) {
			t.Errorf("Design first section lacks %q", want)
		}
	}
}

// The Page style section states rules R1-R11 and the graph rule, and shows
// the kit-chart block an agent copies.
func TestSkillPageStyle(t *testing.T) {
	b, err := os.ReadFile("SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i := strings.Index(s, "### Page style")
	if i < 0 {
		t.Fatal("SKILL.md has no Page style section")
	}
	j := strings.Index(s[i:], "\n## ")
	sec := s[i : i+j]
	for n := 1; n <= 11; n++ {
		if !strings.Contains(sec, fmt.Sprintf("**R%d ", n)) {
			t.Errorf("Page style lacks rule R%d", n)
		}
	}
	for _, want := range []string{"A table may follow the graph; it never replaces it", `<figure class="kit-chart">`, "kit/testdata/style.html", "%% series:", "ASD-STE100", `class="chip`, `<ol class="notes">`} {
		if !strings.Contains(sec, want) {
			t.Errorf("Page style lacks %q", want)
		}
	}
}
