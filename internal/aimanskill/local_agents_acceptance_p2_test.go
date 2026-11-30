//go:build acceptance_p2

package aimanskill

import (
	"path/filepath"
	"slices"
	"testing"
)

// Acceptance tests for docs/specs/local-agents.md §3 (piece P2). Do not edit.

func TestP2QwenSkillDirs(t *testing.T) {
	if !slices.Contains(UserSkillDirs("/h", "aiman"), filepath.Join("/h", ".qwen", "skills", "aiman")) {
		t.Errorf("user dirs = %v", UserSkillDirs("/h", "aiman"))
	}
	if !slices.Contains(ProjectSkillDirs("/w", "aiman"), "/w/.qwen/skills/aiman") {
		t.Errorf("project dirs = %v", ProjectSkillDirs("/w", "aiman"))
	}
}
