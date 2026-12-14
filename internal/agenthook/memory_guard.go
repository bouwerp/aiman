package agenthook

import "path/filepath"

// MemoryGuardMarker identifies the generated memory guard script.
const MemoryGuardMarker = "memory-guard.sh"

// memoryGuardMatcher is the one PreToolUse matcher the guard runs under: the
// tools that can read or write a note file.
const memoryGuardMatcher = "Bash|Write|Edit"

func memoryGuardPath(home string) string {
	return filepath.Join(home, ".aiman", "hooks", MemoryGuardMarker)
}

// memoryGuardScript refuses, inside an Aiman session, a Bash command or a
// Write or Edit input that names ~/.aiman/context (exit 2, the reason on
// stderr for the agent). It decides by tool_name. It is a reminder, not a
// control.
const memoryGuardScript = `#!/bin/sh
[ "${AIMAN_ENV:-}" = 1 ] || exit 0
input=$(cat)
tool=$(printf '%s' "$input" | sed -n 's/.*"tool_name"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' | head -n 1)
case "$tool" in
Bash|Write|Edit)
  case "$input" in
  *.aiman/context*) ;;
  *) exit 0 ;;
  esac
  ;;
*) exit 0 ;;
esac
echo "In an Aiman session, notes live in serve, not in files. Use aiman context find <words> to look one up and aiman context put --type T --title X to save one. Do not read or write ~/.aiman/context." >&2
exit 2
`

// upsertMemoryGuardHooks leaves exactly one memory guard group in the
// PreToolUse list, with the Bash|Write|Edit matcher and only the script. Any
// other group whose command has the marker (an older matcher, a duplicate)
// goes; groups without the marker stay as they are. It reports whether it
// changed anything.
func upsertMemoryGuardHooks(root map[string]any, command string) bool {
	hooks, ok := root["hooks"].(map[string]any)
	if !ok {
		hooks = map[string]any{}
		root["hooks"] = hooks
	}
	groups, _ := hooks["PreToolUse"].([]any)
	have := false
	changed := false
	out := make([]any, 0, len(groups)+1)
	for _, g := range groups {
		group, isMap := g.(map[string]any)
		if !isMap || !commandHasMarker(group, MemoryGuardMarker) {
			out = append(out, g)
			continue
		}
		m, _ := group["matcher"].(string)
		if m != memoryGuardMatcher || have || !isSingleMarkedCommand(group, command) {
			changed = true
			continue
		}
		have = true
		out = append(out, g)
	}
	if !have {
		out = append(out, map[string]any{
			"matcher": memoryGuardMatcher,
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
