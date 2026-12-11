package aimanskill

// Acceptance tests for the shared-memory design (piece M3). Do not edit.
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
		"aiman context find", // the ranked mid-task lookup
		"mid-task",           // when to use it
		"shared memory",      // what backs it
		"aiman context put",  // a durable fact
		".aiman_memory.md",   // what arrives by itself
		"session start",      // when it arrives
		"compact",            // and after compaction
		"any other memory",   // no other memory MCP server or tool
		"~/.aiman/memory",    // the key directory
		"Never read",         // never read it
		"aiman memory",       // the CLI ...
		"operator",           // ... is the operator's
	} {
		if !strings.Contains(s, want) {
			t.Errorf("Shared context section lacks %q:\n%s", want, s)
		}
	}
	if !strings.Contains(strings.ToLower(s), "hindsight") {
		t.Errorf("Shared context section does not rule out calling Hindsight:\n%s", s)
	}
	for _, stale := range []string{
		"Session create injects a pack of abstracts into `.aiman_context.md`.",
	} {
		if strings.Contains(s, stale) {
			t.Errorf("Shared context section keeps the stale claim %q", stale)
		}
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
