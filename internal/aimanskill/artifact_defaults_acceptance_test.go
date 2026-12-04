// Acceptance tests for docs/specs/ART-STYLE.md piece P (default sharing). Do not edit.

package aimanskill

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// section returns text from the line starting with start up to the next line
// starting with "## " (or the end).
func artifactDefaultsSection(t *testing.T, text, start string) string {
	t.Helper()
	i := strings.Index(text, start)
	if i < 0 {
		t.Fatalf("no %q", start)
	}
	rest := text[i+len(start):]
	if j := strings.Index(rest, "\n## "); j >= 0 {
		rest = rest[:j]
	}
	return rest
}

func TestArtifactDefaultsSkillText(t *testing.T) {
	sec := artifactDefaultsSection(t, Text, "\n## Artifacts\n")
	checks := []struct {
		what string
		re   string
	}{
		{"a new page starts shared with the host defaults", `(?is)new (page|artifact)[^.]*shared[^.]*default`},
		{"--private keeps a page owners-only", "--private"},
		{"aiman artifact share widens one page", "aiman artifact share"},
		{"Access admits only setup's viewers", `(?is)only[^.]*viewers[^.]*setup`},
	}
	for _, c := range checks {
		if !regexp.MustCompile(c.re).MatchString(sec) {
			t.Errorf("SKILL.md ## Artifacts must say: %s (%s)", c.what, c.re)
		}
	}
}

func TestArtifactDefaultsAgentsText(t *testing.T) {
	b, err := os.ReadFile("../../AGENTS.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	i := strings.Index(text, "\nArtifacts (`internal/artifact`")
	j := strings.Index(text, "\nArtifact Worker and kit")
	if i < 0 || j < i {
		t.Fatal("AGENTS.md Artifacts paragraphs not found")
	}
	sec := text[i:j]
	for _, want := range []string{"artifact.defaults_set", "artifact.defaults", "share_emails", "share_domains", "share_design_pages", "--private"} {
		if !strings.Contains(sec, want) {
			t.Errorf("AGENTS.md Artifacts text lacks %q", want)
		}
	}
}
