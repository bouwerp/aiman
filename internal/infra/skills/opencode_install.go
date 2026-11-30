package skills

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/infra/remotefile"
	"github.com/bouwerp/aiman/internal/shellx"
)

// InstallOpenCodeLauncher writes the OpenCode launcher (mode 0700) and the
// aiman plugin on the remote when their content differs, for the same reason
// as InstallDeepcodeLauncher: a serve from before this aiman never wrote them.
func InstallOpenCodeLauncher(ctx context.Context, remote remoteWriter) error {
	if remote == nil {
		return fmt.Errorf("opencode launcher: no remote")
	}
	homeOut, err := remote.Execute(ctx, `printf %s "$HOME"`)
	if err != nil {
		return fmt.Errorf("opencode launcher home: %w", err)
	}
	home := strings.TrimSpace(homeOut)
	if home == "" || strings.ContainsAny(home, "\r\n") {
		return fmt.Errorf("opencode launcher: empty home")
	}
	launcher := agenthook.OpenCodeLauncherPath(home)
	plugin := filepath.Join(agenthook.OpenCodePluginDir(home), "server.ts")
	mkdir := fmt.Sprintf("mkdir -p %s %s", shellx.Quote(filepath.Dir(launcher)), shellx.Quote(filepath.Dir(plugin)))
	if _, err := remote.Execute(ctx, mkdir); err != nil {
		return fmt.Errorf("opencode launcher dir: %w", err)
	}
	if _, err := remotefile.WriteIfChanged(ctx, remote, plugin, []byte(agenthook.OpenCodePluginSource)); err != nil {
		return fmt.Errorf("opencode plugin: %w", err)
	}
	changed, err := remotefile.WriteIfChanged(ctx, remote, launcher, []byte(agenthook.OpenCodeLaunchScript))
	if err != nil {
		return fmt.Errorf("opencode launcher: %w", err)
	}
	if !changed {
		return nil
	}
	if _, err := remote.Execute(ctx, fmt.Sprintf("chmod 700 %s", shellx.Quote(launcher))); err != nil {
		return fmt.Errorf("opencode launcher mode: %w", err)
	}
	return nil
}
