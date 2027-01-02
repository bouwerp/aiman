package ui

import (
	"context"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/usecase"
)

// zoomDialogRows is how many rows of the agent's screen the full screen shows
// while the agent waits on a dialog.
const zoomDialogRows = 14

// zoomSendTimeout bounds one composer send or one batch of dialog keys.
const zoomSendTimeout = 60 * time.Second

// zoomState is the full-screen transcript's input: the composer, the dialog
// keys on their way to the agent, and which part has the keys.
type zoomState struct {
	// rows is true while the transcript rows have the keys (tab); false gives
	// them to the composer, or to the agent while it waits on a dialog.
	rows  bool
	input textinput.Model
	// sending is the session whose prompt is on its way.
	sending string
	status  string
	failed  bool
	// keys waits for the batch in flight; one batch is in flight at a time,
	// so keys reach the agent in the order they were pressed.
	keys         string
	keysSession  string
	keysInFlight bool
}

type zoomPromptSentMsg struct {
	session, text string
	err           error
}

type zoomKeysSentMsg struct {
	session string
	err     error
}

// zoomEnter resets the input when the full screen opens or closes. It opens
// with the composer focused.
func (m *Model) zoomEnter(on bool) {
	m.zoom.rows = false
	m.zoom.status, m.zoom.failed = "", false
	if m.zoom.input.Prompt == "" {
		m.zoom.input = textinput.New()
		m.zoom.input.Prompt = "› "
		m.zoom.input.Placeholder = "Send a prompt…"
		applyCursorStyle(&m.zoom.input)
	}
	if on {
		m.zoom.input.Focus()
	} else {
		m.zoom.input.Blur()
	}
}

// zoomFocusComposer gives the keys back to the composer (or the dialog).
func (m *Model) zoomFocusComposer() {
	m.zoom.rows = false
	m.zoom.input.Focus()
	m.redrawTranscript(m.activeSession)
}

// zoomDialog reports that the full-screen session waits on a dialog: a menu,
// a question or a confirmation. Its keys then go to the agent.
func (m *Model) zoomDialog() bool {
	it, ok := m.selectedSessionItem()
	if !ok || it.header || it.session.ID != m.activeSession {
		return false
	}
	if it.needsInput {
		return true
	}
	st, fresh := agenthook.ResolveHookState(it.session, time.Now())
	return fresh && st == domain.AgentStateWaitingInput && !it.session.AgentEnded
}

// handleZoomInputKey takes the keys of the composer and of a dialog. done is
// false for a key the rows take.
func (m *Model) handleZoomInputKey(msg tea.KeyMsg) (cmd tea.Cmd, handled, done bool) {
	k := msg.String()
	switch k {
	case "ctrl+q":
		m.setTranscriptZoom(false)
		return nil, true, true
	case "ctrl+o":
		m.setTranscriptZoom(false)
		return m.toggleTranscriptMode(), true, true
	}
	if m.zoom.rows {
		return nil, false, false
	}
	if p := m.transcripts[m.activeSession]; p != nil && p.sub != nil {
		// A sub-view is read-only; its keys are the rows' keys.
		return nil, false, false
	}
	if m.zoomDialog() {
		if k == "ctrl+g" {
			m.zoom.rows = true
			m.zoom.input.Blur()
			m.redrawTranscript(m.activeSession)
			return nil, true, true
		}
		return m.queueZoomKeys(msg), true, true
	}
	switch k {
	case "tab", "ctrl+g":
		m.zoom.rows = true
		m.zoom.input.Blur()
		if p := m.transcripts[m.activeSession]; p != nil {
			p.cursor = m.transcriptRowAtOffset(p)
			m.showTranscriptCursor(p)
		}
		return nil, true, true
	case "esc":
		if m.zoom.input.Value() != "" {
			m.zoom.input.SetValue("")
			return nil, true, true
		}
		m.setTranscriptZoom(false)
		return nil, true, true
	case "enter":
		return m.sendZoomPrompt(), true, true
	case "pgup", "pgdown":
		return nil, false, false
	}
	var c tea.Cmd
	m.zoom.input, c = m.zoom.input.Update(msg)
	return c, true, true
}

// sendZoomPrompt types the composer's text into the agent and submits it, as
// the phone's prompt box does.
func (m *Model) sendZoomPrompt() tea.Cmd {
	text := strings.TrimSpace(m.zoom.input.Value())
	if text == "" || m.zoom.sending != "" {
		return nil
	}
	sess, ok := m.sessionByID(m.activeSession)
	if !ok {
		return nil
	}
	remote, hasRemote := resolveRemote(m.cfg, sess)
	if !hasRemote {
		m.zoom.status, m.zoom.failed = "no remote for this session", true
		return nil
	}
	m.zoom.sending = sess.ID
	m.zoom.status, m.zoom.failed = "sending…", false
	m.zoom.input.SetValue("")
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), zoomSendTimeout)
		defer cancel()
		err := zoomSendPrompt(ctx, dialRemoteSSH(remote), sess, text)
		return zoomPromptSentMsg{session: sess.ID, text: text, err: err}
	}
}

// zoomSendPrompt and zoomSendKeys reach the agent's terminal. Tests replace
// them.
var (
	zoomSendPrompt = usecase.SendSessionPrompt
	zoomSendKeys   = usecase.SendSessionKeys
)

func (m *Model) applyZoomPromptSent(msg zoomPromptSentMsg) tea.Cmd {
	if m.zoom.sending == msg.session {
		m.zoom.sending = ""
	}
	if msg.err != nil {
		m.zoom.status, m.zoom.failed = "not sent: "+firstLine(msg.err.Error()), true
		// Give the text back unless something new was typed meanwhile.
		if msg.session == m.activeSession && m.zoom.input.Value() == "" {
			m.zoom.input.SetValue(msg.text)
		}
		return nil
	}
	m.zoom.status, m.zoom.failed = "sent", false
	return m.requestTranscriptClass(msg.session, fetchBackground)
}

// queueZoomKeys sends one key to the agent: at once when no batch is in
// flight, else with the next batch.
func (m *Model) queueZoomKeys(msg tea.KeyMsg) tea.Cmd {
	data := zoomKeyBytes(msg)
	if data == "" {
		return nil
	}
	if m.zoom.keysSession != m.activeSession {
		m.zoom.keys, m.zoom.keysSession = "", m.activeSession
	}
	m.zoom.keys += data
	if m.zoom.keysInFlight {
		return nil
	}
	return m.flushZoomKeys()
}

func (m *Model) flushZoomKeys() tea.Cmd {
	data := m.zoom.keys
	if data == "" {
		return nil
	}
	sess, ok := m.sessionByID(m.zoom.keysSession)
	if !ok {
		m.zoom.keys = ""
		return nil
	}
	remote, hasRemote := resolveRemote(m.cfg, sess)
	if !hasRemote {
		m.zoom.keys = ""
		m.zoom.status, m.zoom.failed = "no remote for this session", true
		return nil
	}
	m.zoom.keys = ""
	m.zoom.keysInFlight = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), zoomSendTimeout)
		defer cancel()
		return zoomKeysSentMsg{session: sess.ID, err: zoomSendKeys(ctx, dialRemoteSSH(remote), sess, data)}
	}
}

func (m *Model) applyZoomKeysSent(msg zoomKeysSentMsg) tea.Cmd {
	m.zoom.keysInFlight = false
	if msg.err != nil {
		m.zoom.keys = ""
		m.zoom.status, m.zoom.failed = "keys not sent: "+firstLine(msg.err.Error()), true
		return nil
	}
	m.zoom.status, m.zoom.failed = "", false
	cmds := []tea.Cmd{m.flushZoomKeys()}
	// Show the dialog's answer without waiting for the next poll.
	if s, ok := m.sessionByID(msg.session); ok && msg.session == m.activeSession {
		cmds = append(cmds, m.queuePreview(s))
	}
	return tea.Batch(cmds...)
}

// zoomKeyBytes is what one key writes to the agent's terminal, as a terminal
// would send it. ctrl+c and keys with no byte form write nothing.
func zoomKeyBytes(msg tea.KeyMsg) string {
	switch msg.String() {
	case "up":
		return "\x1b[A"
	case "down":
		return "\x1b[B"
	case "right":
		return "\x1b[C"
	case "left":
		return "\x1b[D"
	case "enter":
		return "\r"
	case "esc":
		return "\x1b"
	case "tab":
		return "\t"
	case "shift+tab":
		return "\x1b[Z"
	case "backspace":
		return "\x7f"
	case "space":
		return " "
	case "home":
		return "\x1b[H"
	case "end":
		return "\x1b[F"
	case "pgup":
		return "\x1b[5~"
	case "pgdown":
		return "\x1b[6~"
	}
	if kp, ok := msg.(tea.KeyPressMsg); ok && kp.Text != "" {
		return kp.Text
	}
	return ""
}

// zoomBottom is the full screen's bottom block: the agent's dialog as it
// draws it, or the composer and its status line.
func (m *Model) zoomBottom(width int) []string {
	if m.zoomDialog() && !m.zoom.rows {
		lines := []string{statusStyle.Render("The agent is waiting on you. Keys go to it:")}
		for _, l := range paneTail(m.paneCache[m.activeSession].Text, zoomDialogRows) {
			lines = append(lines, truncateToWidth(l, width))
		}
		if m.zoom.failed {
			lines = append(lines, failStyle.Render(truncateToWidth(m.zoom.status, width)))
		}
		return lines
	}
	m.zoom.input.SetWidth(max(1, width-4))
	line := strings.TrimRight(m.zoom.input.View(), "\n")
	if m.zoom.rows {
		line = trDim.Render("› " + m.zoom.input.Value() + "  (tab to type)")
	}
	status := ""
	if m.zoom.status != "" {
		status = trDim.Render(m.zoom.status)
		if m.zoom.failed {
			status = failStyle.Render(m.zoom.status)
		}
	}
	return []string{truncateToWidth(line, width), truncateToWidth(status, width)}
}

// paneTail is the last n rows of a screen capture, trailing blank rows
// dropped.
func paneTail(text string, n int) []string {
	rows := strings.Split(strings.TrimRight(text, "\n"), "\n")
	for len(rows) > 0 && strings.TrimSpace(ansi.Strip(rows[len(rows)-1])) == "" {
		rows = rows[:len(rows)-1]
	}
	if len(rows) > n {
		rows = rows[len(rows)-n:]
	}
	return rows
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
