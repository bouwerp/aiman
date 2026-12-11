package agenthook

import "path/filepath"

// MemoryGuardMarker identifies the generated memory guard script.
const MemoryGuardMarker = "memory-guard.sh"

// The two PreToolUse matchers the guard runs under: Hindsight MCP tools, and
// Bash (for commands that name the engine's key directory or address).
const (
	memoryGuardMCPMatcher  = "mcp__.*[Hh]indsight.*"
	memoryGuardBashMatcher = "Bash"
)

func memoryGuardPath(home string) string {
	return filepath.Join(home, ".aiman", "hooks", MemoryGuardMarker)
}

// memoryGuardScript refuses, inside an Aiman session, a Hindsight MCP tool and
// a Bash command that names the engine's key directory or default address
// (exit 2, the reason on stderr for the agent). It decides by tool_name, so a
// command that only mentions the word Hindsight passes. It is a reminder, not
// a control: a host with another memory.port is not covered.
const memoryGuardScript = `#!/bin/sh
[ "${AIMAN_ENV:-}" = 1 ] || exit 0
input=$(cat)
tool=$(printf '%s' "$input" | sed -n 's/.*"tool_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)
case "$tool" in
mcp__*[Hh]indsight*) ;;
Bash)
  case "$input" in
  *.aiman/memory*|*127.0.0.1:18888*|*localhost:18888*) ;;
  *) exit 0 ;;
  esac
  ;;
*) exit 0 ;;
esac
echo "In an Aiman session, use aiman context find for memory lookups and aiman context put to record a fact. Do not call Hindsight, read ~/.aiman/memory or use the memory engine's address." >&2
exit 2
`

// upsertMemoryGuardHooks leaves exactly two memory guard groups in the
// PreToolUse list, one per matcher, each holding only the script. Any other
// group whose command has the marker (a stale matcher, a duplicate) goes;
// groups without the marker stay as they are. It reports whether it changed
// anything.
func upsertMemoryGuardHooks(root map[string]any, command string) bool {
	hooks, ok := root["hooks"].(map[string]any)
	if !ok {
		hooks = map[string]any{}
		root["hooks"] = hooks
	}
	groups, _ := hooks["PreToolUse"].([]any)
	want := map[string]bool{memoryGuardMCPMatcher: false, memoryGuardBashMatcher: false}
	changed := false
	out := make([]any, 0, len(groups)+2)
	for _, g := range groups {
		group, isMap := g.(map[string]any)
		if !isMap || !commandHasMarker(group, MemoryGuardMarker) {
			out = append(out, g)
			continue
		}
		m, _ := group["matcher"].(string)
		seen, known := want[m]
		if !known || seen || !isSingleMarkedCommand(group, command) {
			changed = true
			continue
		}
		want[m] = true
		out = append(out, g)
	}
	for _, m := range []string{memoryGuardMCPMatcher, memoryGuardBashMatcher} {
		if want[m] {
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

// isSingleMarkedCommand reports whether the group holds exactly one hook, the
// guard script at command.
func isSingleMarkedCommand(group map[string]any, command string) bool {
	hs, _ := group["hooks"].([]any)
	if len(hs) != 1 {
		return false
	}
	h, _ := hs[0].(map[string]any)
	c, _ := h["command"].(string)
	return c == command
}
