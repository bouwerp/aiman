package agenthook

import "path/filepath"

// JiraGuardMarker identifies the generated Jira guard script.
const JiraGuardMarker = "jira-guard.sh"

// JiraGuardMCPMatcher matches Claude's Atlassian and Jira MCP tools: the
// Atlassian plugin, the claude.ai connectors and any server named jira. The
// script lets the Confluence tools among them through.
const JiraGuardMCPMatcher = `mcp__.*([Aa]tlassian|[Jj]ira).*`

// jiraGuardBashMatcher is the second group: Bash commands that run acli jira.
const jiraGuardBashMatcher = "Bash"

func jiraGuardPath(home string) string {
	return filepath.Join(home, ".aiman", "hooks", JiraGuardMarker)
}

// jiraGuardScript refuses, inside an Aiman session, an Atlassian or Jira MCP
// tool whose name holds neither confluence nor cql, and a Bash command that
// runs acli jira (exit 2, the reason on stderr for the agent). It decides on
// tool_name for MCP tools and on tool_input.command for Bash, never on other
// input fields. Outside a session it allows all.
const jiraGuardScript = `#!/bin/sh
[ "${AIMAN_ENV:-}" = 1 ] || exit 0
input=$(cat)
tool=$(printf '%s' "$input" | sed -n 's/.*"tool_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)
case "$tool" in
mcp__*[Aa]tlassian*|mcp__*[Jj]ira*)
  case "$(printf '%s' "$tool" | tr '[:upper:]' '[:lower:]')" in
  *confluence*|*cql*) exit 0 ;;
  esac
  ;;
Bash)
  command=$(printf '%s' "$input" | sed -n 's/.*"command"[[:space:]]*:[[:space:]]*"\([^"\\]*\(\\.[^"\\]*\)*\)".*/\1/p' | head -n 1)
  printf '%s' "$command" | grep -Eq '(^|[^A-Za-z0-9_-])acli +jira' || exit 0
  ;;
*) exit 0 ;;
esac
echo "In an Aiman session, use aiman jira for Jira (the aiman skill's Jira section), for example aiman jira issue, aiman jira search, aiman jira comment. Do not use an Atlassian or Jira MCP tool for Jira or run acli jira. If aiman jira cannot do this, tell the operator the command you ran and its error." >&2
exit 2
`

// upsertGuardGroups leaves exactly one PreToolUse group per matcher whose
// command has marker, each holding only the script at command. A marked group
// with a matcher outside the list is given a missing one; anything else marked
// (a duplicate, an extra stale group) goes. Groups without the marker stay as
// they are. It reports whether it changed anything.
func upsertGuardGroups(root map[string]any, marker, command string, matchers ...string) bool {
	hooks, ok := root["hooks"].(map[string]any)
	if !ok {
		hooks = map[string]any{}
		root["hooks"] = hooks
	}
	groups, _ := hooks["PreToolUse"].([]any)
	have := map[string]bool{}
	wanted := map[string]bool{}
	for _, m := range matchers {
		wanted[m] = true
	}
	// Matchers no marked group holds yet, for repairing stale groups in place.
	missing := func() string {
		for _, m := range matchers {
			if !have[m] {
				return m
			}
		}
		return ""
	}
	for _, g := range groups {
		if group, ok := g.(map[string]any); ok && commandHasMarker(group, marker) {
			if m, _ := group["matcher"].(string); wanted[m] {
				have[m] = true
			}
		}
	}
	claimed := map[string]bool{}
	changed := false
	out := make([]any, 0, len(groups)+len(matchers))
	for _, g := range groups {
		group, isMap := g.(map[string]any)
		if !isMap || !commandHasMarker(group, marker) {
			out = append(out, g)
			continue
		}
		m, _ := group["matcher"].(string)
		if !wanted[m] {
			if m = missing(); m == "" {
				changed = true
				continue
			}
			have[m] = true
			changed = true
		} else if claimed[m] {
			changed = true
			continue
		}
		claimed[m] = true
		if group["matcher"] != m || !isSingleMarkedCommand(group, command) {
			changed = true
		}
		out = append(out, map[string]any{
			"matcher": m,
			"hooks":   []any{map[string]any{"type": "command", "command": command}},
		})
	}
	for _, m := range matchers {
		if claimed[m] {
			continue
		}
		out = append(out, map[string]any{
			"matcher": m,
			"hooks":   []any{map[string]any{"type": "command", "command": command}},
		})
		changed = true
	}
	if changed {
		hooks["PreToolUse"] = out
	}
	return changed
}
