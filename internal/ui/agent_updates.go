package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/bouwerp/aiman/internal/agentupdate"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/usecase"
)

// agentUpdatesPollEvery is how often the agents page re-reads status while
// an update runs.
const agentUpdatesPollEvery = 2 * time.Second

// agentsRPCTimeout covers the SSH round trip plus serve's 25s refresh bound.
const agentsRPCTimeout = 45 * time.Second

// agentsRPC calls one agents.* method on a remote's agent API. Tests replace
// it.
var agentsRPC = func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
	return usecase.ServeRPC(ctx, dialRemoteSSH(r), method, params)
}

// agentUpdatesView is the "Agents on <host>" page opened with a on the Agent
// API page. Rows come from agents.status on that host.
type agentUpdatesView struct {
	remote  config.Remote
	mode    string
	window  string
	rows    []agentupdate.AgentStatus
	cursor  int
	loading bool
	err     string
	notice  string
	// pollQueued is set while a poll tick is pending, so status answers
	// arriving close together never start a second tick chain.
	pollQueued bool
	// confirmMove names the agent whose move to the user npm prefix waits
	// on the confirm screen.
	confirmMove string
	// confirmInstall names the missing agent whose install waits on the
	// confirm screen.
	confirmInstall string
}

type agentsStatusMsg struct {
	host   string
	mode   string
	window string
	rows   []agentupdate.AgentStatus
	err    error
}

type agentsUpdateMsg struct {
	host    string
	install bool
	results []agentupdate.Outcome
	err     error
}

type agentsPollMsg struct{ host string }

type agentsMoveMsg struct {
	host   string
	result agentupdate.Outcome
	err    error
}

func agentsMoveCmd(r config.Remote, agent string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), agentsRPCTimeout)
		defer cancel()
		raw, err := agentsRPC(ctx, r, "agents.move_prefix", map[string]any{"agent": agent})
		if err != nil {
			return agentsMoveMsg{host: r.Host, err: err}
		}
		var res struct {
			Result agentupdate.Outcome `json:"result"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return agentsMoveMsg{host: r.Host, err: fmt.Errorf("agents.move_prefix: %w", err)}
		}
		return agentsMoveMsg{host: r.Host, result: res.Result}
	}
}

// installLines are the exact commands the install confirm screen shows.
func installLines(agent string) []string {
	e, ok := agentupdate.Lookup(agent)
	if !ok {
		return nil
	}
	var out []string
	for _, c := range agentupdate.InstallCommands(e, "~", e.NeedsNPM()) {
		out = append(out, c.String())
	}
	return out
}

// movePrefixLines are the exact commands the confirm screen shows.
func movePrefixLines(agent string) []string {
	e, ok := agentupdate.Lookup(agent)
	if !ok {
		return nil
	}
	var out []string
	for _, c := range agentupdate.MovePrefixCommands("~", e) {
		out = append(out, c.String())
	}
	return out
}

// agentsStatusCmd reads agents.status for a key (foreground): it waits for a
// budget slot. agentsPollStatusCmd is the 2s poll (background).
func (m *Model) agentsStatusCmd(r config.Remote, refresh bool) tea.Cmd {
	return agentsStatusCmdWith(r, refresh, m.hostBudget, nil)
}

// agentsPollStatusCmd is the tick read. With no background slot it returns nil
// and the caller asks again on the next poll.
func (m *Model) agentsPollStatusCmd(r config.Remote) tea.Cmd {
	release, ok := m.budgetTry(r.Host)
	if !ok {
		return nil
	}
	return agentsStatusCmdWith(r, false, m.hostBudget, release)
}

// agentsStatusCmdWith frees release when the call ends. A nil release means
// a foreground read: it first waits for a slot on budget.
func agentsStatusCmdWith(r config.Remote, refresh bool, budget *usecase.HostBudget, release func(bool)) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), agentsRPCTimeout)
		defer cancel()
		if release == nil {
			rel, err := budgetAcquire(ctx, budget, r.Host)
			if err != nil {
				return agentsStatusMsg{host: r.Host, err: err}
			}
			release = rel
		}
		raw, err := agentsRPC(ctx, r, "agents.status", map[string]any{"refresh": refresh})
		release(callTimedOut(err))
		if err != nil {
			return agentsStatusMsg{host: r.Host, err: err}
		}
		var res struct {
			Mode   string                    `json:"mode"`
			Window string                    `json:"window"`
			Agents []agentupdate.AgentStatus `json:"agents"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return agentsStatusMsg{host: r.Host, err: fmt.Errorf("agents.status: %w", err)}
		}
		return agentsStatusMsg{host: r.Host, mode: res.Mode, window: res.Window, rows: res.Agents}
	}
}

func agentsUpdateCmd(r config.Remote, params map[string]any) tea.Cmd {
	return agentsRunCmd(r, "agents.update", params)
}

// agentsInstallCmd asks serve to install a missing agent.
func agentsInstallCmd(r config.Remote, agent string) tea.Cmd {
	return agentsRunCmd(r, "agents.install", map[string]any{"agent": agent})
}

// agentsRunCmd calls agents.update or agents.install; both answer results.
func agentsRunCmd(r config.Remote, method string, params map[string]any) tea.Cmd {
	install := method == "agents.install"
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), agentsRPCTimeout)
		defer cancel()
		raw, err := agentsRPC(ctx, r, method, params)
		if err != nil {
			return agentsUpdateMsg{host: r.Host, install: install, err: err}
		}
		var res struct {
			Results []agentupdate.Outcome `json:"results"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return agentsUpdateMsg{host: r.Host, install: install, err: fmt.Errorf("%s: %w", method, err)}
		}
		return agentsUpdateMsg{host: r.Host, install: install, results: res.Results}
	}
}

func agentsPollCmd(host string) tea.Cmd {
	return tea.Tick(agentUpdatesPollEvery, func(time.Time) tea.Msg { return agentsPollMsg{host: host} })
}

// enterAgentUpdates opens the agents page for the remote selected on the
// Agent API page and reads its status.
func (m *Model) enterAgentUpdates() tea.Cmd {
	remotes := agentAPIRemotes(m.cfg)
	if len(remotes) == 0 {
		return nil
	}
	if m.agentAPICursor < 0 || m.agentAPICursor >= len(remotes) {
		m.agentAPICursor = 0
	}
	r := remotes[m.agentAPICursor]
	m.agentUpdates = &agentUpdatesView{remote: r, loading: true}
	m.state = viewStateAgentUpdates
	return m.agentsStatusCmd(r, false)
}

func (v *agentUpdatesView) selected() (agentupdate.AgentStatus, bool) {
	if v == nil || v.cursor < 0 || v.cursor >= len(v.rows) {
		return agentupdate.AgentStatus{}, false
	}
	return v.rows[v.cursor], true
}

func (v *agentUpdatesView) anyUpdating() bool {
	for _, r := range v.rows {
		if r.Status == agentupdate.StatusUpdating {
			return true
		}
	}
	return false
}

func (v *agentUpdatesView) anyOutdated() bool {
	for _, r := range v.rows {
		if r.Outdated() {
			return true
		}
	}
	return false
}

func (m *Model) handleAgentUpdatesUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	km, ok := msg.(tea.KeyPressMsg)
	v := m.agentUpdates
	if !ok || v == nil {
		return m, nil
	}
	if v.confirmMove != "" {
		return m, v.handleMoveConfirm(km.String())
	}
	if v.confirmInstall != "" {
		return m, v.handleInstallConfirm(km.String())
	}
	switch km.String() {
	case "esc", "q":
		m.state = viewStateAgentAPI
		return m, nil
	case "m":
		row, ok := v.selected()
		if !ok {
			return m, nil
		}
		if !agentupdate.CanMovePrefix(row) {
			v.notice = "m moves an npm install in a root-owned prefix to ~/.npm-global"
			return m, nil
		}
		v.notice = ""
		v.confirmMove = row.Agent
		return m, nil
	case "up", "k":
		if v.cursor > 0 {
			v.cursor--
		}
	case "down", "j":
		if v.cursor < len(v.rows)-1 {
			v.cursor++
		}
	case "r":
		v.loading = true
		v.notice = ""
		return m, m.agentsStatusCmd(v.remote, true)
	case "i":
		row, ok := v.selected()
		if !ok {
			return m, nil
		}
		e, known := agentupdate.Lookup(row.Agent)
		switch {
		case row.Status != agentupdate.StatusNotInstalled:
			v.notice = row.Agent + " is already installed"
		case !known || len(e.Install) == 0:
			v.notice = "aiman has no installer for " + row.Agent
		default:
			v.notice = ""
			v.confirmInstall = row.Agent
		}
		return m, nil
	case "u":
		row, ok := v.selected()
		if !ok {
			return m, nil
		}
		if row.Installed == "" {
			v.notice = row.Agent + " is not installed"
			return m, nil
		}
		v.notice = "requesting " + row.Agent + " update…"
		return m, agentsUpdateCmd(v.remote, map[string]any{"agent": row.Agent})
	case "U":
		if !v.anyOutdated() {
			v.notice = "every installed agent is current"
			return m, nil
		}
		v.notice = "requesting updates for every outdated agent…"
		return m, agentsUpdateCmd(v.remote, map[string]any{"all": true})
	}
	return m, nil
}

// handleMoveConfirm answers the move confirm screen: y or enter runs
// agents.move_prefix, n or esc goes back to the list.
func (v *agentUpdatesView) handleMoveConfirm(key string) tea.Cmd {
	switch key {
	case "y", "enter":
		agent := v.confirmMove
		v.confirmMove = ""
		v.notice = "moving " + agent + " to ~/.npm-global…"
		return agentsMoveCmd(v.remote, agent)
	case "n", "esc", "q":
		v.confirmMove = ""
	}
	return nil
}

// handleInstallConfirm answers the install confirm screen: y or enter runs
// agents.install, n or esc goes back to the list.
func (v *agentUpdatesView) handleInstallConfirm(key string) tea.Cmd {
	switch key {
	case "y", "enter":
		agent := v.confirmInstall
		v.confirmInstall = ""
		v.notice = "requesting " + agent + " install…"
		return agentsInstallCmd(v.remote, agent)
	case "n", "esc", "q":
		v.confirmInstall = ""
	}
	return nil
}

// routeAgentUpdatesMsg applies agents.* results on any view; answers for
// another host or a closed page are dropped. Polling continues only while
// the page is open and a row is updating.
func (m *Model) routeAgentUpdatesMsg(msg tea.Msg) (tea.Model, tea.Cmd) {
	v := m.agentUpdates
	switch msg := msg.(type) {
	case agentsStatusMsg:
		if v == nil || v.remote.Host != msg.host {
			return m, nil
		}
		v.loading = false
		if msg.err != nil {
			v.err = msg.err.Error()
			return m, nil
		}
		v.err = ""
		v.mode, v.window, v.rows = msg.mode, msg.window, msg.rows
		if v.cursor >= len(v.rows) {
			v.cursor = 0
		}
		return m, m.maybePollAgents()
	case agentsPollMsg:
		if v == nil || v.remote.Host != msg.host {
			return m, nil
		}
		v.pollQueued = false
		if m.state != viewStateAgentUpdates || !v.anyUpdating() {
			return m, nil
		}
		if cmd := m.agentsPollStatusCmd(v.remote); cmd != nil {
			return m, cmd
		}
		// No slot: keep the last rows and poll again in 2s.
		return m, m.maybePollAgents()
	case agentsUpdateMsg:
		if v == nil || v.remote.Host != msg.host {
			return m, nil
		}
		if msg.err != nil {
			v.notice = ""
			v.err = msg.err.Error()
			return m, nil
		}
		v.err = ""
		v.notice = agentsUpdateNotice(msg.results)
		if msg.install {
			v.notice = strings.ReplaceAll(v.notice, "updating ", "installing ")
		}
		return m, m.agentsStatusCmd(v.remote, false)
	case agentsMoveMsg:
		if v == nil || v.remote.Host != msg.host {
			return m, nil
		}
		if msg.err != nil {
			v.notice = ""
			v.err = msg.err.Error()
			return m, nil
		}
		v.err = ""
		if msg.result.Accepted {
			v.notice = "moving " + msg.result.Agent + " to ~/.npm-global"
		} else {
			v.notice = msg.result.Agent + ": " + msg.result.Reason
		}
		return m, m.agentsStatusCmd(v.remote, false)
	}
	return m, nil
}

func (m *Model) maybePollAgents() tea.Cmd {
	v := m.agentUpdates
	if v == nil || v.pollQueued || m.state != viewStateAgentUpdates || !v.anyUpdating() {
		return nil
	}
	v.pollQueued = true
	return agentsPollCmd(v.remote.Host)
}

// agentsUpdateNotice summarises an agents.update answer in one line.
func agentsUpdateNotice(results []agentupdate.Outcome) string {
	if len(results) == 0 {
		return "nothing to update"
	}
	parts := make([]string, 0, len(results))
	for _, r := range results {
		if r.Accepted {
			parts = append(parts, "updating "+r.Agent)
		} else {
			parts = append(parts, r.Agent+": "+r.Reason)
		}
	}
	return strings.Join(parts, " · ")
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func agentStatusStyle(status string) lipgloss.Style {
	s := lipgloss.NewStyle()
	switch {
	case status == agentupdate.StatusCurrent:
		return s.Foreground(lipgloss.Color("2"))
	case status == agentupdate.StatusAvailable:
		return s.Foreground(lipgloss.Color("3")).Bold(true)
	case status == agentupdate.StatusUpdating:
		return s.Foreground(lipgloss.Color("6")).Bold(true)
	case status == agentupdate.StatusNeedsRoot, status == agentupdate.StatusFailed, status == agentupdate.StatusNeedsV2:
		return s.Foreground(lipgloss.Color("1")).Bold(true)
	case strings.HasPrefix(status, "deferred"):
		return s.Foreground(lipgloss.Color("3"))
	default:
		return s.Foreground(lipgloss.Color("240"))
	}
}

func (m *Model) renderAgentUpdatesView() string {
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	errStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	selStyle := lipgloss.NewStyle().Background(lipgloss.Color("236"))

	v := m.agentUpdates
	if v == nil {
		return docStyle.Render("\n  No remote selected.\n")
	}
	host := v.remote.Host
	if v.remote.Name != "" {
		host = v.remote.Name
	}
	var b strings.Builder
	if v.confirmInstall != "" {
		return docStyle.Render(renderInstallConfirm(v.confirmInstall, host, titleStyle, dimStyle))
	}
	if v.confirmMove != "" {
		return docStyle.Render(renderMoveConfirm(v.confirmMove, host, titleStyle, dimStyle))
	}
	b.WriteString("\n  " + titleStyle.Render("Agents on "+host) + "\n\n")
	if v.mode != "" {
		line := "mode " + v.mode
		if v.mode == string(agentupdate.ModeAuto) && v.window != "" {
			line += " · window " + v.window
		}
		b.WriteString("  " + dimStyle.Render(line) + "\n\n")
	}

	b.WriteString(dimStyle.Render(fmt.Sprintf("  %-14s  %-12s  %-12s  %-11s  %s", "Agent", "Installed", "Latest", "Method", "Status")) + "\n")
	b.WriteString(dimStyle.Render("  "+strings.Repeat("─", 72)) + "\n")
	if len(v.rows) == 0 && v.loading {
		b.WriteString("  " + dimStyle.Render("Reading agent versions…") + "\n")
	}
	for i, r := range v.rows {
		status := r.Status
		if r.Held {
			status += " (held)"
		}
		line := fmt.Sprintf("  %-14s  %-12s  %-12s  %-11s  %s",
			truncatePad(r.Agent, 14), truncatePad(dashIfEmpty(r.Installed), 12), truncatePad(dashIfEmpty(r.Latest), 12),
			truncatePad(dashIfEmpty(string(r.Method)), 11), agentStatusStyle(r.Status).Render(status))
		if i == v.cursor {
			line = selStyle.Render(line)
		}
		b.WriteString(line + "\n")
	}

	if row, ok := v.selected(); ok {
		if row.Path != "" {
			b.WriteString("\n  " + dimStyle.Render(row.Path) + "\n")
		}
		if row.Reason != "" && row.Reason != row.Status {
			b.WriteString("  " + errStyle.Render(row.Reason) + "\n")
		}
	}
	if v.loading && len(v.rows) > 0 {
		b.WriteString("\n  " + dimStyle.Render("Refreshing…") + "\n")
	}
	if v.notice != "" {
		b.WriteString("\n  " + v.notice + "\n")
	}
	if v.err != "" {
		b.WriteString("\n  " + errStyle.Render(v.err) + "\n")
	}
	if row, ok := v.selected(); ok && row.Status == agentupdate.StatusNotInstalled {
		if e, known := agentupdate.Lookup(row.Agent); known && len(e.Install) > 0 {
			b.WriteString("\n  " + dimStyle.Render("i install "+row.Agent+"  r refresh  esc back") + "\n")
			return docStyle.Render(b.String())
		}
	}
	keys := "u update selected  U update all outdated  r refresh  esc back"
	if row, ok := v.selected(); ok && agentupdate.CanMovePrefix(row) {
		keys = "u update selected  U update all outdated  m move to user prefix  r refresh  esc back"
	}
	b.WriteString("\n  " + dimStyle.Render(keys) + "\n")
	return docStyle.Render(b.String())
}

// renderMoveConfirm lists exactly what agents.move_prefix runs on host.
func renderMoveConfirm(agent, host string, titleStyle, dimStyle lipgloss.Style) string {
	var b strings.Builder
	b.WriteString("\n  " + titleStyle.Render("Move "+agent+" to the user npm prefix on "+host) + "\n\n")
	b.WriteString("  The install is in a root-owned npm prefix, so updating it needs root.\n")
	b.WriteString("  aiman serve runs, as you and never with sudo:\n\n")
	for _, line := range movePrefixLines(agent) {
		b.WriteString("    " + line + "\n")
	}
	b.WriteString("\n  ~/.npm-global/bin comes before the system paths in the PATH aiman uses on\n")
	b.WriteString("  this host (remote calls, agent launches, serve's update runner).\n")
	b.WriteString("  The root-owned copy stays installed; removing it needs root.\n")
	b.WriteString("  Running sessions keep the old copy until they restart.\n")
	b.WriteString("\n  " + dimStyle.Render("y run  n cancel") + "\n")
	return b.String()
}

// renderInstallConfirm lists exactly what agents.install runs on host.
func renderInstallConfirm(agent, host string, titleStyle, dimStyle lipgloss.Style) string {
	var b strings.Builder
	b.WriteString("\n  " + titleStyle.Render("Install "+agent+" on "+host) + "\n\n")
	b.WriteString("  aiman serve runs, as you and never with sudo:\n\n")
	for _, line := range installLines(agent) {
		b.WriteString("    " + line + "\n")
	}
	b.WriteString("\n  It runs in the background; the row shows updating until it finishes.\n")
	b.WriteString("\n  " + dimStyle.Render("y run  n cancel") + "\n")
	return b.String()
}
