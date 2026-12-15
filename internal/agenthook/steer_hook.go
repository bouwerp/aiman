package agenthook

import (
	"encoding/json"
	"fmt"
	"path/filepath"
)

// SteerHookMarker identifies the generated steer hook script and the hook
// groups that run it.
const SteerHookMarker = "steer-hook.sh"

// Steer hook vendors: the name each agent's hook passes to the script.
const (
	SteerVendorClaude  = "claude"
	SteerVendorCodex   = "codex"
	SteerVendorGrok    = "grok"
	SteerVendorCopilot = "copilot"
	SteerVendorAgy     = "agy"
	SteerVendorText    = "text"
)

// steerHookVendors are the agents whose hook channel was shown to put a hook's
// context in front of the model (live check, piece S2). Copilot could not be
// run on the check host and agy never fired its hook, so both stay off until
// a check passes.
var steerHookVendors = []string{SteerVendorClaude, SteerVendorCodex, SteerVendorGrok}

// steerPromptVendors also claim queued notes on UserPromptSubmit, so notes
// held while the operator typed ride along with the next prompt. Codex and
// Grok join after a live check.
var steerPromptVendors = []string{SteerVendorClaude}

func steerPromptEnabled(vendor string) bool {
	for _, v := range steerPromptVendors {
		if v == vendor {
			return true
		}
	}
	return false
}

func steerVendorEnabled(vendor string) bool {
	for _, v := range steerHookVendors {
		if v == vendor {
			return true
		}
	}
	return false
}

func steerHookPath(home string) string {
	return filepath.Join(home, ".aiman", "hooks", SteerHookMarker)
}

// steerHookCommand is the command an agent's hook runs: the script and the
// vendor name it passes to aiman steer claim.
func steerHookCommand(home, vendor string) string {
	return steerHookPath(home) + " " + vendor
}

// steerHookScript lets a working agent take its queued steering notes after a
// tool call. serve keeps a flag file per session while it holds a claimable
// note, so a session with none costs one stat. flock -n lets one of several
// parallel hooks through; the rest exit. It always exits 0 and never blocks
// the tool: a missing serve or aiman means the notes wait for the typed path.
const steerHookScript = `#!/bin/sh
[ "${AIMAN_ENV:-}" = 1 ] || exit 0
[ -n "${AIMAN_ID:-}" ] || exit 0
vendor="${1:-claude}"
[ -e "$HOME/.aiman/steer/pending/$AIMAN_ID" ] || exit 0
if command -v flock >/dev/null 2>&1; then
  mkdir -p "$HOME/.aiman/steer/lock" 2>/dev/null || exit 0
  exec 9>"$HOME/.aiman/steer/lock/$AIMAN_ID" || exit 0
  flock -n 9 || exit 0
fi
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
if command -v timeout >/dev/null 2>&1; then
  timeout 15 "$bin" steer claim --hook "$vendor" || true
else
  "$bin" steer claim --hook "$vendor" || true
fi
exit 0
`

// SteerHookOutput is the stdout a vendor's hook prints to hand text to the
// model. event is the payload's hook_event_name (empty means PostToolUse).
// Empty text gives empty output, so the hook adds nothing.
func SteerHookOutput(vendor, event, text string) ([]byte, error) {
	if event == "" {
		event = "PostToolUse"
	}
	var doc any
	switch vendor {
	case SteerVendorClaude, SteerVendorCodex, SteerVendorGrok:
		doc = map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": event, "additionalContext": text}}
	case SteerVendorCopilot:
		doc = map[string]any{"additionalContext": text}
	case SteerVendorAgy:
		doc = map[string]any{"injectSteps": []any{map[string]any{"systemMessage": map[string]any{"systemMessage": text}}}}
	case SteerVendorText:
		return []byte(text), nil
	default:
		return nil, fmt.Errorf("steer hook: unknown vendor %q", vendor)
	}
	if text == "" {
		return nil, nil
	}
	return json.Marshal(doc)
}

// toggleSteerHook installs or removes the steer group under event.
func toggleSteerHook(root map[string]any, event, vendor, command string, on bool) bool {
	if on && steerVendorEnabled(vendor) {
		return upsertClaudeHook(root, event, command, "", SteerHookMarker)
	}
	return removeEventGroups(root, event, SteerHookMarker)
}

// toggleSteerHooks installs or removes the steer groups of one vendor: the
// tool-call event, plus UserPromptSubmit for vendors in steerPromptVendors.
func toggleSteerHooks(root map[string]any, toolEvent, vendor, command string, on bool) bool {
	changed := toggleSteerHook(root, toolEvent, vendor, command, on)
	if steerPromptEnabled(vendor) {
		if toggleSteerHook(root, "UserPromptSubmit", vendor, command, on) {
			changed = true
		}
	} else if removeEventGroups(root, "UserPromptSubmit", SteerHookMarker) {
		changed = true
	}
	return changed
}

// removeEventGroups drops the groups under hooks[event] that run marker and
// leaves every other group alone.
func removeEventGroups(root map[string]any, event, marker string) bool {
	hooks, ok := root["hooks"].(map[string]any)
	if !ok {
		return false
	}
	groups, _ := hooks[event].([]any)
	kept := make([]any, 0, len(groups))
	for _, g := range groups {
		if !commandHasMarker(g, marker) {
			kept = append(kept, g)
		}
	}
	if len(kept) == len(groups) {
		return false
	}
	if len(kept) == 0 {
		delete(hooks, event)
	} else {
		hooks[event] = kept
	}
	return true
}
