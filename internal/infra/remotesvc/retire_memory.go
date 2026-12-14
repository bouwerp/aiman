package remotesvc

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// The retired shared-memory engine: a user systemd unit running the compose
// project of the same name. These names live only here.
const (
	retireProject = "aiman-memory"
	retireUnit    = "aiman-memory.service"
)

// RetireOptions are RetireMemoryEngine's inputs. Run executes one command
// and returns its stdout; nil runs it with os/exec. Log takes the one line.
type RetireOptions struct {
	Home string
	Run  func(ctx context.Context, name string, args ...string) (string, error)
	Log  func(format string, args ...any)
}

// RetireResult says what RetireMemoryEngine found and kept.
type RetireResult struct {
	Found, UnitRemoved, ProjectDown bool
	Volumes, Images                 []string
}

// RetireMemoryEngine stops and removes the old memory engine's unit and
// takes its compose project down, once, at serve start. It never deletes
// volumes or images: it logs one line naming them and the commands that
// would delete them, so the operator decides.
func RetireMemoryEngine(ctx context.Context, o RetireOptions) (RetireResult, error) {
	run := o.Run
	if run == nil {
		run = execRetire
	}
	logf := o.Log
	if logf == nil {
		logf = func(string, ...any) {}
	}
	var res RetireResult
	unitPath := filepath.Join(o.Home, ".config", "systemd", "user", retireUnit)
	_, statErr := os.Stat(unitPath)
	unit := statErr == nil
	project := retireProjectPresent(ctx, run)
	if !unit && !project {
		return res, nil
	}
	res.Found = true
	if unit {
		_, _ = run(ctx, "systemctl", "--user", "stop", retireUnit)
		_, _ = run(ctx, "systemctl", "--user", "disable", retireUnit)
		if err := os.Remove(unitPath); err != nil && !os.IsNotExist(err) {
			return res, fmt.Errorf("remove %s: %w", unitPath, err)
		}
		res.UnitRemoved = true
		_, _ = run(ctx, "systemctl", "--user", "daemon-reload")
	}
	if project {
		out, _ := run(ctx, "docker", "compose", "-p", retireProject, "images", "-q")
		res.Images = uniqueLines(out)
		if _, err := run(ctx, "docker", "compose", "-p", retireProject, "down"); err != nil {
			return res, fmt.Errorf("docker compose down %s: %w", retireProject, err)
		}
		res.ProjectDown = true
	}
	out, _ := run(ctx, "docker", "volume", "ls", "-q", "--filter", "label=com.docker.compose.project="+retireProject)
	res.Volumes = uniqueLines(out)
	vols, imgs := strings.Join(res.Volumes, " "), strings.Join(res.Images, " ")
	logf("memory: retired the %s engine; kept volumes %s and images %s and %s; delete them with: docker volume rm %s && docker image rm %s",
		retireProject, vols, imgs, filepath.Join(o.Home, ".aiman", "memory"), vols, imgs)
	return res, nil
}

// retireProjectPresent is whether compose lists a project named exactly
// retireProject. Any error reads as absent.
func retireProjectPresent(ctx context.Context, run func(context.Context, string, ...string) (string, error)) bool {
	out, err := run(ctx, "docker", "compose", "ls", "-a", "--filter", "name="+retireProject, "--format", "json")
	if err != nil {
		return false
	}
	var list []struct{ Name string }
	if json.Unmarshal([]byte(strings.TrimSpace(out)), &list) != nil {
		return false
	}
	for _, p := range list {
		if p.Name == retireProject {
			return true
		}
	}
	return false
}

func uniqueLines(s string) []string {
	var out []string
	seen := map[string]bool{}
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimSpace(l)
		if l == "" || seen[l] {
			continue
		}
		seen[l] = true
		out = append(out, l)
	}
	return out
}

func execRetire(ctx context.Context, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		cmd.Env = append(os.Environ(), fmt.Sprintf("XDG_RUNTIME_DIR=/run/user/%d", os.Getuid()))
	}
	out, err := cmd.Output()
	return string(out), err
}
