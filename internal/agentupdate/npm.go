package agentupdate

import (
	"context"
	"fmt"
	"strings"
)

// AllowScriptsMinNPM is the first npm that takes --allow-scripts. npm 12
// blocks dependency install scripts by default; older npm runs them.
const AllowScriptsMinNPM = "11.17.0"

// NPMInfo is what one update run reads from the host npm.
type NPMInfo struct {
	// Version is `npm --version`; empty when it could not be read.
	Version string
	// IgnoreScripts is the operator's `ignore-scripts=true`.
	IgnoreScripts bool
}

// TakesAllowScripts reports whether this npm accepts --allow-scripts.
func (n NPMInfo) TakesAllowScripts() bool {
	return n.Version != "" && CompareVersions(n.Version, AllowScriptsMinNPM) >= 0
}

func isNPMInstall(c Command) bool {
	return len(c.Argv) > 1 && c.Argv[0] == "npm" && c.Argv[1] == "install"
}

func hasNPMInstall(cmds []Command) bool {
	for _, c := range cmds {
		if isNPMInstall(c) {
			return true
		}
	}
	return false
}

// AllowScripts returns cmds with --allow-scripts=<package> on every npm
// install when e needs its install script and npm takes the flag. An
// operator's ignore-scripts=true is left alone; note then says the script
// stays blocked, for the log and a failed verification.
func AllowScripts(e Entry, cmds []Command, npm NPMInfo) ([]Command, string) {
	if !e.AllowScripts || e.Package == "" || !hasNPMInstall(cmds) {
		return cmds, ""
	}
	if npm.IgnoreScripts {
		return cmds, fmt.Sprintf("npm ignore-scripts=true: %s's install script stays blocked", e.Package)
	}
	if !npm.TakesAllowScripts() {
		return cmds, ""
	}
	out := make([]Command, len(cmds))
	for i, c := range cmds {
		if isNPMInstall(c) {
			c = Command{Argv: append(append([]string(nil), c.Argv...), "--allow-scripts="+e.Package), Env: copyEnv(c.Env)}
		}
		out[i] = c
	}
	return out, ""
}

// readNPM reads the npm version and ignore-scripts once for an update run.
func (p *Prober) readNPM(ctx context.Context) NPMInfo {
	var info NPMInfo
	if out, err := p.run(ctx, Command{Argv: []string{"npm", "--version"}}); err == nil {
		if m := versionRe.FindStringSubmatch(out); m != nil {
			info.Version = m[1]
		}
	}
	if out, err := p.run(ctx, Command{Argv: []string{"npm", "config", "get", "ignore-scripts"}}); err == nil {
		info.IgnoreScripts = strings.TrimSpace(out) == "true"
	}
	return info
}
