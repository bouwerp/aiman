package agentupdate

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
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
	if m.installs == nil {
		m.installs = map[string]bool{}
	}
	m.installs[agent] = true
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
		delete(m.installs, e.Agent)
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
			st.InstallFailed = map[string]InstallFailure{}
		}
		f := st.InstallFailed[e.Agent]
		if f.AimanVersion != m.Version {
			f.Count = 0
		}
		st.InstallFailed[e.Agent] = InstallFailure{Reason: why, At: m.now().UTC(), Count: f.Count + 1, AimanVersion: m.Version}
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

// Automatic install limits: a failed install waits AutoInstallRetry before
// the next try and stops after AutoInstallMaxTries until serve's version
// changes. A manual install ignores both.
const (
	AutoInstallRetry    = 24 * time.Hour
	AutoInstallMaxTries = 3
)

func (m *Manager) pressureOpen() bool { return m.PressureOpen == nil || m.PressureOpen() }

// logOnce logs msg the first time key is seen.
func (m *Manager) logOnce(key, format string, args ...any) {
	m.mu.Lock()
	seen := m.skipLogged[key]
	if m.skipLogged == nil {
		m.skipLogged = map[string]bool{}
	}
	m.skipLogged[key] = true
	m.mu.Unlock()
	if !seen {
		m.logf(format, args...)
	}
}

// retryDueLocked reports whether a failed install of agent may be tried
// again automatically.
func (m *Manager) retryDueLocked(agent string) bool {
	f, ok := m.state.InstallFailed[agent]
	if !ok || f.AimanVersion != m.Version {
		return true
	}
	if f.Count >= AutoInstallMaxTries {
		return false
	}
	return !m.now().Before(f.At.Add(AutoInstallRetry))
}

// InstallDue starts, in the background, the install of one missing agent
// from the install list. It acts only in auto mode while the host is not
// under pressure and nothing is updating or installing; held agents and
// agents inside their retry wait are skipped, and the window does not apply.
func (m *Manager) InstallDue(ctx context.Context) {
	if m.Policy.Mode != ModeAuto || len(m.Policy.Install) == 0 || !m.pressureOpen() {
		return
	}
	m.ensureProbed(ctx, false)
	for _, agent := range m.Policy.Install {
		if ctx.Err() != nil || m.Updating() > 0 {
			return
		}
		if m.Policy.Held(agent) {
			continue
		}
		e, ok := m.entry(agent)
		if !ok {
			m.logOnce("unknown:"+agent, "agent install: %s is not a known agent", agent)
			continue
		}
		if len(e.Install) == 0 {
			m.logOnce("noinstaller:"+agent, "agent install: %s has no installer", agent)
			continue
		}
		m.mu.Lock()
		st := m.loadLocked()
		_, installed := st.Agents[agent]
		due := !installed && m.retryDueLocked(agent)
		m.mu.Unlock()
		if !due {
			continue
		}
		out, err := m.Install(ctx, agent)
		switch {
		case err != nil:
			m.logf("agent install: %s: %v", agent, err)
		case out.Accepted:
			return
		case out.Reason == ReasonAlreadyInstalled:
			if after, found := m.Prober.Probe(ctx, e); found {
				m.mu.Lock()
				st.Agents[agent] = after
				delete(st.InstallFailed, agent)
				m.saveLocked()
				m.mu.Unlock()
			}
		case out.Reason == StatusUpdating:
			return
		default:
			m.logf("agent install: %s not started: %s", agent, out.Reason)
		}
	}
}

// notifyMissing tells OnMissing, once, about each agent of an explicit
// install list that is not installed. Only notify mode does.
func (m *Manager) notifyMissing() {
	if m.Policy.Mode != ModeNotify || m.OnMissing == nil {
		return
	}
	var fire []string
	m.mu.Lock()
	st := m.loadLocked()
	listed := map[string]bool{}
	if m.Policy.InstallExplicit {
		for _, agent := range m.Policy.Install {
			e, ok := m.entry(agent)
			if !ok || len(e.Install) == 0 {
				continue
			}
			listed[agent] = true
		}
	}
	for agent := range listed {
		if _, installed := st.Agents[agent]; installed {
			delete(m.missingNotified, agent)
			continue
		}
		if !m.missingNotified[agent] {
			if m.missingNotified == nil {
				m.missingNotified = map[string]bool{}
			}
			m.missingNotified[agent] = true
			fire = append(fire, agent)
		}
	}
	for agent := range m.missingNotified {
		if !listed[agent] {
			delete(m.missingNotified, agent)
		}
	}
	m.mu.Unlock()
	sort.Strings(fire)
	for _, agent := range fire {
		m.OnMissing(agent)
	}
}
