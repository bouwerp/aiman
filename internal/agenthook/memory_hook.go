package agenthook

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
)

// MemoryHookMarker identifies the generated memory hook script and the hook
// groups that run it.
const MemoryHookMarker = "memory-hook.sh"

// Memory hook vendors: the name each agent's hook passes to the script.
const (
	MemoryVendorClaude = "claude"
	MemoryVendorCodex  = "codex"
	MemoryVendorGrok   = "grok"
	MemoryVendorQwen   = "qwen"
	MemoryVendorText   = "text"
)

// memoryHookEvents are the events each hook vendor gets a memory group for.
// Grok has no PreCompact: aiman registers none for it.
var memoryHookEvents = map[string][]string{
	MemoryVendorClaude: {"SessionStart", "PreCompact", "Stop", "SessionEnd"},
	MemoryVendorCodex:  {"SessionStart", "PreCompact", "Stop", "SessionEnd"},
	MemoryVendorQwen:   {"SessionStart", "PreCompact", "Stop", "SessionEnd"},
	MemoryVendorGrok:   {"SessionStart", "Stop", "SessionEnd"},
}

// memoryHookAllEvents is every event a memory group may sit under, so turning
// memory off removes groups a vendor no longer gets too.
var memoryHookAllEvents = []string{"SessionStart", "PreCompact", "Stop", "SessionEnd"}

func memoryHookPath(home string) string {
	return filepath.Join(home, ".aiman", "hooks", MemoryHookMarker)
}

// memoryHookCommand is the command an agent's hook runs for one event.
func memoryHookCommand(home, vendor, event string) string {
	return memoryHookPath(home) + " " + vendor + " " + event
}

// memoryHookScript hands the hook payload to aiman memory hook. It exits 0
// at once outside a session, prints only what aiman prints and always exits 0:
// a memory hook never fails or blocks the agent.
const memoryHookScript = `#!/bin/sh
[ "${AIMAN_ENV:-}" = 1 ] || exit 0
[ -n "${AIMAN_ID:-}" ] || exit 0
vendor="${1:-}"
event="${2:-}"
[ -n "$vendor" ] && [ -n "$event" ] || exit 0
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
  timeout 5 "$bin" memory hook --vendor "$vendor" --event "$event" 2>/dev/null || true
else
  "$bin" memory hook --vendor "$vendor" --event "$event" 2>/dev/null || true
fi
exit 0
`

// MemoryHookOutput is the stdout a vendor's hook prints to hand recalled text
// to the model. Empty text gives empty output.
func MemoryHookOutput(vendor, event, text string) ([]byte, error) {
	switch vendor {
	case MemoryVendorClaude, MemoryVendorCodex, MemoryVendorGrok, MemoryVendorQwen:
	case MemoryVendorText:
		return []byte(text), nil
	default:
		return nil, fmt.Errorf("memory hook: unknown vendor %q", vendor)
	}
	if text == "" {
		return nil, nil
	}
	return json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": event, "additionalContext": text}})
}

// toggleMemoryHooks installs one memory group per event of vendor, matching
// every source, or removes every memory group when off.
func toggleMemoryHooks(root map[string]any, home, vendor string, on bool) bool {
	changed := false
	if !on {
		for _, event := range memoryHookAllEvents {
			if removeEventGroups(root, event, MemoryHookMarker) {
				changed = true
			}
		}
		return changed
	}
	events := memoryHookEvents[vendor]
	for _, event := range memoryHookAllEvents {
		if slices.Contains(events, event) {
			if upsertClaudeHook(root, event, memoryHookCommand(home, vendor, event), "", MemoryHookMarker) {
				changed = true
			}
		} else if removeEventGroups(root, event, MemoryHookMarker) {
			changed = true
		}
	}
	return changed
}

// memoryPluginCore is the JavaScript the Pi extension and the OpenCode plugin
// share to recall and retain shared memory. It expects spawn, fs, os and path
// to be imported by the including source.
//
// memoryHook runs "aiman memory hook --vendor text --event <event>" in a child
// process and resolves with its stdout, "" on any failure. It does nothing
// outside an aiman session or while ~/.aiman/hooks/memory-hook.sh is absent:
// serve keeps that script in step with memory.enabled, so it is the switch.
// memoryRecall delivers a SessionStart recall once, and only text that starts
// with the recall prefix.
const memoryPluginCore = `
const MEMORY_RECALL_PREFIX = "[aiman] memory:";

function memoryOn() {
  if (process.env.AIMAN_ENV !== "1" || !process.env.AIMAN_ID) {
    return false;
  }
  try {
    return fs.existsSync(path.join(process.env.HOME || os.homedir(), ".aiman", "hooks", "memory-hook.sh"));
  } catch {
    return false;
  }
}

function memoryHook(event) {
  return new Promise((resolve) => {
    if (!memoryOn()) {
      resolve("");
      return;
    }
    let out = "";
    let done = false;
    const finish = (text) => {
      if (!done) {
        done = true;
        resolve(text);
      }
    };
    try {
      const bin = process.env.AIMAN_BIN_PATH || "aiman";
      const child = spawn(bin, ["memory", "hook", "--vendor", "text", "--event", event], {
        stdio: ["pipe", "pipe", "ignore"],
      });
      // aiman gives up after 3s; this only bounds a child that hangs anyway.
      const timer = setTimeout(() => {
        try {
          child.kill();
        } catch {
          // Already gone.
        }
        finish("");
      }, 5000);
      timer.unref?.();
      child.stdout?.on("data", (d) => {
        out += d;
      });
      // Unhandled, a spawn error (aiman missing) would take the agent down.
      child.on("error", () => {
        clearTimeout(timer);
        finish("");
      });
      child.on("close", () => {
        clearTimeout(timer);
        finish(out);
      });
      child.stdin?.on("error", () => {});
      child.stdin?.end(JSON.stringify({ hook_event_name: event, cwd: process.cwd() }));
    } catch {
      finish("");
    }
  });
}

async function memoryRecall(deliver) {
  const text = await memoryHook("SessionStart");
  if (typeof text !== "string" || !text.startsWith(MEMORY_RECALL_PREFIX)) {
    return;
  }
  try {
    await deliver(text);
  } catch {
    // A recall that cannot be delivered is dropped.
  }
}
`
