package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/localmodels"
	"github.com/bouwerp/aiman/internal/usecase"
)

const localModelsRPCTimeout = 45 * time.Second

// localModelsRPC calls one local_models.* method on a remote's agent API.
// Tests replace it.
// Each method is a literal so the rpc allowlist test can see every call site.
var localModelsRPC = func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
	d := dialRemoteSSH(r)
	switch method {
	case "local_models.list":
		return usecase.ServeRPC(ctx, d, "local_models.list", params)
	case "local_models.detect":
		return usecase.ServeRPC(ctx, d, "local_models.detect", params)
	case "local_models.add":
		return usecase.ServeRPC(ctx, d, "local_models.add", params)
	case "local_models.set":
		return usecase.ServeRPC(ctx, d, "local_models.set", params)
	case "local_models.remove":
		return usecase.ServeRPC(ctx, d, "local_models.remove", params)
	default:
		return nil, fmt.Errorf("unknown local models method %q", method)
	}
}

// localModelsView is the "Local models on <host>" page opened with l on the
// Agent API page.
type localModelsView struct {
	remote  config.Remote
	rows    []localmodels.EndpointState
	cursor  int
	loading bool
	err     string
	notice  string
	// old is set when the host's serve has no local_models.* methods.
	old bool
	// confirm holds the pending destructive or trusting action.
	confirm       string
	confirmMethod string
	confirmParams map[string]any
	// adding is true while the URL form is open.
	adding bool
	url    string
}

type localModelsMsg struct {
	host string
	rows []localmodels.EndpointState
	// list is true for an answer that replaces the rows.
	list bool
	err  error
}

// localModelRow is one list line: id, kind, URL, on/off, lean/full, and the
// flags that need attention.
func localModelRow(e localmodels.EndpointState) string {
	state := "off"
	if e.Enabled {
		state = "on"
	}
	mode := "full"
	if e.Lean {
		mode = "lean"
	}
	parts := []string{e.ID, e.Kind, e.BaseURL, state, mode}
	if !e.Reachable {
		parts = append(parts, "down")
	}
	if !e.Enabled && e.Source == "detected" {
		parts = append(parts, "candidate")
	}
	if e.Enabled && !e.Applied.OK && e.Applied.Error != "" {
		parts = append(parts, "error: "+e.Applied.Error)
	}
	return strings.Join(parts, "  ")
}

// localModelsKey maps a key on the selected endpoint to an RPC. An empty
// method means the key does nothing. confirm is non-empty when the action
// needs a yes first.
func localModelsKey(key string, e localmodels.EndpointState) (method string, params map[string]any, confirm string) {
	switch key {
	case "space":
		params = map[string]any{"id": e.ID, "enabled": !e.Enabled}
		if !e.Enabled && e.Source == "detected" {
			confirm = fmt.Sprintf("Enabling %s trusts the service at %s: its replies reach agents on this host.", e.ID, e.BaseURL)
		}
		return "local_models.set", params, confirm
	case "L":
		return "local_models.set", map[string]any{"id": e.ID, "lean": !e.Lean}, ""
	case "x":
		return "local_models.remove", map[string]any{"id": e.ID}, "Remove " + e.ID + " (" + e.BaseURL + ") from this host?"
	case "d":
		return "local_models.detect", map[string]any{}, ""
	}
	return "", nil, ""
}

func localModelsCmd(r config.Remote, method string, params any) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), localModelsRPCTimeout)
		defer cancel()
		raw, err := localModelsRPC(ctx, r, method, params)
		if err != nil {
			return localModelsMsg{host: r.Host, err: err}
		}
		var res struct {
			Endpoints []localmodels.EndpointState `json:"endpoints"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return localModelsMsg{host: r.Host, err: fmt.Errorf("%s: %w", method, err)}
		}
		// list and detect answer the whole table; set, add and remove answer
		// one endpoint, so the page rereads.
		return localModelsMsg{host: r.Host, rows: res.Endpoints, list: res.Endpoints != nil}
	}
}

// localModelsUnsupported is an old serve with no local_models.* methods.
func localModelsUnsupported(err error) bool {
	if errors.Is(err, usecase.ErrRPCUnsupported) {
		return true
	}
	return err != nil && strings.Contains(err.Error(), "unknown method")
}

func (m *Model) enterLocalModels() tea.Cmd {
	remotes := agentAPIRemotes(m.cfg)
	if len(remotes) == 0 {
		return nil
	}
	if m.agentAPICursor < 0 || m.agentAPICursor >= len(remotes) {
		m.agentAPICursor = 0
	}
	r := remotes[m.agentAPICursor]
	m.localModels = &localModelsView{remote: r, loading: true}
	m.state = viewStateLocalModels
	return localModelsCmd(r, "local_models.list", map[string]any{})
}

// localModelsEventFetch rereads the open page when serve says the table changed.
func (m *Model) localModelsEventFetch(host string) tea.Cmd {
	v := m.localModels
	if v == nil || v.remote.Host != host || m.state != viewStateLocalModels {
		return nil
	}
	return localModelsCmd(v.remote, "local_models.list", map[string]any{})
}

func (v *localModelsView) selected() (localmodels.EndpointState, bool) {
	if v == nil || v.cursor < 0 || v.cursor >= len(v.rows) {
		return localmodels.EndpointState{}, false
	}
	return v.rows[v.cursor], true
}

func (m *Model) handleLocalModelsUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	km, ok := msg.(tea.KeyPressMsg)
	v := m.localModels
	if !ok || v == nil {
		return m, nil
	}
	key := km.String()
	if v.adding {
		return m, v.handleAddKey(km, key)
	}
	if v.confirm != "" {
		switch key {
		case "y", "enter":
			method, params := v.confirmMethod, v.confirmParams
			v.confirm, v.confirmMethod, v.confirmParams = "", "", nil
			v.loading = true
			return m, localModelsCmd(v.remote, method, params)
		case "n", "esc", "q":
			v.confirm = ""
		}
		return m, nil
	}
	switch key {
	case "esc", "q":
		m.state = viewStateAgentAPI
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
		v.loading, v.notice = true, ""
		return m, localModelsCmd(v.remote, "local_models.list", map[string]any{})
	case "a":
		v.adding, v.url, v.notice = true, "", ""
	case "d":
		v.loading, v.notice = true, "detecting…"
		return m, localModelsCmd(v.remote, "local_models.detect", map[string]any{})
	case "space", "L", "x":
		row, ok := v.selected()
		if !ok {
			return m, nil
		}
		method, params, confirm := localModelsKey(key, row)
		if method == "" {
			return m, nil
		}
		if confirm != "" {
			v.confirm, v.confirmMethod, v.confirmParams = confirm, method, params
			return m, nil
		}
		v.loading = true
		return m, localModelsCmd(v.remote, method, params)
	}
	return m, nil
}

// handleAddKey edits the URL form: enter adds, esc cancels.
func (v *localModelsView) handleAddKey(km tea.KeyPressMsg, key string) tea.Cmd {
	switch key {
	case "esc":
		v.adding = false
	case "enter":
		url := strings.TrimSpace(v.url)
		if url == "" {
			return nil
		}
		v.adding, v.loading = false, true
		return localModelsCmd(v.remote, "local_models.add", map[string]any{"base_url": url})
	case "backspace":
		if r := []rune(v.url); len(r) > 0 {
			v.url = string(r[:len(r)-1])
		}
	case "space":
		// URLs hold no spaces.
	default:
		if t := km.Key().Text; t != "" {
			v.url += t
		}
	}
	return nil
}

// routeLocalModelsMsg applies local_models.* results on any view; answers for
// another host or a closed page are dropped.
func (m *Model) routeLocalModelsMsg(msg tea.Msg) (tea.Model, tea.Cmd) {
	v := m.localModels
	lm, ok := msg.(localModelsMsg)
	if !ok || v == nil || v.remote.Host != lm.host {
		return m, nil
	}
	v.loading = false
	if lm.err != nil {
		if localModelsUnsupported(lm.err) {
			v.old, v.err = true, "update the host"
		} else {
			v.err = lm.err.Error()
		}
		return m, nil
	}
	v.old, v.err = false, ""
	if lm.list {
		v.rows = lm.rows
		if v.cursor >= len(v.rows) {
			v.cursor = 0
		}
		if v.notice == "detecting…" {
			v.notice = ""
		}
		return m, nil
	}
	// A single-endpoint answer: read the table again.
	return m, localModelsCmd(v.remote, "local_models.list", map[string]any{})
}

func (m *Model) renderLocalModelsView() string {
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	errStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	selStyle := lipgloss.NewStyle().Background(lipgloss.Color("236"))

	v := m.localModels
	if v == nil {
		return docStyle.Render("\n  No remote selected.\n")
	}
	host := v.remote.Host
	if v.remote.Name != "" {
		host = v.remote.Name
	}
	var b strings.Builder
	b.WriteString("\n  " + titleStyle.Render("Local models on "+host) + "\n\n")
	if v.confirm != "" {
		b.WriteString("  " + v.confirm + "\n\n  " + dimStyle.Render("y confirm  n cancel") + "\n")
		return docStyle.Render(b.String())
	}
	if v.adding {
		b.WriteString("  Base URL: " + v.url + "▏\n\n  " + dimStyle.Render("enter add  esc cancel") + "\n")
		return docStyle.Render(b.String())
	}
	if len(v.rows) == 0 && v.loading {
		b.WriteString("  " + dimStyle.Render("Reading local models…") + "\n")
	} else if len(v.rows) == 0 && !v.old {
		b.WriteString("  " + dimStyle.Render("No endpoints. d detects, a adds a URL.") + "\n")
	}
	for i, e := range v.rows {
		line := "  " + localModelRow(e)
		if i == v.cursor {
			line = selStyle.Render(line)
		}
		b.WriteString(line + "\n")
	}
	if e, ok := v.selected(); ok && len(e.Observed) > 0 {
		ids := make([]string, 0, len(e.Observed))
		for _, o := range e.Observed {
			ids = append(ids, o.ID)
		}
		b.WriteString("\n  " + dimStyle.Render("models: "+strings.Join(ids, ", ")) + "\n")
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
	b.WriteString("\n  " + dimStyle.Render("space enable/disable  L lean/full  a add URL  x remove  d detect  r refresh  esc back") + "\n")
	return docStyle.Render(b.String())
}
