package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/usecase"
)

// memoryRPCTimeout covers the SSH round trip and one notes call.
const memoryRPCTimeout = 60 * time.Second

// memoryRPC calls one method on a remote's agent API. Tests replace it.
var memoryRPC = func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
	return usecase.ServeRPC(ctx, dialRemoteSSH(r), method, params)
}

// memHostPick is the picker's last entry: a search with no repo.
const memHostPick = "all"

// noteTiers counts one bank's notes by tier.
type noteTiers struct {
	Hot     int `json:"hot"`
	Warm    int `json:"warm"`
	Cold    int `json:"cold"`
	Archive int `json:"archive"`
}

// memStatus is the context.stats answer the page shows.
type memStatus struct {
	Enabled bool `json:"enabled"`
	Stats   struct {
		Notes int   `json:"notes"`
		Bytes int64 `json:"bytes"`
	} `json:"stats"`
	Banks   map[string]noteTiers `json:"banks"`
	Stale   int                  `json:"stale"`
	Tainted int                  `json:"tainted"`
}

// memItem is one context.find hit.
type memItem struct {
	ID    string `json:"id"`
	Type  string `json:"type"`
	Title string `json:"title"`
	Tier  string `json:"tier"`
	Taint string `json:"taint"`
	Age   string `json:"age"`
}

type memoryPageView struct {
	remotes []config.Remote
	picking bool
	pick    int
	remote  config.Remote

	loading bool
	status  *memStatus
	err     string

	searching bool
	query     string
	repoIdx   int
	searched  bool
	results   []memItem
	cursor    int
	confirm   bool
	notice    string
}

type memPageStatusMsg struct {
	host   string
	status memStatus
	err    error
}

type memPageRecallMsg struct {
	host  string
	items []memItem
	err   error
}

type memPageForgetMsg struct {
	host string
	id   string
	err  error
}

// memoryErrText renders an RPC error with its code when it has one.
func memoryErrText(err error) string {
	var re *usecase.RPCError
	if errors.As(err, &re) && re.Code != "" {
		return fmt.Sprintf("%s (%s)", re.Message, re.Code)
	}
	return err.Error()
}

func (m *Model) enterMemoryPage() tea.Cmd {
	remotes := agentAPIRemotes(m.cfg)
	m.state = viewStateMemory
	if len(remotes) == 0 {
		m.memPage = &memoryPageView{}
		return nil
	}
	v := &memoryPageView{remotes: remotes}
	m.memPage = v
	if len(remotes) > 1 {
		v.picking = true
		return nil
	}
	return m.memoryOpenRemote(remotes[0])
}

func (m *Model) memoryOpenRemote(r config.Remote) tea.Cmd {
	v := m.memPage
	*v = memoryPageView{remotes: v.remotes, remote: r, loading: true}
	return memoryStatusCmd(r)
}

func memoryStatusCmd(r config.Remote) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), memoryRPCTimeout)
		defer cancel()
		out := memPageStatusMsg{host: r.Host}
		raw, err := memoryRPC(ctx, r, "context.stats", map[string]any{})
		if err == nil {
			err = json.Unmarshal(raw, &out.status)
		}
		out.err = err
		return out
	}
}

func memoryRecallCmd(r config.Remote, query, repo string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), memoryRPCTimeout)
		defer cancel()
		params := map[string]any{"text": query}
		if repo != "" {
			params["repo"] = repo
		}
		out := memPageRecallMsg{host: r.Host}
		raw, err := memoryRPC(ctx, r, "context.find", params)
		if err == nil {
			var a struct {
				Hits []memItem `json:"hits"`
			}
			if err = json.Unmarshal(raw, &a); err == nil {
				out.items = a.Hits
			}
		}
		out.err = err
		return out
	}
}

func memoryForgetCmd(r config.Remote, it memItem) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), memoryRPCTimeout)
		defer cancel()
		_, err := memoryRPC(ctx, r, "context.forget", map[string]any{"id": it.ID})
		return memPageForgetMsg{host: r.Host, id: it.ID, err: err}
	}
}

// routeMemoryPageMsg applies a result to the page whatever view is shown,
// and never changes m.state.
func (m *Model) routeMemoryPageMsg(msg tea.Msg) (tea.Model, tea.Cmd) {
	v := m.memPage
	if v == nil {
		return m, nil
	}
	switch msg := msg.(type) {
	case memPageStatusMsg:
		if msg.host != v.remote.Host {
			return m, nil
		}
		v.loading = false
		if msg.err != nil {
			v.err = memoryErrText(msg.err)
			return m, nil
		}
		v.err = ""
		v.status = &msg.status
	case memPageRecallMsg:
		if msg.host != v.remote.Host {
			return m, nil
		}
		v.loading = false
		if msg.err != nil {
			v.err = memoryErrText(msg.err)
			return m, nil
		}
		v.err = ""
		v.results, v.cursor, v.searched = msg.items, 0, true
	case memPageForgetMsg:
		if msg.host != v.remote.Host {
			return m, nil
		}
		if msg.err != nil {
			v.err = memoryErrText(msg.err)
			return m, nil
		}
		v.err = ""
		for i, it := range v.results {
			if it.ID == msg.id {
				v.results = append(v.results[:i], v.results[i+1:]...)
				break
			}
		}
		if v.cursor >= len(v.results) && v.cursor > 0 {
			v.cursor--
		}
		v.notice = "forgot " + shortNoteID(msg.id)
	}
	return m, nil
}

// repoPicks lists the repo banks as owner/name, sorted, then the entry for
// every bank.
func (v *memoryPageView) repoPicks() []string {
	var out []string
	if v.status != nil {
		for _, id := range v.bankIDs() {
			if s, ok := strings.CutPrefix(id, "repo:"); ok {
				out = append(out, strings.Replace(s, "__", "/", 1))
			}
		}
	}
	return append(out, memHostPick)
}

// bankIDs lists the status's banks in name order.
func (v *memoryPageView) bankIDs() []string {
	if v.status == nil {
		return nil
	}
	ids := make([]string, 0, len(v.status.Banks))
	for id := range v.status.Banks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func (m *Model) handleMemoryPageUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	km, ok := msg.(tea.KeyPressMsg)
	v := m.memPage
	if !ok || v == nil {
		return m, nil
	}
	key := km.String()
	if v.picking {
		switch key {
		case "esc", "q":
			m.state = viewStateMenu
		case "up", "k":
			if v.pick > 0 {
				v.pick--
			}
		case "down", "j":
			if v.pick < len(v.remotes)-1 {
				v.pick++
			}
		case "enter":
			v.picking = false
			return m, m.memoryOpenRemote(v.remotes[v.pick])
		}
		return m, nil
	}
	if v.searching {
		return m.handleMemorySearchKey(km)
	}
	if v.confirm {
		switch key {
		case "y":
			v.confirm = false
			if v.cursor < len(v.results) {
				return m, memoryForgetCmd(v.remote, v.results[v.cursor])
			}
		case "n", "esc":
			v.confirm = false
		}
		return m, nil
	}
	switch key {
	case "esc", "q":
		if len(v.remotes) > 1 {
			v.picking = true
		} else {
			m.state = viewStateMenu
		}
	case "up", "k":
		if v.cursor > 0 {
			v.cursor--
		}
	case "down", "j":
		if v.cursor < len(v.results)-1 {
			v.cursor++
		}
	case "r":
		v.loading, v.err, v.notice = true, "", ""
		return m, memoryStatusCmd(v.remote)
	case "/":
		v.searching, v.notice, v.query, v.repoIdx = true, "", "", 0
	case "d":
		if v.cursor < len(v.results) {
			v.confirm, v.notice = true, ""
		}
	}
	return m, nil
}

func (m *Model) handleMemorySearchKey(km tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	v := m.memPage
	switch km.String() {
	case "esc":
		v.searching = false
	case "tab":
		v.repoIdx = (v.repoIdx + 1) % len(v.repoPicks())
	case "backspace":
		if r := []rune(v.query); len(r) > 0 {
			v.query = string(r[:len(r)-1])
		}
	case "enter":
		v.searching = false
		q := strings.TrimSpace(v.query)
		if q == "" {
			return m, nil
		}
		picks := v.repoPicks()
		repo := picks[v.repoIdx%len(picks)]
		if repo == memHostPick {
			repo = ""
		}
		v.loading, v.err, v.notice = true, "", ""
		return m, memoryRecallCmd(v.remote, q, repo)
	default:
		if km.Text != "" {
			v.query += km.Text
		}
	}
	return m, nil
}

func (m *Model) renderMemoryPageView() string {
	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	errStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	v := m.memPage
	if v == nil || len(v.remotes) == 0 {
		return docStyle.Render("\n  No remote configured.\n")
	}
	var b strings.Builder
	if v.picking {
		b.WriteString(titleStyle.Render("Notes: pick a remote") + "\n\n")
		for i, r := range v.remotes {
			cur := "  "
			if i == v.pick {
				cur = "> "
			}
			b.WriteString(cur + r.Name + "\n")
		}
		b.WriteString("\n" + dim.Render("j/k move · enter open · esc back"))
		return docStyle.Render(b.String())
	}
	b.WriteString(titleStyle.Render("Notes on "+v.remote.Name) + "\n\n")
	if v.loading {
		b.WriteString(dim.Render("loading...") + "\n")
	}
	if v.err != "" {
		b.WriteString(errStyle.Render(v.err) + "\n")
	}
	if s := v.status; s != nil {
		inject := "on"
		if !s.Enabled {
			inject = "off"
		}
		fmt.Fprintf(&b, "notes %d  (%d bytes)  injection %s  stale %d  tainted %d\n",
			s.Stats.Notes, s.Stats.Bytes, inject, s.Stale, s.Tainted)
		for _, id := range v.bankIDs() {
			c := s.Banks[id]
			fmt.Fprintf(&b, "  %s  hot %d  warm %d  cold %d  archive %d\n", id, c.Hot, c.Warm, c.Cold, c.Archive)
		}
	}
	picks := v.repoPicks()
	cursor := ""
	if v.searching {
		cursor = "_"
	}
	fmt.Fprintf(&b, "\nsearch: %s%s   repo: %s\n", v.query, cursor, picks[v.repoIdx%len(picks)])
	if v.searched && len(v.results) == 0 && v.err == "" {
		b.WriteString(dim.Render("no results") + "\n")
	}
	for i, it := range v.results {
		cur := "  "
		if i == v.cursor {
			cur = "> "
		}
		fmt.Fprintf(&b, "%s[%s] %s · %s  %s\n", cur, shortNoteID(it.ID), it.Type, it.Title, dim.Render(strings.TrimSpace(it.Tier+" "+it.Age)))
	}
	if v.confirm && v.cursor < len(v.results) {
		it := v.results[v.cursor]
		b.WriteString("\n" + errStyle.Render(fmt.Sprintf("Forget note %s (%s)? y/n", shortNoteID(it.ID), it.Title)) + "\n")
	}
	if v.notice != "" {
		b.WriteString("\n" + v.notice + "\n")
	}
	b.WriteString("\n" + dim.Render("/ search · tab repo · j/k move · d forget · r reread · esc back"))
	return docStyle.Render(b.String())
}

// shortNoteID is a note id's first 8 characters, as the pack prints it.
func shortNoteID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}
