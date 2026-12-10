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

// resourcesRPCTimeout covers the SSH round trip and serve's systemd calls.
const resourcesRPCTimeout = 60 * time.Second

// resourcesRPC calls one method on a remote's agent API. Tests replace it.
var resourcesRPC = func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
	return usecase.ServeRPC(ctx, dialRemoteSSH(r), method, params)
}

// Field rows, top to bottom; session rows follow.
const (
	resFieldHigh = iota
	resFieldMax
	resFieldSwap
	resFieldSlice
	resFieldCount
)

var resFieldNames = [resFieldCount]string{"session memory_high", "session memory_max", "session memory_swap_max", "sessions slice memory_high"}

type resSettings struct {
	Source  string `json:"source"`
	Session struct {
		High int64 `json:"memory_high"`
		Max  int64 `json:"memory_max"`
		Swap int64 `json:"memory_swap_max"`
	} `json:"session"`
	Configured struct {
		High string `json:"memory_high"`
		Max  string `json:"memory_max"`
		Swap string `json:"memory_swap_max"`
	} `json:"configured"`
	Slice struct {
		High    int64 `json:"memory_high"`
		Derived bool  `json:"derived"`
	} `json:"sessions_slice"`
	User struct {
		High int64 `json:"memory_high"`
		Max  int64 `json:"memory_max"`
	} `json:"user_slice"`
	// Nested is the form serve sends: configured.session and
	// configured.sessions_slice. Config structs on serve carry no json tags,
	// so the keys may also come as Go field names.
	Nested   resConfiguredNested `json:"-"`
	Warnings []string            `json:"warnings"`
	// Fields of a settings_set answer.
	Applied    []string `json:"applied"`
	Overridden []string `json:"overridden"`
	OverHigh   []string `json:"over_high"`
	Failed     []string `json:"failed"`
	SliceError string   `json:"slice_error"`
}

type resConfiguredNested struct {
	Session       resConfiguredSession `json:"session"`
	SessionsSlice struct {
		High  string `json:"memory_high"`
		High2 string `json:"MemoryHigh"`
	} `json:"sessions_slice"`
}

type resConfiguredSession struct {
	High  string `json:"memory_high"`
	High2 string `json:"MemoryHigh"`
	Max   string `json:"memory_max"`
	Max2  string `json:"MemoryMax"`
	Swap  string `json:"memory_swap_max"`
	Swap2 string `json:"MemorySwapMax"`
}

func firstText(vs ...string) string {
	for _, v := range vs {
		if v != "" {
			return v
		}
	}
	return ""
}

// UnmarshalJSON reads the flat and the nested form of "configured".
func (r *resSettings) UnmarshalJSON(b []byte) error {
	type plain resSettings
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	var n struct {
		Configured resConfiguredNested `json:"configured"`
	}
	if err := json.Unmarshal(b, &n); err != nil {
		// A flat "configured" object has no nested session: not an error.
		n = struct {
			Configured resConfiguredNested `json:"configured"`
		}{}
	}
	*r = resSettings(p)
	c := n.Configured.Session
	r.Nested = n.Configured
	if v := firstText(c.High, c.High2); v != "" {
		r.Configured.High = v
	}
	if v := firstText(c.Max, c.Max2); v != "" {
		r.Configured.Max = v
	}
	if v := firstText(c.Swap, c.Swap2); v != "" {
		r.Configured.Swap = v
	}
	return nil
}

type resSession struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Current int64  `json:"memory_current"`
	High    int64  `json:"memory_high"`
	Max     int64  `json:"memory_max"`
}

type resOverMax struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Held int64  `json:"held"`
}

type resourcesPageView struct {
	remote   config.Remote
	settings resSettings
	sessions []resSession
	cursor   int
	loading  bool
	err      string
	notice   string
	// edits holds fields changed with e and not saved yet.
	edits map[int]string
	// editing is the field row whose text input is open, or -1.
	editing int
	input   string
	// sessEdit is the session row open for L: its high then max.
	sessEdit  bool
	sessStep  int
	sessHigh  string
	overMax   []resOverMax
	lastSave  map[string]any
	lastForce bool
}

type resPageReadMsg struct {
	host     string
	settings resSettings
	sessions []resSession
	err      error
}

type resPageActMsg struct {
	host    string
	save    bool
	answer  *resSettings
	err     error
	cleared string
}

func (m *Model) enterResourcesPage() tea.Cmd {
	remotes := agentAPIRemotes(m.cfg)
	if len(remotes) == 0 {
		return nil
	}
	if m.agentAPICursor < 0 || m.agentAPICursor >= len(remotes) {
		m.agentAPICursor = 0
	}
	r := remotes[m.agentAPICursor]
	m.resPage = &resourcesPageView{remote: r, loading: true, editing: -1, edits: map[int]string{}}
	m.state = viewStateResources
	return m.resourcesReadCmd(r)
}

func (m *Model) resourcesReadCmd(r config.Remote) tea.Cmd {
	budget := m.hostBudget
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), resourcesRPCTimeout)
		defer cancel()
		release, err := budgetAcquire(ctx, budget, r.Host)
		if err != nil {
			return resPageReadMsg{host: r.Host, err: err}
		}
		var out resPageReadMsg
		out.host = r.Host
		raw, err := resourcesRPC(ctx, r, "resources.settings", map[string]any{})
		if err == nil {
			err = json.Unmarshal(raw, &out.settings)
		}
		if err != nil {
			release(callTimedOut(err))
			out.err = err
			return out
		}
		raw, err = resourcesRPC(ctx, r, "resources.get", map[string]any{})
		release(callTimedOut(err))
		if err == nil {
			var res struct {
				Resources struct {
					Sessions []resSession `json:"sessions"`
				} `json:"resources"`
			}
			if err = json.Unmarshal(raw, &res); err == nil {
				out.sessions = res.Resources.Sessions
			}
		}
		out.err = err
		return out
	}
}

func resourcesActCmd(r config.Remote, method string, params map[string]any, save bool, cleared string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), resourcesRPCTimeout)
		defer cancel()
		raw, err := resourcesRPC(ctx, r, method, params)
		msg := resPageActMsg{host: r.Host, save: save, cleared: cleared, err: err}
		if err == nil && save {
			var a resSettings
			if json.Unmarshal(raw, &a) == nil {
				msg.answer = &a
			}
		}
		return msg
	}
}

// routeResourcesPageMsg applies results on any view; a closed page or another
// host drops them.
func (m *Model) routeResourcesPageMsg(msg tea.Msg) (tea.Model, tea.Cmd) {
	v := m.resPage
	switch msg := msg.(type) {
	case resPageReadMsg:
		if v == nil || v.remote.Host != msg.host {
			return m, nil
		}
		v.loading = false
		if msg.err != nil {
			v.err = msg.err.Error()
			return m, nil
		}
		v.err = ""
		v.settings, v.sessions = msg.settings, msg.sessions
		if max := resFieldCount + len(v.sessions) - 1; v.cursor > max {
			v.cursor = max
		}
	case resPageActMsg:
		if v == nil || v.remote.Host != msg.host {
			return m, nil
		}
		v.overMax = nil
		if msg.err != nil {
			v.err = msg.err.Error()
			var re *usecase.RPCError
			if msg.save && errors.As(msg.err, &re) && len(re.Data) > 0 {
				var d struct {
					OverMax []resOverMax `json:"over_max"`
				}
				if json.Unmarshal(re.Data, &d) == nil {
					v.overMax = d.OverMax
				}
			}
			return m, nil
		}
		v.err = ""
		if msg.save {
			v.edits = map[int]string{}
			v.lastSave = nil
			if msg.answer != nil {
				v.notice = resSaveNotice(*msg.answer)
			}
		} else {
			v.notice = "cleared override of " + msg.cleared
		}
		return m, m.resourcesReadCmd(v.remote)
	}
	return m, nil
}

func resSaveNotice(a resSettings) string {
	parts := []string{fmt.Sprintf("saved: applied %d", len(a.Applied))}
	for _, p := range []struct {
		k string
		v []string
	}{{"overridden", a.Overridden}, {"over high", a.OverHigh}, {"failed", a.Failed}} {
		if len(p.v) > 0 {
			parts = append(parts, p.k+" "+strings.Join(p.v, ", "))
		}
	}
	if a.SliceError != "" {
		parts = append(parts, "slice error: "+a.SliceError)
	}
	return strings.Join(parts, "; ")
}

// resSizeText renders bytes the way a limit is typed: whole GiB as 12G.
func resSizeText(n int64) string {
	const g = int64(1) << 30
	const mb = int64(1) << 20
	switch {
	case n <= 0:
		return "none"
	case n%g == 0:
		return fmt.Sprintf("%dG", n/g)
	case n%mb == 0:
		return fmt.Sprintf("%dM", n/mb)
	}
	return fmt.Sprintf("%.1fG", float64(n)/float64(g))
}

// fieldValue is the text shown and edited for a field row.
func (v *resourcesPageView) fieldValue(i int) string {
	if e, ok := v.edits[i]; ok {
		return e
	}
	switch i {
	case resFieldHigh:
		if v.settings.Configured.High != "" {
			return v.settings.Configured.High
		}
		return resSizeText(v.settings.Session.High)
	case resFieldMax:
		if v.settings.Configured.Max != "" {
			return v.settings.Configured.Max
		}
		return resSizeText(v.settings.Session.Max)
	case resFieldSwap:
		if v.settings.Configured.Swap != "" {
			return v.settings.Configured.Swap
		}
		return resSizeText(v.settings.Session.Swap)
	}
	if sl := v.settings.Nested.SessionsSlice; firstText(sl.High, sl.High2) != "" {
		return firstText(sl.High, sl.High2)
	}
	if v.settings.Slice.Derived {
		return "derived"
	}
	return resSizeText(v.settings.Slice.High)
}

func (v *resourcesPageView) saveParams(force bool) map[string]any {
	sess := map[string]any{}
	_, eh := v.edits[resFieldHigh]
	_, em := v.edits[resFieldMax]
	if eh || em {
		sess["memory_high"] = v.fieldValue(resFieldHigh)
		sess["memory_max"] = v.fieldValue(resFieldMax)
	}
	if _, ok := v.edits[resFieldSwap]; ok {
		sess["memory_swap_max"] = v.edits[resFieldSwap]
	}
	p := map[string]any{}
	if len(sess) > 0 {
		p["session"] = sess
	}
	if e, ok := v.edits[resFieldSlice]; ok {
		p["sessions_slice"] = map[string]any{"memory_high": e}
	}
	if force {
		p["force"] = true
	}
	return p
}

func (m *Model) handleResourcesUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	km, ok := msg.(tea.KeyPressMsg)
	v := m.resPage
	if !ok || v == nil {
		return m, nil
	}
	key := km.String()
	if v.editing >= 0 || v.sessEdit {
		switch key {
		case "esc":
			v.editing, v.sessEdit, v.input = -1, false, ""
		case "enter":
			if v.sessEdit {
				if v.sessStep == 0 {
					v.sessHigh, v.input, v.sessStep = v.input, "", 1
					return m, nil
				}
				s := v.sessions[v.cursor-resFieldCount]
				p := map[string]any{"session": s.ID, "memory_high": v.sessHigh, "memory_max": v.input}
				v.sessEdit, v.input = false, ""
				v.notice = ""
				return m, resourcesActCmd(v.remote, "session.limits", p, false, s.Name)
			}
			v.edits[v.editing] = strings.TrimSpace(v.input)
			v.editing, v.input = -1, ""
		case "backspace":
			if r := []rune(v.input); len(r) > 0 {
				v.input = string(r[:len(r)-1])
			}
		default:
			if km.Text != "" {
				v.input += km.Text
			}
		}
		return m, nil
	}
	last := resFieldCount + len(v.sessions) - 1
	switch key {
	case "esc", "q":
		m.state = viewStateAgentAPI
	case "up", "k":
		if v.cursor > 0 {
			v.cursor--
		}
	case "down", "j":
		if v.cursor < last {
			v.cursor++
		}
	case "r":
		v.loading, v.notice = true, ""
		return m, m.resourcesReadCmd(v.remote)
	case "e":
		if v.cursor < resFieldCount {
			v.editing, v.input = v.cursor, v.fieldValue(v.cursor)
			if v.cursor == resFieldSlice && v.input == "derived" {
				v.input = ""
			}
		}
	case "s":
		p := v.saveParams(false)
		if len(p) == 0 {
			v.notice = "nothing edited"
			return m, nil
		}
		v.lastSave, v.notice = p, ""
		return m, resourcesActCmd(v.remote, "resources.settings_set", p, true, "")
	case "f":
		if len(v.overMax) > 0 && v.lastSave != nil {
			p := map[string]any{}
			for k, val := range v.lastSave {
				p[k] = val
			}
			p["force"] = true
			return m, resourcesActCmd(v.remote, "resources.settings_set", p, true, "")
		}
	case "L":
		if v.cursor >= resFieldCount {
			v.sessEdit, v.sessStep = true, 0
			v.input = resSizeText(v.sessions[v.cursor-resFieldCount].High)
		}
	case "x":
		if v.cursor >= resFieldCount {
			s := v.sessions[v.cursor-resFieldCount]
			v.notice = ""
			return m, resourcesActCmd(v.remote, "session.limits", map[string]any{"session": s.ID, "clear": true}, false, s.Name)
		}
	}
	return m, nil
}

func (m *Model) renderResourcesView() string {
	title := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	bad := lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)
	sel := lipgloss.NewStyle().Background(lipgloss.Color("236"))
	v := m.resPage
	if v == nil {
		return docStyle.Render("")
	}
	var b strings.Builder
	b.WriteString("\n  " + title.Render("Resources on "+v.remote.Host) + "\n\n")
	if v.loading {
		b.WriteString("  " + dim.Render("Loading…") + "\n")
	}
	s := v.settings
	b.WriteString(fmt.Sprintf("  source: %s   user slice: high %s, max %s\n", s.Source, resSizeText(s.User.High), resSizeText(s.User.Max)))
	b.WriteString(fmt.Sprintf("  session defaults: high %s, max %s, swap %s\n\n", resSizeText(s.Session.High), resSizeText(s.Session.Max), resSizeText(s.Session.Swap)))
	for _, w := range s.Warnings {
		b.WriteString("  " + bad.Render("warning: "+w) + "\n")
	}
	for i := 0; i < resFieldCount; i++ {
		val := v.fieldValue(i)
		if v.editing == i {
			val = v.input + "▏"
		} else if _, ok := v.edits[i]; ok {
			val += " *"
		}
		line := fmt.Sprintf("  %-28s %s", resFieldNames[i], val)
		if i == v.cursor {
			line = sel.Render(line)
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("\n  " + dim.Render(fmt.Sprintf("%-20s %-10s %-10s %s", "Session", "Used", "High", "Max")) + "\n")
	for i, ss := range v.sessions {
		name := ss.Name
		if name == "" {
			name = ss.ID
		}
		line := fmt.Sprintf("  %-20s %-10s %-10s %s", truncatePad(name, 20), resSizeText(ss.Current), resSizeText(ss.High), resSizeText(ss.Max))
		if v.sessEdit && v.cursor == resFieldCount+i {
			label := "high"
			if v.sessStep == 1 {
				label = "max"
			}
			line += "   " + label + ": " + v.input + "▏"
		}
		if resFieldCount+i == v.cursor {
			line = sel.Render(line)
		}
		b.WriteString(line + "\n")
	}
	if len(v.sessions) == 0 {
		b.WriteString("  " + dim.Render("No running sessions with a scope.") + "\n")
	}
	if len(v.overMax) > 0 {
		var names []string
		for _, o := range v.overMax {
			n := o.Name
			if n == "" {
				n = o.ID
			}
			names = append(names, fmt.Sprintf("%s (%s held)", n, resSizeText(o.Held)))
		}
		b.WriteString("\n  " + bad.Render("Refused: memory_max is below what these sessions hold: "+strings.Join(names, ", ")) + "\n")
		b.WriteString("  press f to force the save\n")
	} else if v.err != "" {
		b.WriteString("\n  " + bad.Render(v.err) + "\n")
	}
	if v.notice != "" {
		b.WriteString("\n  " + v.notice + "\n")
	}
	b.WriteString("\n  " + dim.Render("e edit field  s save  L edit session limits  x clear session override  r reread  esc back") + "\n")
	return docStyle.Render(b.String())
}
