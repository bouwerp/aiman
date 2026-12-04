package agenthook

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FreehandLauncher is the quoted launcher script that wraps freehand.
const FreehandLauncher = "\"$HOME/.aiman/hooks/freehand-launch.sh\""

// FreehandLaunchScript runs FreeHand for a session. Every launch (create,
// restart, revive, handover child) goes through it so Pi's Anthropic key is in
// FreeHand's store first: `aiman agents sync-keys --agent freehand` copies it.
// Its output is dropped, so nothing about the key reaches the pane, and a
// missing or failing aiman never stops the launch. Every argument passes
// through after `--provider anthropic`.
const FreehandLaunchScript = `#!/bin/sh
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
  "$bin" agents sync-keys --agent freehand >/dev/null 2>&1 || true
fi
exec freehand --provider anthropic "$@"
`

// FreehandLauncherPath is the launcher script under home.
func FreehandLauncherPath(home string) string {
	return filepath.Join(home, ".aiman", "hooks", "freehand-launch.sh")
}

// WriteFreehandLauncher writes the launcher under home with mode 0700 and
// returns its path.
func WriteFreehandLauncher(home string) (string, error) {
	path := FreehandLauncherPath(home)
	if _, err := writeTextFile(path, FreehandLaunchScript, 0o700); err != nil {
		return "", err
	}
	if err := os.Chmod(path, 0o700); err != nil { //nolint:gosec // G302: the launcher is executed
		return "", fmt.Errorf("chmod %s: %w", path, err)
	}
	return path, nil
}

// FreehandCommand replaces a leading freehand with FreehandLauncher and keeps
// the rest. A command already naming the launcher, or another agent's, is
// returned unchanged.
func FreehandCommand(command string) string {
	prefix, argv := splitCommand(command)
	if len(argv) == 0 {
		return command
	}
	if strings.ToLower(strings.Trim(argv[0], `"'`)) != "freehand" {
		return command
	}
	out := FreehandLauncher + restArgs(argv[1:])
	if prefix == "" {
		return out
	}
	return prefix + " " + out
}

// isFreehandBase matches the freehand binary or its launcher script by exact
// basename.
func isFreehandBase(base string) bool {
	b := strings.Trim(base, `"'`)
	if i := strings.LastIndex(b, "/"); i >= 0 {
		b = b[i+1:]
	}
	return b == "freehand" || b == "freehand-launch.sh"
}
