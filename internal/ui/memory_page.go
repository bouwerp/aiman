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
	"github.com/bouwerp/aiman/internal/usecase"
)

// memoryRPCTimeout covers the SSH round trip and a recall through the engine.
const memoryRPCTimeout = 60 * time.Second

// memoryRPC calls one method on a remote's agent API. Tests replace it.
var memoryRPC = func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
	return usecase.ServeRPC(ctx, dialRemoteSSH(r), method, params)
}

// memHostPick is the picker's last entry: a recall with no repo.
const memHostPick = "host"

type memStatus struct {
	Enabled bool `json:"enabled"`
	Engine  struct {
		Healthy bool   `json:"healthy"`
		Version string `json:"version"`
		State   string `json:"state"`
		Error   string `json:"error"`
	} `json:"engine"`
	LLM   string `json:"llm"`
	Queue struct {
		Queued int `json:"queued"`
		Held   int `json:"held"`
		Sent   int `json:"sent"`
		Failed int `json:"failed"`
	} `json:"queue"`
	Today struct {
		Tokens int64 `json:"tokens"`
		Cap    int64 `json:"cap"`
	} `json:"today"`
	Banks []struct {
		ID        string `json:"id"`
		Documents int    `json:"documents"`
		Facts     int    `json:"facts"`
	} `json:"banks"`
	RecallFailed24h int `json:"recall_failed_24h"`
}

type memItem struct {
	ID   string `json:"id"`
	Bank string `json:"bank"`
	Type string `json:"type"`
	Text string `json:"text"`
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
		raw, err := memoryRPC(ctx, r, "memory.status", map[string]any{})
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
		params := map[string]any{"query": query}
		if repo != "" {
			params["repo"] = repo
		}
		out := memPageRecallMsg{host: r.Host}
		raw, err := memoryRPC(ctx, r, "memory.recall", params)
		if err == nil {
			var a struct {
				Items []memItem `json:"items"`
			}
			if err = json.Unmarshal(raw, &a); err == nil {
				out.items = a.Items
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
		_, err := memoryRPC(ctx, r, "memory.forget", map[string]any{"bank": it.Bank, "id": it.ID})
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
		v.notice = "forgot " + msg.id
	}
	return m, nil
}

// repoPicks lists the repo banks as owner/name, then the host entry.
func (v *memoryPageView) repoPicks() []string {
	var out []string
	if v.status != nil {
		for _, b := range v.status.Banks {
			if s, ok := strings.CutPrefix(b.ID, "repo:"); ok {
				out = append(out, strings.Replace(s, "__", "/", 1))
			}
		}
	}
	return append(out, memHostPick)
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
		b.WriteString(titleStyle.Render("Memory: pick a remote") + "\n\n")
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
	b.WriteString(titleStyle.Render("Memory on "+v.remote.Name) + "\n\n")
	if v.loading {
		b.WriteString(dim.Render("loading...") + "\n")
	}
	if v.err != "" {
		b.WriteString(errStyle.Render(v.err) + "\n")
	}
	if s := v.status; s != nil {
		health := "healthy"
		if !s.Engine.Healthy {
			health = "unhealthy"
		}
		fmt.Fprintf(&b, "engine %s (%s)  llm %s\n", s.Engine.Version, health, s.LLM)
		if s.Engine.State != "" {
			fmt.Fprintf(&b, "engine state %s\n", s.Engine.State)
			if s.Engine.Error != "" {
				b.WriteString(errStyle.Render(s.Engine.Error) + "\n")
			}
		}
		fmt.Fprintf(&b, "queue: queued %d  held %d  sent %d  failed %d\n",
			s.Queue.Queued, s.Queue.Held, s.Queue.Sent, s.Queue.Failed)
		fmt.Fprintf(&b, "today: %d/%d tokens\n", s.Today.Tokens, s.Today.Cap)
		for _, bk := range s.Banks {
			fmt.Fprintf(&b, "  %s  documents %d  facts %d\n", bk.ID, bk.Documents, bk.Facts)
		}
		fmt.Fprintf(&b, "recall failures 24h %d\n", s.RecallFailed24h)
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
		fmt.Fprintf(&b, "%s%s  %s\n", cur, it.Text, dim.Render(it.Bank))
	}
	if v.confirm && v.cursor < len(v.results) {
		it := v.results[v.cursor]
		b.WriteString("\n" + errStyle.Render(fmt.Sprintf("Forget %s from %s? y/n", it.ID, it.Bank)) + "\n")
	}
	if v.notice != "" {
		b.WriteString("\n" + v.notice + "\n")
	}
	b.WriteString("\n" + dim.Render("/ search · tab repo · j/k move · d forget · r reread · esc back"))
	return docStyle.Render(b.String())
}
