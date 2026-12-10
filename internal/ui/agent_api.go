package ui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/remotesvc"
	"github.com/bouwerp/aiman/internal/infra/rtk"
	"github.com/bouwerp/aiman/internal/usage"
)

func (m *Model) enterAgentAPI() tea.Cmd {
	m.state = viewStateAgentAPI
	if m.agentAPICursor < 0 {
		m.agentAPICursor = 0
	}
	remotes := agentAPIRemotes(m.cfg)
	if m.agentAPICursor >= len(remotes) {
		m.agentAPICursor = 0
	}
	var cmds []tea.Cmd
	for _, r := range remotes {
		m.markAgentAPIProbing(r.Host)
		cmds = append(cmds, m.probeKey(r.Host, remotesvc.KindServe), m.probeKey(r.Host, remotesvc.KindGateway), m.probeKey(r.Host, remotesvc.KindFeed))
	}
	return tea.Batch(cmds...)
}

func (m *Model) markAgentAPIProbing(host string) {
	if m.agentAPIProbing == nil {
		m.agentAPIProbing = map[string]bool{}
	}
	m.agentAPIProbing[host] = true
}

func agentAPIRemotes(cfg *config.Config) []config.Remote {
	if cfg == nil {
		return nil
	}
	return cfg.Remotes
}

func (m *Model) selectedAgentAPIDaemon() (domain.Daemon, bool) {
	remotes := agentAPIRemotes(m.cfg)
	if len(remotes) == 0 {
		return domain.Daemon{}, false
	}
	if m.agentAPICursor < 0 || m.agentAPICursor >= len(remotes) {
		m.agentAPICursor = 0
	}
	host := remotes[m.agentAPICursor].Host
	d, ok := m.daemons[domain.DaemonKey(host, string(remotesvc.KindServe))]
	if !ok {
		d = domain.Daemon{RemoteHost: host, Kind: string(remotesvc.KindServe), Status: domain.DaemonStatusStopped}
	}
	if d.Kind == "" {
		d.Kind = string(remotesvc.KindServe)
	}
	return d, true
}

func (m *Model) handleAgentAPIUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return m, nil
	}
	remotes := agentAPIRemotes(m.cfg)
	switch km.String() {
	case "esc", "q":
		m.state = viewStateMenu
		return m, nil
	case "up", "k":
		if m.agentAPICursor > 0 {
			m.agentAPICursor--
		}
		return m, nil
	case "down", "j":
		if m.agentAPICursor < len(remotes)-1 {
			m.agentAPICursor++
		}
		return m, nil
	case "i":
		model, cmd, _ := m.runSelectedServiceOp("install", "Installing")
		return model, cmd
	case "s", "ctrl+r":
		model, cmd, _ := m.runSelectedServiceOp("restart", "Restarting")
		return model, cmd
	case "c":
		model, cmd, _ := m.runSelectedServiceOp("reload", "Reloading")
		return model, cmd
	case "u":
		model, cmd, _ := m.runSelectedServiceOp("update", "Updating")
		return model, cmd
	case "ctrl+k":
		model, cmd, _ := m.runSelectedServiceOp("stop", "Stopping")
		return model, cmd
	case "t":
		return m.runSelectedRTKInstall()
	case "a":
		return m, m.enterAgentUpdates()
	case "R":
		return m, m.enterResourcesPage()
	case "l":
		return m, m.enterLocalModels()
	case "p":
		return m, m.enterGatewayPair()
	case "r":
		if d, ok := m.selectedAgentAPIDaemon(); ok {
			m.markAgentAPIProbing(d.RemoteHost)
			return m, tea.Batch(m.probeKey(d.RemoteHost, remotesvc.KindServe), m.probeKey(d.RemoteHost, remotesvc.KindGateway), m.probeKey(d.RemoteHost, remotesvc.KindFeed))
		}
		return m, nil
	}
	return m, nil
}

func (m *Model) renderAgentAPIView() string {
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	okStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("2"))
	badStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)
	selStyle := lipgloss.NewStyle().Background(lipgloss.Color("236"))

	var b strings.Builder
	b.WriteString("\n  " + titleStyle.Render("Agent API") + "\n\n")
	b.WriteString("  In-pane agents talk to this process on each remote (skill / aiman session).\n")
	b.WriteString("  Select a remote, then install or manage it. This is not the laptop TUI.\n\n")
	b.WriteString(dimStyle.Render("  Install, restart, reload, and update sync Jira and launch settings to the remote.\n\n"))

	remotes := agentAPIRemotes(m.cfg)
	if len(remotes) == 0 {
		b.WriteString(dimStyle.Render("  No remotes configured. Add one from Manage Remote Servers first.\n"))
		b.WriteString("\n  " + dimStyle.Render("esc back") + "\n")
		return docStyle.Render(b.String())
	}

	b.WriteString(dimStyle.Render(fmt.Sprintf("  %-12s  %-28s  %-10s  %-8s  %s", "Status", "Host", "Driver", "Socket", "Version")) + "\n")
	b.WriteString(dimStyle.Render("  "+strings.Repeat("─", 78)) + "\n")

	for i, r := range remotes {
		d := m.daemons[domain.DaemonKey(r.Host, string(remotesvc.KindServe))]
		probing := m.agentAPIProbing[r.Host]
		status := string(d.Status)
		if status == "" {
			status = string(domain.DaemonStatusStopped)
		}
		if probing {
			status = "PROBING"
		}
		statusCell := fmt.Sprintf("%-12s", status)
		switch {
		case probing:
			statusCell = dimStyle.Render(statusCell)
		case d.Status == domain.DaemonStatusRunning:
			statusCell = okStyle.Render(statusCell)
		case d.Status == domain.DaemonStatusStopped, d.Status == "":
			statusCell = badStyle.Render(fmt.Sprintf("%-12s", string(domain.DaemonStatusStopped)))
		default:
			statusCell = badStyle.Render(statusCell)
		}
		driver := d.Driver
		if driver == "" || driver == "none" {
			driver = "—"
		}
		sock := "—"
		if !probing && (d.Kind == string(remotesvc.KindServe) || d.Kind == "") {
			if d.SocketOK {
				sock = okStyle.Render("up")
			} else {
				sock = badStyle.Render("down")
			}
		}
		ver := d.Version
		if ver == "" || ver == "missing" {
			ver = "—"
		}
		host := r.Host
		if r.Name != "" {
			host = r.Name + "  " + r.Host
		}
		line := fmt.Sprintf("  %s  %-28s  %-10s  %-8s  %s", statusCell, truncatePad(host, 28), truncatePad(driver, 10), sock, ver)
		if i == m.agentAPICursor {
			line = selStyle.Render(line)
		}
		b.WriteString(line + "\n")
	}

	if d, ok := m.selectedAgentAPIDaemon(); ok {
		b.WriteString("\n")
		if m.agentAPIProbing[d.RemoteHost] {
			b.WriteString("  " + dimStyle.Render("Probing remote…") + "\n")
		} else {
			if hint := agentAPIStatusHint(d); hint != "" {
				b.WriteString("  " + hint + "\n")
			}
			b.WriteString("  " + agentAPIRTKLine(d) + "\n")
			if gw, ok := m.daemons[domain.DaemonKey(d.RemoteHost, string(remotesvc.KindGateway))]; ok {
				if line := agentAPIGatewayLine(gw, d); line != "" {
					b.WriteString("  " + line + "\n")
				}
			}
			if fd, ok := m.daemons[domain.DaemonKey(d.RemoteHost, string(remotesvc.KindFeed))]; ok {
				b.WriteString("  " + agentAPIFeedLine(fd) + "\n")
			}
		}
		if logs := strings.TrimSpace(d.Logs); logs != "" {
			b.WriteString("\n" + dimStyle.Render("  Logs") + "\n")
			for _, line := range tailLines(logs, 8) {
				b.WriteString(dimStyle.Render("  "+line) + "\n")
			}
		}
	}

	b.WriteString("\n  " + dimStyle.Render("i install/enable  s restart  c reload  u update  t install RTK  a agents  l local models  R resources  p pair phone  r probe  ctrl+k stop  esc back") + "\n")
	return docStyle.Render(b.String())
}

// agentAPIRTKLine reports the RTK version from the last serve probe.
func agentAPIRTKLine(d domain.Daemon) string {
	if d.RTKVersion == "" {
		return "RTK: not installed (t to install)"
	}
	return "RTK: " + d.RTKVersion
}

// rtkGainLine is the per-host line on the $ view. A host without RTK shows
// nothing.
// agentAPIFeedLine reports the feed collector's state from its last probe.
func agentAPIFeedLine(d domain.Daemon) string {
	if d.Version == "" || d.Version == "missing" {
		return "feed collector not installed"
	}
	return "feed collector " + string(d.Status)
}

// agentAPIGatewayLine reports the phone gateway's version from its last probe
// against serve's: "gateway v0.42.0", "gateway behind: v0.41.0", or "gateway
// not installed". A failed probe shows nothing.
func agentAPIGatewayLine(gw, serve domain.Daemon) string {
	if gw.Version == "" || gw.Version == "missing" {
		if gw.Status == domain.DaemonStatusRunning || gw.Status == domain.DaemonStatusError {
			return ""
		}
		return "gateway not installed"
	}
	ver := gw.Version
	if v, ok := remotesvc.ParseVersion(gw.Version); ok {
		ver = v.String()
	}
	if _, _, behind := remotesvc.Outdated(gw.Version, serve.Version); behind {
		return "gateway behind: " + ver
	}
	line := "gateway " + ver
	if gw.Status != domain.DaemonStatusRunning {
		line += " (stopped)"
	}
	return line
}

func rtkGainLine(g rtk.Gain, installed bool) string {
	if !installed {
		return ""
	}
	return fmt.Sprintf("rtk: %s tokens saved (%.0f%%) over %d commands", usage.FormatTokens(g.SavedTokens), g.SavingsPct, g.Commands)
}

func agentAPIStatusHint(d domain.Daemon) string {
	if d.Status == domain.DaemonStatusRunning {
		if d.SocketOK {
			return ""
		}
		return "Process is up but the socket is down. Press s to restart."
	}
	switch d.Driver {
	case "systemd", "nohup":
		if d.Status == domain.DaemonStatusError {
			return "Service is installed but failed. Press s to restart (clears a crash loop). Logs are below."
		}
		return "Service is installed but not running. Press s to restart, or i to reinstall."
	default:
		return "Press i to install and enable. Agents cannot use the skill until this is RUNNING and the socket is up."
	}
}

func truncatePad(s string, n int) string {
	if n <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return fmt.Sprintf("%-*s", n, s)
}

func tailLines(s string, n int) []string {
	lines := strings.Split(s, "\n")
	if n < 1 || len(lines) <= n {
		return lines
	}
	return lines[len(lines)-n:]
}
