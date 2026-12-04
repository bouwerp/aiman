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

// InstallFreehandLauncher writes the FreeHand launcher (mode 0700) on the
// remote when its content differs, for the same reason as
// InstallOpenCodeLauncher: a serve from before this aiman never wrote it.
func InstallFreehandLauncher(ctx context.Context, remote remoteWriter) error {
	if remote == nil {
		return fmt.Errorf("freehand launcher: no remote")
	}
	homeOut, err := remote.Execute(ctx, `printf %s "$HOME"`)
	if err != nil {
		return fmt.Errorf("freehand launcher home: %w", err)
	}
	home := strings.TrimSpace(homeOut)
	if home == "" || strings.ContainsAny(home, "\r\n") {
		return fmt.Errorf("freehand launcher: empty home")
	}
	launcher := agenthook.FreehandLauncherPath(home)
	if _, err := remote.Execute(ctx, "mkdir -p "+shellx.Quote(filepath.Dir(launcher))); err != nil {
		return fmt.Errorf("freehand launcher dir: %w", err)
	}
	changed, err := remotefile.WriteIfChanged(ctx, remote, launcher, []byte(agenthook.FreehandLaunchScript))
	if err != nil {
		return fmt.Errorf("freehand launcher: %w", err)
	}
	if !changed {
		return nil
	}
	if _, err := remote.Execute(ctx, "chmod 700 "+shellx.Quote(launcher)); err != nil {
		return fmt.Errorf("freehand launcher mode: %w", err)
	}
	return nil
}
