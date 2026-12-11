package agenthook

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bouwerp/aiman/internal/localmodels"
)

// OpenCodeLaunchScript runs OpenCode 2 for a session. Every launch (create,
// restart, revive, handover child) goes through it, because:
//
//   - `--standalone` keeps tools inside this process tree, so they run in the
//     session's cgroup scope; without it they run in a shared background server.
//   - the aiman plugin is loaded only through OPENCODE_CONFIG_CONTENT, which
//     `aiman agents opencode-config` builds with the local-model providers,
//     the model and the update switch.
//   - `aiman agents sync-keys --agent opencode` copies Pi's Anthropic key into
//     OpenCode's store first. Its output is dropped: nothing about the key
//     reaches the pane.
//
// --model, --session and --prompt are read here; anything else passes through.
// Without an aiman binary OpenCode still starts, with its own config and model.
const OpenCodeLaunchScript = `#!/bin/sh
model=""
session=""
prompt=""
has_prompt=0
n=$#
while [ "$n" -gt 0 ]; do
  arg=$1
  shift
  n=$((n - 1))
  case "$arg" in
    --model|--session|--prompt)
      [ "$n" -gt 0 ] || break
      val=$1
      shift
      n=$((n - 1))
      case "$arg" in
        --model) model=$val ;;
        --session) session=$val ;;
        --prompt) prompt=$val; has_prompt=1 ;;
      esac
      ;;
    --model=*) model=${arg#*=} ;;
    --session=*) session=${arg#*=} ;;
    --prompt=*) prompt=${arg#*=}; has_prompt=1 ;;
    *) set -- "$@" "$arg" ;;
  esac
done
bin="${AIMAN_BIN_PATH:-}"
if [ -z "$bin" ] || [ ! -x "$bin" ]; then
  if command -v aiman >/dev/null 2>&1; then
    bin=aiman
  elif [ -x "$HOME/.local/bin/aiman" ]; then
    bin="$HOME/.local/bin/aiman"
  else
    bin=""
  fi
fi
if [ -n "$bin" ]; then
  "$bin" agents sync-keys --agent opencode >/dev/null 2>&1 || true
  if [ -n "$model" ]; then
    cfg=$("$bin" agents opencode-config --model "$model" 2>/dev/null) || cfg=""
  else
    cfg=$("$bin" agents opencode-config 2>/dev/null) || cfg=""
  fi
  if [ -n "$cfg" ]; then
    OPENCODE_CONFIG_CONTENT=$cfg
    export OPENCODE_CONFIG_CONTENT
  fi
fi
[ "$has_prompt" = 1 ] && set -- --prompt "$prompt" "$@"
[ -n "$session" ] && set -- --session "$session" "$@"
exec opencode --standalone --auto "$@"
`

// OpenCodeLauncherPath is the launcher script under home.
func OpenCodeLauncherPath(home string) string {
	return filepath.Join(home, ".aiman", "hooks", "opencode-launch.sh")
}

// openCodeSteerEnabled lets the plugin deliver queued steering notes through
// OpenCode's steer queue. Off: the live mid-turn check could not run (no
// working model credentials on the check host), so serve keeps typing notes.
const openCodeSteerEnabled = false

// OpenCodePluginDir is the plugin package directory OpenCode loads from
// OPENCODE_CONFIG_CONTENT. It is never under ~/.config/opencode/plugins, so an
// OpenCode the operator runs by hand does not load it.
func OpenCodePluginDir(home string) string {
	return filepath.Join(home, ".aiman", "opencode", "aiman")
}

// OpenCodeCommand replaces a leading opencode with OpenCodeLauncher and keeps
// the rest. A command already naming the launcher, or another agent's, is
// returned unchanged.
func OpenCodeCommand(command string) string {
	prefix, argv := splitCommand(command)
	if len(argv) == 0 {
		return command
	}
	base := strings.ToLower(strings.Trim(argv[0], `"'`))
	if base != "opencode" {
		return command
	}
	out := OpenCodeLauncher + restArgs(argv[1:])
	if prefix == "" {
		return out
	}
	return prefix + " " + out
}

// OpenCodeConfig is the OPENCODE_CONFIG_CONTENT a session launch uses: the
// inherited config (an OPENCODE_CONFIG_CONTENT already set) with aiman's keys
// on top. model is set when not empty; plugins gains the aiman plugin with the
// providers file's lean list; providers gains the local-model providers; update
// is "disable" when noUpdate. aiman's entries win over inherited ones with the
// same plugin package or provider id. A missing providers file adds none.
func OpenCodeConfig(home, model, inherited string, noUpdate bool) (string, error) {
	cfg := map[string]any{}
	if strings.TrimSpace(inherited) != "" {
		if err := json.Unmarshal([]byte(inherited), &cfg); err != nil {
			return "", fmt.Errorf("inherited OPENCODE_CONFIG_CONTENT: %w", err)
		}
		if cfg == nil {
			cfg = map[string]any{}
		}
	}
	file, err := readOpenCodeProviders(home)
	if err != nil {
		return "", err
	}
	if model != "" {
		cfg["model"] = model
	}
	pluginDir := OpenCodePluginDir(home)
	var plugins []any
	if prev, ok := cfg["plugins"].([]any); ok {
		for _, p := range prev {
			if m, ok := p.(map[string]any); ok && m["package"] == pluginDir {
				continue
			}
			if s, ok := p.(string); ok && s == pluginDir {
				continue
			}
			plugins = append(plugins, p)
		}
	}
	lean := file.Lean
	if lean == nil {
		lean = []string{}
	}
	plugins = append(plugins, map[string]any{
		"package": pluginDir,
		"options": map[string]any{"lean": lean, "steer": openCodeSteerEnabled},
	})
	cfg["plugins"] = plugins
	if len(file.Providers) > 0 {
		providers, _ := cfg["providers"].(map[string]any)
		if providers == nil {
			providers = map[string]any{}
		}
		for id, p := range file.Providers {
			providers[id] = p
		}
		cfg["providers"] = providers
	}
	if noUpdate {
		cfg["update"] = "disable"
	}
	out, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(out), nil
}

type openCodeProviders struct {
	Providers map[string]any `json:"providers"`
	Lean      []string       `json:"lean"`
}

func readOpenCodeProviders(home string) (openCodeProviders, error) {
	var file openCodeProviders
	raw, err := os.ReadFile(localmodels.OpenCodeProvidersPath(home))
	if os.IsNotExist(err) {
		return file, nil
	}
	if err != nil {
		return file, err
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return file, fmt.Errorf("%s: %w", localmodels.OpenCodeProvidersPath(home), err)
	}
	return file, nil
}

// ensureOpenCodeLauncher writes the launcher whether or not OpenCode is
// installed, like the Deep Code launcher: a session can start before serve
// notices a new install. The mode is set again because WriteFile keeps an
// existing file's mode.
func ensureOpenCodeLauncher(home string) (InstallResult, error) {
	path := OpenCodeLauncherPath(home)
	res, err := writeTextFile(path, OpenCodeLaunchScript, 0o700)
	if err != nil {
		return res, err
	}
	return res, os.Chmod(path, 0o700) //nolint:gosec // G302: the session shell execs the launcher
}

// ensureOpenCodePlugin writes the plugin package OpenCodeConfig names.
func ensureOpenCodePlugin(home string) (InstallResult, error) {
	return writeTextFile(filepath.Join(OpenCodePluginDir(home), "server.ts"), OpenCodePluginSource, 0o600)
}
