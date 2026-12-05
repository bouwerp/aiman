package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/usecase"
)

const artifactDefaultsRPCTimeout = 30 * time.Second

// artifactDefaultsApplyNote is shown under the list on every page.
const artifactDefaultsApplyNote = "Changes apply to new pages only. Existing pages keep their sharing."

// artifactDefaultsRPC calls one artifact.defaults* method on a remote's agent
// API. Tests replace it.
// Each method is a literal so the rpc allowlist test can see every call site.
var artifactDefaultsRPC = func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
	d := dialRemoteSSH(r)
	switch method {
	case "artifact.defaults":
		return usecase.ServeRPC(ctx, d, "artifact.defaults", params)
	case "artifact.defaults_set":
		return usecase.ServeRPC(ctx, d, "artifact.defaults_set", params)
	default:
		return nil, fmt.Errorf("unknown artifact defaults method %q", method)
	}
}

// artifactDefaults is the answer of artifact.defaults and artifact.defaults_set.
type artifactDefaults struct {
	Share struct {
		Emails  []string `json:"emails"`
		Domains []string `json:"domains"`
	} `json:"share"`
	DesignPages bool   `json:"design_pages"`
	Note        string `json:"note"`
}

type artifactDefaultsMsg struct {
	host string
	res  artifactDefaults
	// set is true for the answer to a change.
	set bool
	err error
}

// artifactDefaultsView is Admin Menu → Artifacts: the default sharing of new
// artifacts on one remote. With more than one remote the page starts on a
// remote list.
type artifactDefaultsView struct {
	remotes    []config.Remote
	picking    bool
	pickCursor int

	remote      config.Remote
	loaded      bool
	emails      []string
	domains     []string
	designPages bool
	note        string

	cursor int
	// busy is true while a call is in flight; the page sends one at a time.
	busy   bool
	err    string
	notice string
	// old is set when the host's serve has no artifact.defaults methods.
	old bool
	// adding is true while the add input is open.
	adding bool
	input  string
}

// artifactDefaultsRowKind tells what a list row holds.
type artifactDefaultsRowKind int

const (
	artifactRowEmail artifactDefaultsRowKind = iota
	artifactRowDomain
	artifactRowDesignPages
)

type artifactDefaultsRow struct {
	kind  artifactDefaultsRowKind
	value string
}

// rows lists each email, each domain, then the design pages row.
func (v *artifactDefaultsView) rows() []artifactDefaultsRow {
	out := make([]artifactDefaultsRow, 0, len(v.emails)+len(v.domains)+1)
	for _, e := range v.emails {
		out = append(out, artifactDefaultsRow{kind: artifactRowEmail, value: e})
	}
	for _, d := range v.domains {
		out = append(out, artifactDefaultsRow{kind: artifactRowDomain, value: d})
	}
	return append(out, artifactDefaultsRow{kind: artifactRowDesignPages})
}

func (v *artifactDefaultsView) hostLabel() string {
	if v.remote.Name != "" {
		return v.remote.Name
	}
	return v.remote.Host
}

func artifactDefaultsCmd(r config.Remote, method string, params map[string]any) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), artifactDefaultsRPCTimeout)
		defer cancel()
		set := method == "artifact.defaults_set"
		raw, err := artifactDefaultsRPC(ctx, r, method, params)
		if err != nil {
			return artifactDefaultsMsg{host: r.Host, set: set, err: err}
		}
		var res artifactDefaults
		if err := json.Unmarshal(raw, &res); err != nil {
			return artifactDefaultsMsg{host: r.Host, set: set, err: fmt.Errorf("%s: %w", method, err)}
		}
		return artifactDefaultsMsg{host: r.Host, set: set, res: res}
	}
}

// artifactDefaultsUnsupported is an old serve with no artifact.defaults methods.
func artifactDefaultsUnsupported(err error) bool {
	if errors.Is(err, usecase.ErrRPCUnsupported) {
		return true
	}
	return err != nil && strings.Contains(err.Error(), "unknown method")
}

// enterArtifactDefaults opens the page: the remote list when there is more
// than one remote, else that remote's defaults.
func (m *Model) enterArtifactDefaults() tea.Cmd {
	remotes := config.UniqueRemotes(agentAPIRemotes(m.cfg))
	m.artifactDefaults = &artifactDefaultsView{remotes: remotes}
	m.state = viewStateArtifactDefaults
	if len(remotes) == 1 {
		return m.artifactDefaults.open(remotes[0])
	}
	m.artifactDefaults.picking = true
	return nil
}

// open selects a remote and reads its defaults.
func (v *artifactDefaultsView) open(r config.Remote) tea.Cmd {
	*v = artifactDefaultsView{remotes: v.remotes, pickCursor: v.pickCursor, remote: r, busy: true}
	return artifactDefaultsCmd(r, "artifact.defaults", map[string]any{})
}

// send starts one call; it does nothing while another call is in flight.
func (v *artifactDefaultsView) send(method string, params map[string]any) tea.Cmd {
	if v.busy {
		return nil
	}
	v.busy, v.err, v.notice = true, "", ""
	return artifactDefaultsCmd(v.remote, method, params)
}

func (m *Model) handleArtifactDefaultsUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	km, ok := msg.(tea.KeyPressMsg)
	v := m.artifactDefaults
	if !ok || v == nil {
		return m, nil
	}
	key := km.String()
	if v.picking {
		return m, m.handleArtifactDefaultsPick(key)
	}
	if v.adding {
		return m, v.handleAddKey(km, key)
	}
	rows := v.rows()
	switch key {
	case "esc", "q":
		if len(v.remotes) > 1 {
			v.picking = true
			return m, nil
		}
		m.state = viewStateMenu
		return m, nil
	case "up", "k":
		if v.cursor > 0 {
			v.cursor--
		}
	case "down", "j":
		if v.cursor < len(rows)-1 {
			v.cursor++
		}
	case "r":
		return m, v.send("artifact.defaults", map[string]any{})
	case "a":
		if v.loaded && !v.busy {
			v.adding, v.input, v.err, v.notice = true, "", "", ""
		}
	case "d":
		if !v.loaded || v.cursor >= len(rows) {
			return m, nil
		}
		row := rows[v.cursor]
		switch row.kind {
		case artifactRowEmail:
			return m, v.send("artifact.defaults_set", map[string]any{"emails": artifactListWithout(v.emails, row.value)})
		case artifactRowDomain:
			return m, v.send("artifact.defaults_set", map[string]any{"domains": artifactListWithout(v.domains, row.value)})
		}
	case "space", "enter":
		if !v.loaded || v.cursor >= len(rows) || rows[v.cursor].kind != artifactRowDesignPages {
			return m, nil
		}
		return m, v.send("artifact.defaults_set", map[string]any{"design_pages": !v.designPages})
	}
	return m, nil
}

// handleArtifactDefaultsPick moves on the remote list; enter opens a remote.
func (m *Model) handleArtifactDefaultsPick(key string) tea.Cmd {
	v := m.artifactDefaults
	switch key {
	case "esc", "q":
		m.state = viewStateMenu
	case "up", "k":
		if v.pickCursor > 0 {
			v.pickCursor--
		}
	case "down", "j":
		if v.pickCursor < len(v.remotes)-1 {
			v.pickCursor++
		}
	case "enter":
		if v.pickCursor < len(v.remotes) {
			return v.open(v.remotes[v.pickCursor])
		}
	}
	return nil
}

// handleAddKey edits the add input: text with @ is an email, else a domain.
func (v *artifactDefaultsView) handleAddKey(km tea.KeyPressMsg, key string) tea.Cmd {
	switch key {
	case "esc":
		v.adding = false
	case "enter":
		value := strings.ToLower(strings.TrimSpace(v.input))
		if value == "" {
			return nil
		}
		v.adding = false
		if strings.Contains(value, "@") {
			if slices.Contains(v.emails, value) {
				v.notice = value + " is already in the list."
				return nil
			}
			return v.send("artifact.defaults_set", map[string]any{"emails": append(slices.Clone(v.emails), value)})
		}
		if slices.Contains(v.domains, value) {
			v.notice = value + " is already in the list."
			return nil
		}
		return v.send("artifact.defaults_set", map[string]any{"domains": append(slices.Clone(v.domains), value)})
	case "backspace":
		if r := []rune(v.input); len(r) > 0 {
			v.input = string(r[:len(r)-1])
		}
	case "space":
		// Emails and domains hold no spaces.
	default:
		if t := km.Key().Text; t != "" {
			v.input += t
		}
	}
	return nil
}

// artifactListWithout returns a copy of list with value removed; never nil, so the RPC
// gets an empty list that clears the kind.
func artifactListWithout(list []string, value string) []string {
	out := make([]string, 0, len(list))
	for _, s := range list {
		if s != value {
			out = append(out, s)
		}
	}
	return out
}

// routeArtifactDefaultsMsg applies artifact.defaults* results on any view;
// answers for another host or a closed page are dropped.
func (m *Model) routeArtifactDefaultsMsg(msg tea.Msg) (tea.Model, tea.Cmd) {
	am, ok := msg.(artifactDefaultsMsg)
	v := m.artifactDefaults
	if !ok || v == nil || v.remote.Host != am.host {
		return m, nil
	}
	v.busy = false
	if am.err != nil {
		if artifactDefaultsUnsupported(am.err) {
			v.old, v.err = true, "serve on "+v.hostLabel()+" is too old. Update it from the Agent API page."
		} else {
			v.err = am.err.Error()
		}
		return m, nil
	}
	v.old, v.err, v.loaded = false, "", true
	v.emails = am.res.Share.Emails
	v.domains = am.res.Share.Domains
	v.designPages = am.res.DesignPages
	v.note = am.res.Note
	if n := len(v.rows()); v.cursor >= n {
		v.cursor = n - 1
	}
	if am.set {
		v.notice = "Saved."
	}
	return m, nil
}

func (m *Model) renderArtifactDefaultsView() string {
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	headStyle := lipgloss.NewStyle().Bold(true)
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	errStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	selStyle := lipgloss.NewStyle().Background(lipgloss.Color("236"))

	v := m.artifactDefaults
	if v == nil {
		return docStyle.Render("\n  No remote selected.\n")
	}
	var b strings.Builder
	if v.picking {
		b.WriteString("\n  " + titleStyle.Render("Artifact sharing") + "\n\n")
		if len(v.remotes) == 0 {
			b.WriteString("  " + dimStyle.Render("No remotes. Add one in Manage Remote Servers.") + "\n")
		}
		for i, r := range v.remotes {
			label := r.Host
			if r.Name != "" {
				label = r.Name + "  " + dimStyle.Render(r.Host)
			}
			line := "  " + label
			if i == v.pickCursor {
				line = selStyle.Render(line)
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("\n  " + dimStyle.Render("enter open  esc back") + "\n")
		return docStyle.Render(b.String())
	}

	b.WriteString("\n  " + titleStyle.Render("Artifact sharing on "+v.hostLabel()) + "\n\n")
	b.WriteString("  " + dimStyle.Render("New artifacts on this host start shared with these emails and domains.") + "\n\n")
	if v.adding {
		b.WriteString("  Email or domain: " + v.input + "▏\n\n  " + dimStyle.Render("enter add  esc cancel") + "\n")
		return docStyle.Render(b.String())
	}
	if !v.loaded {
		if v.busy {
			b.WriteString("  " + dimStyle.Render("Reading sharing defaults…") + "\n")
		}
	} else {
		rows := v.rows()
		if len(v.emails)+len(v.domains) == 0 {
			b.WriteString("  " + dimStyle.Render("No default viewers. New pages are private to the owners.") + "\n\n")
		}
		for i, row := range rows {
			var line string
			switch row.kind {
			case artifactRowEmail:
				line = "  email   " + row.value
			case artifactRowDomain:
				line = "  domain  " + row.value
			case artifactRowDesignPages:
				state := "private"
				if v.designPages {
					state = "shared"
				}
				line = "  " + headStyle.Render("Design pages and review briefs: ") + state
			}
			if i == v.cursor {
				line = selStyle.Render(line)
			}
			b.WriteString(line + "\n")
		}
		if v.busy {
			b.WriteString("\n  " + dimStyle.Render("Saving…") + "\n")
		}
	}
	if v.notice != "" {
		b.WriteString("\n  " + v.notice + "\n")
	}
	if v.err != "" {
		b.WriteString("\n  " + errStyle.Render(v.err) + "\n")
	}
	b.WriteString("\n")
	if v.note != "" {
		b.WriteString("  " + dimStyle.Render(v.note) + "\n")
	}
	b.WriteString("  " + dimStyle.Render(artifactDefaultsApplyNote) + "\n")
	b.WriteString("\n  " + dimStyle.Render("a add  d delete  space toggle design pages  r reload  esc back") + "\n")
	return docStyle.Render(b.String())
}
