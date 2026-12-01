package agentupdate

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
)

// VerifyAttempts is how many times an inconclusive (timed out) check of the
// installed executable runs before the update counts as failed. Retries
// never reinstall.
const VerifyAttempts = 3

// npmPrefixBin returns the bin directory a `npm config set prefix <p>`
// in cmds points at, or "" when cmds keep the current prefix.
func npmPrefixBin(cmds []Command) string {
	for _, c := range cmds {
		if len(c.Argv) == 5 && c.Argv[0] == "npm" && c.Argv[1] == "config" && c.Argv[2] == "set" && c.Argv[3] == "prefix" {
			return path.Join(c.Argv[4], "bin")
		}
	}
	return ""
}

// verifyInstall checks, without the registry, that the executable npm just
// installed runs `--version` and reports at least target. prefixBin, when
// set, is the new prefix's bin directory (move prefix); otherwise the
// executable is the one the probe resolves on its PATH.
func (p *Prober) verifyInstall(ctx context.Context, e Entry, target, prefixBin string) (string, error) {
	var err error
	for i := 0; i < VerifyAttempts; i++ {
		var v string
		var inconclusive bool
		v, inconclusive, err = p.verifyOnce(ctx, e, target, prefixBin)
		if !inconclusive {
			return v, err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return "", fmt.Errorf("verify: %s --version timed out %d times: %w", e.Agent, VerifyAttempts, err)
}

func (p *Prober) verifyOnce(ctx context.Context, e Entry, target, prefixBin string) (version string, inconclusive bool, err error) {
	versionCmd := Command{Argv: []string{e.Agent, "--version"}, Env: copyEnv(e.GuardEnv)}
	if prefixBin != "" {
		versionCmd.Argv[0] = path.Join(prefixBin, e.Agent)
	} else {
		out, timedOut, rerr := p.runTimed(ctx, ResolveCommand(e))
		if timedOut {
			return "", true, rerr
		}
		if rerr != nil || strings.TrimSpace(out) == "" {
			return "", false, fmt.Errorf("verify: %s not found on PATH after install", e.Agent)
		}
	}
	out, timedOut, rerr := p.runTimed(ctx, versionCmd)
	if timedOut {
		return "", true, rerr
	}
	if rerr != nil {
		msg := firstLine(out)
		if msg == "" {
			msg = firstLine(rerr.Error())
		}
		return "", false, fmt.Errorf("verify: %s --version failed: %s", versionCmd.Argv[0], msg)
	}
	v, perr := e.ParseVersion(out)
	if perr != nil {
		return "", false, fmt.Errorf("verify: %s --version: %v", versionCmd.Argv[0], perr)
	}
	if target != "" && CompareVersions(v, target) < 0 {
		return v, false, fmt.Errorf("verify: %s reports %s after install, want %s", versionCmd.Argv[0], v, target)
	}
	return v, false, nil
}

// runTimed is run that also reports whether the command hit its timeout.
func (p *Prober) runTimed(ctx context.Context, c Command) (out string, timedOut bool, err error) {
	cctx, cancel := context.WithTimeout(ctx, ProbeTimeout)
	defer cancel()
	out, err = p.Exec.Run(cctx, c)
	timedOut = err != nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(cctx.Err(), context.DeadlineExceeded))
	return out, timedOut, err
}
