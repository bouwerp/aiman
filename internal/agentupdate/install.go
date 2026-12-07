package agentupdate

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"
)

// InstallTimeout bounds one agents.install run, bootstrap included.
const InstallTimeout = 20 * time.Minute

// UVVersion is the uv release the FreeHand installer bootstraps.
const UVVersion = "0.13.13"

// UVBootstrap installs the pinned uv under ~/.local/bin unless uv is already
// on PATH. UV_NO_MODIFY_PATH keeps it out of the user's shell profiles.
const UVBootstrap = `command -v uv >/dev/null 2>&1 || { curl -LsSf https://astral.sh/uv/` + UVVersion + `/install.sh | UV_NO_MODIFY_PATH=1 sh; }`

// ClaudeInstallCommand installs Claude Code with the official native
// installer unless a claude is already on PATH. The provisioner and
// agents.install share it.
const ClaudeInstallCommand = `export PATH="$HOME/.local/bin:$PATH"; if command -v claude >/dev/null 2>&1 || command -v claude-code >/dev/null 2>&1; then echo 'Claude Code already installed'; else curl -fsSL https://claude.ai/install.sh | bash && command -v claude; fi`

// Refusal reasons Install reports besides StatusUpdating.
const (
	ReasonAlreadyInstalled = "already installed"
	ReasonNoInstaller      = "no installer"
	ReasonNeedsNPM         = "needs npm"
)

// NeedsNPM reports whether e's installer is an npm install.
func (e Entry) NeedsNPM() bool {
	for _, c := range e.Install {
		if isNPMInstall(c) {
			return true
		}
	}
	return false
}

// InstallCommands are the commands Install would run for e with the npm
// prefix in home ("~" for display) kept as is (userPrefix false) or moved to
// the user prefix.
func InstallCommands(e Entry, home string, userPrefix bool) []Command {
	out := make([]Command, 0, len(e.Install))
	for _, c := range e.Install {
		c = Command{Argv: append([]string(nil), c.Argv...), Env: copyEnv(c.Env)}
		if userPrefix && isNPMInstall(c) {
			prefix := path.Join(home, UserPrefixDir)
			if home == "~" {
				prefix = "~/" + UserPrefixDir
			}
			argv := []string{c.Argv[0], c.Argv[1]}
			rest := c.Argv[2:]
			if len(rest) > 0 && rest[0] == "-g" {
				argv = append(argv, "-g")
				rest = rest[1:]
			}
			argv = append(argv, "--prefix", prefix)
			argv = append(argv, rest...)
			c.Argv = argv
		}
		out = append(out, c)
	}
	return out
}

// Install installs a missing agent in the background. Mode, window, hold and
// the session gate do not apply: nothing is running to disturb. A refusal is
// an Outcome with a Reason; an unknown agent is an error.
func (m *Manager) Install(ctx context.Context, agent string) (Outcome, error) {
	agent = strings.TrimSpace(agent)
	e, ok := m.entry(agent)
	if !ok {
		return Outcome{}, fmt.Errorf("unknown agent %q", agent)
	}
	refuse := func(why string) (Outcome, error) { return Outcome{Agent: agent, Reason: why}, nil }
	m.mu.Lock()
	m.loadLocked()
	busy := m.updating[agent]
	m.mu.Unlock()
	if busy {
		return refuse(StatusUpdating)
	}
	if out, err := m.Prober.run(ctx, ResolveCommand(e)); err == nil && strings.TrimSpace(out) != "" {
		return refuse(ReasonAlreadyInstalled)
	}
	if len(e.Install) == 0 {
		return refuse(ReasonNoInstaller)
	}
	userPrefix := false
	if e.NeedsNPM() {
		if out, err := m.Prober.run(ctx, Command{Argv: []string{"sh", "-c", "command -v npm"}}); err != nil || strings.TrimSpace(out) == "" {
			return refuse(ReasonNeedsNPM)
		}
		if m.Home == "" {
			return Outcome{}, errors.New("home directory unknown")
		}
		// A prefix the user cannot write (root-owned) gets the user prefix;
		// an unreadable prefix does too.
		prefix, err := m.Prober.run(ctx, Command{Argv: []string{"npm", "config", "get", "prefix"}})
		prefix = strings.TrimSpace(prefix)
		userPrefix = err != nil || prefix == "" || m.rootOwned(prefix)
	}
	cmds := InstallCommands(e, m.Home, userPrefix)

	m.mu.Lock()
	if m.updating[agent] {
		m.mu.Unlock()
		return refuse(StatusUpdating)
	}
	m.updating[agent] = true
	m.wg.Add(1)
	m.mu.Unlock()
	go m.applyInstall(e, cmds)
	return Outcome{Agent: agent, Accepted: true}, nil
}

// applyInstall runs the install commands, then re-probes: the agent counts
// as installed only when the probe finds its executable. A failure leaves the
// row not installed with the first log line as its reason and writes no
// LastUpdate.
func (m *Manager) applyInstall(e Entry, cmds []Command) {
	defer m.wg.Done()
	defer func() {
		m.mu.Lock()
		delete(m.updating, e.Agent)
		m.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(m.baseCtx(), InstallTimeout)
	defer cancel()
	m.applyMu.Lock()
	defer m.applyMu.Unlock()
	m.logf("agent install: %s starting", e.Agent)
	res := m.runCommands(ctx, e, AgentState{Agent: e.Agent}, cmds)
	after, found := m.Prober.Probe(ctx, e)
	if res.OK && !found {
		res.OK = false
		res.Err = fmt.Errorf("verify: %s not found on PATH after install", e.Agent)
	}
	why := ""
	if res.Err != nil {
		why = firstLine(res.Err.Error())
	}
	m.mu.Lock()
	st := m.loadLocked()
	if res.OK {
		st.Agents[e.Agent] = after
		delete(st.InstallFailed, e.Agent)
	} else {
		if st.InstallFailed == nil {
			st.InstallFailed = map[string]string{}
		}
		st.InstallFailed[e.Agent] = why
	}
	m.saveLocked()
	m.mu.Unlock()
	if m.OnApplied != nil {
		m.OnApplied(Applied{Agent: e.Agent, To: after.Installed, OK: res.OK, Err: why, Install: true})
	}
	if !res.OK {
		m.logf("agent install: %s failed: %s", e.Agent, why)
		return
	}
	m.logf("agent install: %s %s", e.Agent, after.Installed)
	if m.AfterUpdate != nil {
		m.AfterUpdate(e.Agent)
	}
}
