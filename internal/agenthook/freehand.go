package agenthook

import (
	"os"
	"os/exec"
	"path/filepath"
)

const freehandReporterName = "freehand-report.sh"

// freehandReporterScript forwards a FreeHand hook payload to serve. FreeHand
// runs hooks with their output captured, and pre_bash blocks the command
// until the hook exits (timeout_s 2), so a child holding the pipe would run
// into the timeout. The script stamps vendor, source and a monotonic seq,
// hands the report to aiman from a background group with every descriptor
// redirected, and exits 0 at once. seq is milliseconds (below 2^53), bumped
// past the last one sent so two hooks in the same millisecond stay ordered.
const freehandReporterScript = `#!/bin/sh
[ "${AIMAN_ENV:-}" = 1 ] || exit 0
[ -n "${AIMAN_ID:-}" ] || exit 0
bin="${AIMAN_BIN_PATH:-}"
if [ -z "$bin" ] || [ ! -x "$bin" ]; then
  if command -v aiman >/dev/null 2>&1; then
    bin=aiman
  elif [ -x "$HOME/.local/bin/aiman" ]; then
    bin="$HOME/.local/bin/aiman"
  else
    exit 0
  fi
fi
body=$(cat)
case "$body" in
  "{"*) ;;
  *) exit 0 ;;
esac
rest=${body#\{}
seqfile="$HOME/.aiman/hooks/.freehand-seq"
now=$(date +%s%3N 2>/dev/null)
case "$now" in
  ''|*[!0-9]*) now=$(( $(date +%s) * 1000 )) ;;
esac
last=$(cat "$seqfile" 2>/dev/null)
case "$last" in
  ''|*[!0-9]*) last=0 ;;
esac
[ "$now" -gt "$last" ] || now=$((last + 1))
printf '%s' "$now" > "$seqfile" 2>/dev/null
sep=,
case "$rest" in
  "}"*) sep= ;;
esac
{
  printf '{"vendor":"freehand","source":"lifecycle","seq":%s%s%s' "$now" "$sep" "$rest" | "$bin" session report-agent-session --from-stdin
} >/dev/null 2>&1 </dev/null &
exit 0
`

// FreehandReporterPath is the reporter script under home.
func FreehandReporterPath(home string) string {
	return filepath.Join(home, ".aiman", "hooks", freehandReporterName)
}

// freehandPresent reports FreeHand on the host: its binary on PATH or its
// config directory.
func freehandPresent(home string) bool {
	if _, err := exec.LookPath("freehand"); err == nil {
		return true
	}
	return isDir(filepath.Join(home, ".freehand"))
}

// freehandHookTimeouts are timeout_s per event; pre_bash blocks the command.
var freehandHookTimeouts = []struct {
	event   string
	timeout float64
}{
	{"on_session_start", 5},
	{"pre_bash", 2},
	{"post_turn", 5},
}

// ensureFreehand installs the reporter and launcher and merges the reporter
// into ~/.freehand/config.json. A config that does not parse is never
// rewritten: FreeHand will not start with one.
func ensureFreehand(home string) (InstallResult, error) {
	if !freehandPresent(home) {
		return InstallResult{}, nil
	}
	if _, err := WriteFreehandLauncher(home); err != nil {
		return InstallResult{}, err
	}
	if _, err := ensureHookScript(FreehandReporterPath(home), freehandReporterScript); err != nil {
		return InstallResult{}, err
	}
	if err := os.MkdirAll(filepath.Join(home, ".freehand"), 0o700); err != nil {
		return InstallResult{}, err
	}
	command := FreehandReporterPath(home)
	return upsertJSONFile(filepath.Join(home, ".freehand", "config.json"), func(root map[string]any) bool {
		if root == nil {
			return false
		}
		hooks, exists := root["hooks"].(map[string]any)
		if !exists {
			if _, bad := root["hooks"]; bad {
				return false
			}
			hooks = map[string]any{}
		}
		changed := false
		for _, h := range freehandHookTimeouts {
			if upsertFreehandHook(hooks, h.event, command, h.timeout) {
				changed = true
			}
		}
		if changed {
			root["hooks"] = hooks
		}
		return changed
	})
}

// upsertFreehandHook adds or refreshes our entry for event. FreeHand accepts a
// string, an object or a list of those; an existing value keeps its form and
// becomes a list only to hold ours beside it.
func upsertFreehandHook(hooks map[string]any, event, command string, timeout float64) bool {
	want := map[string]any{"command": command, "timeout_s": timeout}
	cur, ok := hooks[event]
	if !ok || cur == nil {
		hooks[event] = []any{want}
		return true
	}
	var list []any
	switch t := cur.(type) {
	case []any:
		list = t
	case string, map[string]any:
		list = []any{t}
	default:
		return false
	}
	for i, e := range list {
		if m, ok := e.(map[string]any); ok {
			if c, _ := m["command"].(string); hasMarker(c, command) {
				if c == command && m["timeout_s"] == timeout {
					return false
				}
				m["command"] = command
				m["timeout_s"] = timeout
				list[i] = m
				hooks[event] = list
				return true
			}
		}
		if s, ok := e.(string); ok && hasMarker(s, command) {
			list[i] = want
			hooks[event] = list
			return true
		}
	}
	hooks[event] = append(list, want)
	return true
}
