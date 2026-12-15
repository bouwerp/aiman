package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/secretstore"
	"github.com/bouwerp/aiman/internal/usecase"
)

const shareRPCTimeout = 30 * time.Second

// secretExpiries is the order of the Expires choices; "session end" is no ttl.
var secretExpiries = []string{"session end", "1h", "8h", "24h"}

// maxMaskedValue caps the mask so a long value does not fill the line.
const maxMaskedValue = 40

// maskedValue is n '*' (at most 40) followed by nothing else.
func maskedValue(n int) string {
	return strings.Repeat("*", max(0, min(n, maxMaskedValue)))
}

// secretSetParams builds secret.set's params. A bad name, an empty value or an
// unknown expiry is an error.
func secretSetParams(sessionID, name string, value []byte, expiry string) (map[string]any, error) {
	if err := secretstore.ValidName(name); err != nil {
		return nil, err
	}
	if len(value) == 0 {
		return nil, fmt.Errorf("the value is empty")
	}
	known := false
	for _, e := range secretExpiries {
		known = known || e == expiry
	}
	if !known {
		return nil, fmt.Errorf("unknown expiry %q", expiry)
	}
	p := map[string]any{"session": sessionID, "name": name, "value": string(value), "source": "tui"}
	if expiry != secretExpiries[0] {
		p["ttl"] = expiry
	}
	return p, nil
}

// completeLocalPath completes the last element of input against the laptop's
// file system: the common prefix of the matches and the matches themselves
// (full paths, written the way the input was, so "~/" stays "~/").
func completeLocalPath(input string) (completed string, matches []string) {
	dirPart, base := "", input
	if i := strings.LastIndex(input, "/"); i >= 0 {
		dirPart, base = input[:i+1], input[i+1:]
	}
	real := dirPart
	if strings.HasPrefix(real, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			real = filepath.Join(home, real[2:]) + "/"
		}
	}
	if real == "" {
		real = "./"
	}
	entries, err := os.ReadDir(real)
	if err != nil {
		return input, nil
	}
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), base) {
			continue
		}
		n := e.Name()
		if e.IsDir() {
			n += "/"
		}
		matches = append(matches, dirPart+n)
	}
	sort.Strings(matches)
	switch len(matches) {
	case 0:
		return input, nil
	case 1:
		return matches[0], matches
	}
	prefix := matches[0]
	for _, mt := range matches[1:] {
		for !strings.HasPrefix(mt, prefix) {
			prefix = prefix[:len(prefix)-1]
		}
	}
	if len(prefix) < len(input) {
		prefix = input
	}
	return prefix, matches
}

// shareRPC calls one serve method on a remote. Tests replace it. Each method
// is a literal so the rpc allowlist test sees every call site.
var shareRPC = func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
	d := dialRemoteSSH(r)
	switch method {
	case "secret.set":
		return usecase.ServeRPC(ctx, d, "secret.set", params)
	case "secret.list":
		return usecase.ServeRPC(ctx, d, "secret.list", params)
	case "secret.delete":
		return usecase.ServeRPC(ctx, d, "secret.delete", params)
	case "file.list":
		return usecase.ServeRPC(ctx, d, "file.list", params)
	case "file.delete":
		return usecase.ServeRPC(ctx, d, "file.delete", params)
	case "file.put_start":
		return usecase.ServeRPC(ctx, d, "file.put_start", params)
	case "file.put_chunk":
		return usecase.ServeRPC(ctx, d, "file.put_chunk", params)
	case "file.put_finish":
		return usecase.ServeRPC(ctx, d, "file.put_finish", params)
	}
	return nil, fmt.Errorf("unknown share method %q", method)
}

type shareMode int

const (
	shareMenu shareMode = iota
	shareSecretForm
	shareFileForm
	shareLists
)

type shareSecretRow struct {
	Name          string    `json:"name"`
	Bytes         int       `json:"bytes"`
	ExpiresAt     time.Time `json:"expires_at"`
	By            string    `json:"by"`
	InheritedFrom string    `json:"inherited_from"`
}

type shareFileRow struct {
	Name   string    `json:"name"`
	Bytes  int64     `json:"bytes"`
	SentAt time.Time `json:"sent_at"`
	By     string    `json:"by"`
}

// shareProgress is written by the upload goroutine and read by the tick.
type shareProgress struct {
	mu          sync.Mutex
	name        string
	sent, total int64
}

// shareView is the share menu of one session (T1 to T5).
type shareView struct {
	remote      config.Remote
	sessionID   string
	sessionName string
	mode        shareMode

	// secret form: the value only ever lives in value and is cleared on send.
	secName string
	value   []byte
	expiry  int
	field   int // 0 name, 1 value, 2 expiry

	// file form
	path    string
	caption string
	ffield  int // 0 path, 1 caption
	matches []string

	// lists
	secrets   []shareSecretRow
	files     []shareFileRow
	cursor    int
	confirm   bool
	busy      bool
	uploading *shareProgress
	notice    string
	err       string
}

type shareListMsg struct {
	session string
	secrets []shareSecretRow
	files   []shareFileRow
	err     error
}
type shareDoneMsg struct {
	session string
	notice  string
	err     error
}
type shareTickMsg struct{ session string }

// sessionRowKey is a key that acts on the selected session row.
func sessionRowKey(k string) bool { return k == "*" || k == ">" }

// sessionRowAction pins (`*`) or opens the share menu (`>`) for the row.
func (m *Model) sessionRowAction(k string) tea.Cmd {
	it, ok := m.selectedSessionItem()
	if !ok {
		return nil
	}
	if k == "*" {
		return m.toggleSessionPin(it.session.ID)
	}
	m.enterShare(it)
	return nil
}

func (m *Model) enterShare(it item) {
	r, ok := resolveRemote(m.cfg, it.session)
	if !ok {
		return
	}
	name := it.session.Name
	if name == "" {
		name = it.session.TerminalName
	}
	m.share = &shareView{remote: r, sessionID: it.session.ID, sessionName: name}
	m.state = viewStateShare
}

func shareListCmd(r config.Remote, id string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), shareRPCTimeout)
		defer cancel()
		out := shareListMsg{session: id}
		raw, err := shareRPC(ctx, r, "secret.list", map[string]any{"session": id})
		if err != nil {
			out.err = err
			return out
		}
		var sl struct {
			Secrets []shareSecretRow `json:"secrets"`
		}
		if err := json.Unmarshal(raw, &sl); err != nil {
			out.err = err
			return out
		}
		out.secrets = sl.Secrets
		raw, err = shareRPC(ctx, r, "file.list", map[string]any{"session": id})
		if err != nil {
			out.err = err
			return out
		}
		var fl struct {
			Files []shareFileRow `json:"files"`
		}
		if err := json.Unmarshal(raw, &fl); err != nil {
			out.err = err
			return out
		}
		out.files = fl.Files
		return out
	}
}

func shareCallCmd(r config.Remote, id, method string, params map[string]any, notice string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), shareRPCTimeout)
		defer cancel()
		_, err := shareRPC(ctx, r, method, params)
		return shareDoneMsg{session: id, notice: notice, err: err}
	}
}

func shareUploadCmd(r config.Remote, id, path, caption string, prog *shareProgress) tea.Cmd {
	return func() tea.Msg {
		call := func(method string, params any, out any) error {
			ctx, cancel := context.WithTimeout(context.Background(), shareRPCTimeout)
			defer cancel()
			raw, err := shareRPC(ctx, r, method, params)
			if err != nil {
				return err
			}
			return json.Unmarshal(raw, out)
		}
		progress := func(name string, sent, total int64) {
			prog.mu.Lock()
			prog.name, prog.sent, prog.total = name, sent, total
			prog.mu.Unlock()
		}
		files, err := usecase.ShareFiles(call, id, caption, "tui", []string{expandHome(path)}, progress)
		if err != nil {
			return shareDoneMsg{session: id, err: err}
		}
		return shareDoneMsg{session: id, notice: "Shared " + files[0].Path}
	}
}

func shareTick(id string) tea.Cmd {
	return tea.Tick(200*time.Millisecond, func(time.Time) tea.Msg { return shareTickMsg{session: id} })
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[2:])
		}
	}
	return p
}

// routeShareMsg applies share results on any view; an answer for a session
// whose menu is closed is dropped.
func (m *Model) routeShareMsg(msg tea.Msg) (tea.Model, tea.Cmd) {
	v := m.share
	switch msg := msg.(type) {
	case shareListMsg:
		if v == nil || v.sessionID != msg.session {
			return m, nil
		}
		v.busy = false
		if msg.err != nil {
			v.err = msg.err.Error()
			return m, nil
		}
		v.err, v.secrets, v.files = "", msg.secrets, msg.files
		if n := len(v.secrets) + len(v.files); v.cursor >= n {
			v.cursor = max(0, n-1)
		}
	case shareDoneMsg:
		if v == nil || v.sessionID != msg.session {
			return m, nil
		}
		v.busy, v.uploading, v.confirm = false, nil, false
		if msg.err != nil {
			v.err = msg.err.Error()
			return m, nil
		}
		v.err, v.notice = "", msg.notice
		if v.mode == shareLists {
			v.busy = true
			return m, shareListCmd(v.remote, v.sessionID)
		}
		v.mode, v.path, v.caption = shareMenu, "", ""
	case shareTickMsg:
		if v != nil && v.sessionID == msg.session && v.uploading != nil {
			return m, shareTick(v.sessionID)
		}
	}
	return m, nil
}

func (v *shareView) clearSecret() {
	for i := range v.value {
		v.value[i] = 0
	}
	v.value, v.secName, v.expiry, v.field = nil, "", 0, 0
}

// paste puts pasted text into the focused field. The value takes the bytes
// as they are; a name, path or caption is one line, so line breaks and the
// surrounding space a copy brings go, and a name is upper case.
func (v *shareView) paste(text string) {
	line := strings.TrimSpace(strings.NewReplacer("\r", "", "\n", "").Replace(text))
	switch {
	case v.mode == shareSecretForm && v.field == 0:
		v.secName += strings.ToUpper(line)
	case v.mode == shareSecretForm && v.field == 1:
		v.value = append(v.value, []byte(text)...)
	case v.mode == shareFileForm && v.uploading == nil && v.ffield == 0:
		v.path += line
	case v.mode == shareFileForm && v.uploading == nil && v.ffield == 1:
		v.caption += line
	}
}

func (m *Model) handleShareUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	v := m.share
	if v == nil {
		m.state = viewStateMain
		return m, nil
	}
	if p, ok := msg.(tea.PasteMsg); ok {
		if !v.busy {
			v.paste(p.Content)
		}
		return m, nil
	}
	km, ok := msg.(tea.KeyPressMsg)
	if !ok || v.busy {
		return m, nil
	}
	key := km.String()
	switch v.mode {
	case shareMenu:
		switch key {
		case "esc", "q":
			v.clearSecret()
			m.share, m.state = nil, viewStateMain
		case "s":
			v.mode, v.err, v.notice = shareSecretForm, "", ""
		case "f":
			v.mode, v.err, v.notice = shareFileForm, "", ""
		case "l":
			v.mode, v.err, v.notice, v.busy, v.cursor = shareLists, "", "", true, 0
			return m, shareListCmd(v.remote, v.sessionID)
		}
	case shareSecretForm:
		return m, m.handleSecretFormKey(km, key)
	case shareFileForm:
		return m, m.handleFileFormKey(km, key)
	case shareLists:
		return m, m.handleShareListKey(key)
	}
	return m, nil
}

func (m *Model) handleSecretFormKey(km tea.KeyPressMsg, key string) tea.Cmd {
	v := m.share
	switch key {
	case "esc":
		v.clearSecret()
		v.mode, v.err = shareMenu, ""
	case "tab", "down":
		v.field = (v.field + 1) % 3
	case "shift+tab", "up":
		v.field = (v.field + 2) % 3
	case "left", "right":
		if v.field == 2 {
			d := 1
			if key == "left" {
				d = len(secretExpiries) - 1
			}
			v.expiry = (v.expiry + d) % len(secretExpiries)
		}
	case "enter":
		p, err := secretSetParams(v.sessionID, v.secName, v.value, secretExpiries[v.expiry])
		if err != nil {
			v.err = err.Error()
			return nil
		}
		name := v.secName
		v.clearSecret()
		v.busy, v.err = true, ""
		return shareCallCmd(v.remote, v.sessionID, "secret.set", p, "Secret "+name+" sent.")
	case "backspace":
		switch v.field {
		case 0:
			if r := []rune(v.secName); len(r) > 0 {
				v.secName = string(r[:len(r)-1])
			}
		case 1:
			if n := len(v.value); n > 0 {
				v.value[n-1] = 0
				v.value = v.value[:n-1]
			}
		}
	default:
		t := km.Key().Text
		if key == "space" {
			t = " "
		}
		switch {
		case t == "":
		case v.field == 0:
			v.secName += strings.ToUpper(t)
		case v.field == 1:
			v.value = append(v.value, []byte(t)...)
		}
	}
	return nil
}

func (m *Model) handleFileFormKey(km tea.KeyPressMsg, key string) tea.Cmd {
	v := m.share
	if v.uploading != nil {
		return nil
	}
	switch key {
	case "esc":
		v.mode, v.err, v.matches = shareMenu, "", nil
	case "down", "shift+tab", "up":
		v.ffield = 1 - v.ffield
	case "tab":
		if v.ffield == 1 {
			v.ffield = 0
			return nil
		}
		v.path, v.matches = completeLocalPath(v.path)
		if len(v.matches) < 2 {
			v.matches = nil
		}
	case "enter":
		if strings.TrimSpace(v.path) == "" {
			v.err = "enter a file path"
			return nil
		}
		v.busy, v.err = true, ""
		v.uploading = &shareProgress{}
		return tea.Batch(shareUploadCmd(v.remote, v.sessionID, v.path, v.caption, v.uploading), shareTick(v.sessionID))
	case "backspace":
		f := &v.path
		if v.ffield == 1 {
			f = &v.caption
		}
		if r := []rune(*f); len(r) > 0 {
			*f = string(r[:len(r)-1])
		}
	default:
		t := km.Key().Text
		if key == "space" {
			t = " "
		}
		if t == "" {
			return nil
		}
		if v.ffield == 1 {
			v.caption += t
		} else {
			v.path += t
		}
	}
	return nil
}

func (m *Model) handleShareListKey(key string) tea.Cmd {
	v := m.share
	n := len(v.secrets) + len(v.files)
	if v.confirm {
		if key == "y" {
			v.confirm = false
			return m.shareDelete()
		}
		v.confirm = false
		return nil
	}
	switch key {
	case "esc", "q":
		v.mode = shareMenu
	case "up", "k":
		if v.cursor > 0 {
			v.cursor--
		}
	case "down", "j":
		if v.cursor < n-1 {
			v.cursor++
		}
	case "r":
		v.busy = true
		return shareListCmd(v.remote, v.sessionID)
	case "d":
		if v.cursor < n && (v.cursor >= len(v.secrets) || v.secrets[v.cursor].InheritedFrom == "") {
			v.confirm = true
		}
	}
	return nil
}

// shareDelete deletes the row under the cursor; the confirm already happened.
func (m *Model) shareDelete() tea.Cmd {
	v := m.share
	if v.cursor < len(v.secrets) {
		s := v.secrets[v.cursor]
		v.busy = true
		return shareCallCmd(v.remote, v.sessionID, "secret.delete", map[string]any{"session": v.sessionID, "name": s.Name, "source": "tui"}, "Deleted "+s.Name)
	}
	f := v.files[v.cursor-len(v.secrets)]
	v.busy = true
	return shareCallCmd(v.remote, v.sessionID, "file.delete", map[string]any{"session": v.sessionID, "name": f.Name}, "Deleted "+f.Name)
}

func (m *Model) renderShareView() string {
	title := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	errS := lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	sel := lipgloss.NewStyle().Background(lipgloss.Color("236"))
	v := m.share
	if v == nil {
		return docStyle.Render("\n  No session selected.\n")
	}
	var b strings.Builder
	b.WriteString("\n  " + title.Render("Share with "+v.sessionName) + "\n\n")
	field := func(label, val string, focus bool) {
		cur := ""
		if focus {
			cur = "▏"
		}
		b.WriteString(fmt.Sprintf("  %-9s %s%s\n", label, val, cur))
	}
	switch v.mode {
	case shareMenu:
		b.WriteString("  s  secret\n  f  file\n  l  secrets and files\n\n  " + dim.Render("esc close") + "\n")
	case shareSecretForm:
		field("Name", v.secName, v.field == 0)
		field("Value", maskedValue(len(v.value))+dim.Render(fmt.Sprintf("  %d bytes", len(v.value))), v.field == 1)
		var opts []string
		for i, e := range secretExpiries {
			if i == v.expiry {
				e = "[" + e + "]"
			}
			opts = append(opts, e)
		}
		field("Expires", strings.Join(opts, "  "), v.field == 2)
		b.WriteString("\n  " + dim.Render("The agent can run commands with it but never reads it.") + "\n")
		b.WriteString("  " + dim.Render("tab next field  ←/→ expiry  enter send  esc cancel") + "\n")
	case shareFileForm:
		field("Path", v.path, v.ffield == 0)
		field("Caption", v.caption, v.ffield == 1)
		if len(v.matches) > 1 {
			b.WriteString("\n")
			for _, mt := range v.matches[:min(len(v.matches), 8)] {
				b.WriteString("    " + dim.Render(mt) + "\n")
			}
		}
		if p := v.uploading; p != nil {
			p.mu.Lock()
			name, sent, total := p.name, p.sent, p.total
			p.mu.Unlock()
			b.WriteString(fmt.Sprintf("\n  Uploading %s %d/%d bytes\n", name, sent, total))
		}
		b.WriteString("\n  " + dim.Render("tab complete path  enter send  esc cancel") + "\n")
	case shareLists:
		row := func(i int, s string) {
			if i == v.cursor {
				s = sel.Render(s)
			}
			b.WriteString(s + "\n")
		}
		b.WriteString("  " + lipgloss.NewStyle().Bold(true).Render("Secrets") + "\n")
		if len(v.secrets) == 0 {
			b.WriteString("  " + dim.Render("none") + "\n")
		}
		for i, s := range v.secrets {
			exp := "session end"
			if !s.ExpiresAt.IsZero() {
				exp = "until " + s.ExpiresAt.Local().Format("15:04")
			}
			inh := ""
			if s.InheritedFrom != "" {
				inh = "  (inherited)"
			}
			row(i, fmt.Sprintf("  %-24s %6d bytes  %s  %s%s", s.Name, s.Bytes, exp, s.By, inh))
		}
		b.WriteString("\n  " + lipgloss.NewStyle().Bold(true).Render("Files") + "\n")
		if len(v.files) == 0 {
			b.WriteString("  " + dim.Render("none") + "\n")
		}
		for i, f := range v.files {
			row(len(v.secrets)+i, fmt.Sprintf("  %-32s %10d bytes  %s  %s", f.Name, f.Bytes, f.By, f.SentAt.Local().Format("01-02 15:04")))
		}
		if v.confirm {
			b.WriteString("\n  " + errS.Render("Delete this row? y/n") + "\n")
		}
		b.WriteString("\n  " + dim.Render("d delete  r reload  esc back") + "\n")
	}
	if v.busy && v.uploading == nil {
		b.WriteString("\n  " + dim.Render("Working…") + "\n")
	}
	if v.notice != "" {
		b.WriteString("\n  " + v.notice + "\n")
	}
	if v.err != "" {
		b.WriteString("\n  " + errS.Render(v.err) + "\n")
	}
	return docStyle.Render(b.String())
}
