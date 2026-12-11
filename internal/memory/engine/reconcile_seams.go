package engine

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const (
	systemctlTimeout = 15 * time.Second
	dockerProbeWait  = 10 * time.Second
)

// SystemctlUser runs `systemctl --user <args...>` under 15s, setting
// XDG_RUNTIME_DIR and DBUS_SESSION_BUS_ADDRESS when they are unset. It
// returns stdout and the exit error, which carries stderr's first line.
func SystemctlUser(ctx context.Context, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, systemctlTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemctl", append([]string{"--user"}, args...)...) //nolint:gosec // G204: fixed binary; args are verbs and the unit name
	cmd.Env = userBusEnv(os.Environ())
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		if msg := firstLine(stderr.String()); msg != "" {
			err = fmt.Errorf("%w: %s", err, msg)
		}
	}
	return stdout.String(), err
}

func userBusEnv(env []string) []string {
	get := func(k string) string {
		for _, kv := range env {
			if v, ok := strings.CutPrefix(kv, k+"="); ok {
				return v
			}
		}
		return ""
	}
	rt := get("XDG_RUNTIME_DIR")
	if rt == "" {
		rt = "/run/user/" + strconv.Itoa(os.Getuid())
		env = append(env, "XDG_RUNTIME_DIR="+rt)
	}
	if get("DBUS_SESSION_BUS_ADDRESS") == "" {
		env = append(env, "DBUS_SESSION_BUS_ADDRESS=unix:path="+rt+"/bus")
	}
	return env
}

// DockerCLI is the real Docker seam: Compose runs `docker compose version`
// under 10s; Pull runs `docker compose -p .. -f .. pull`, bound only by ctx.
func DockerCLI() Docker {
	return Docker{
		Compose: func(ctx context.Context) error {
			ctx, cancel := context.WithTimeout(ctx, dockerProbeWait)
			defer cancel()
			out, err := exec.CommandContext(ctx, "docker", "compose", "version").CombinedOutput()
			if err != nil {
				return fmt.Errorf("docker compose version: %w: %s", err, tail(out))
			}
			return nil
		},
		Pull: func(ctx context.Context, o Options) error { return docker(ctx, o, "pull") },
	}
}

// LinuxHost is the real preflight seam: MemAvailable from /proc/meminfo and
// the free space of Docker's root directory.
func LinuxHost() Host {
	return Host{
		MemAvailable: func() (uint64, error) {
			f, err := os.Open("/proc/meminfo")
			if err != nil {
				return 0, err
			}
			defer func() { _ = f.Close() }()
			return memAvailable(f)
		},
		DockerRootFree: func(ctx context.Context) (uint64, error) {
			ctx, cancel := context.WithTimeout(ctx, dockerProbeWait)
			defer cancel()
			out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.DockerRootDir}}").Output()
			if err != nil {
				return 0, fmt.Errorf("docker info: %w", err)
			}
			dir := strings.TrimSpace(string(out))
			if dir == "" {
				return 0, errors.New("docker info: no DockerRootDir")
			}
			return freeBytes(dir)
		},
	}
}

func memAvailable(f *os.File) (uint64, error) {
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		rest, ok := strings.CutPrefix(sc.Text(), "MemAvailable:")
		if !ok {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			break
		}
		kb, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("meminfo: %w", err)
		}
		return kb * 1024, nil
	}
	if err := sc.Err(); err != nil {
		return 0, err
	}
	return 0, errors.New("meminfo: no MemAvailable")
}
