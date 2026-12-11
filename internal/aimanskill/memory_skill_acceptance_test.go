package aimanskill

// Shared-memory skill tests (piece M3), updated for memory-notes P3.
//
// Spec: docs/specs/shared-memory.md section 6 (M3). The skill's
// `## Shared context` section is rewritten for shared memory; there is no
// separate memory section. Agents keep `aiman context`.

import (
	"strings"
	"testing"
)

func TestMemorySkillSharedContextRules(t *testing.T) {
	s := section(t, "## Shared context")
	for _, want := range []string{
		"aiman context find",        // the ranked mid-task lookup
		"mid-task",                  // when to use it
		"aiman context put",         // a durable lesson
		"Do not save",               // what not to save
		"aiman context vote up",     // feedback on a note
		".aiman_memory.md",          // what arrives by itself
		"session start",             // when it arrives
		"compact",                   // and after compaction
		"--group",                   // groups still scope notes
		"There is no file fallback", // serve down is an error
		"serve_unreachable",
		"~/.aiman/context", // never touch the files
	} {
		if !strings.Contains(s, want) {
			t.Errorf("Shared context section lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(strings.ToLower(s), "hindsight") {
		t.Errorf("Shared context section still names Hindsight:\n%s", s)
	}
}

func TestMemorySkillHasNoSecondMemorySection(t *testing.T) {
	if strings.Contains(Text, "\n## Memory\n") {
		t.Fatal("skill has a separate ## Memory section; the rules live in ## Shared context")
	}
	if strings.Count(Text, "\n## Shared context\n") != 1 {
		t.Fatal("skill must have exactly one ## Shared context section")
	}
}

// TestMemorySkillNoPerPromptRecall: the skill does not tell the agent to run
// a memory lookup before every prompt; recall arrives at start and after a
// compact, and find is for mid-task questions.
func TestMemorySkillNoPerPromptRecall(t *testing.T) {
	s := strings.ToLower(section(t, "## Shared context"))
	for _, bad := range []string{"before every prompt", "on every prompt"} {
		if strings.Contains(s, bad) {
			t.Errorf("Shared context section says %q", bad)
		}
	}
}
