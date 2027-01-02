package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/transcript"
	"github.com/bouwerp/aiman/internal/usecase"
)

// The preview column shows the selected session's agent transcript by default
// (design TUI-TRANSCRIPT, P3). The pane capture keeps running underneath: it
// feeds state, menus and terminal mode, and it is what shows while the
// transcript loads, when the host has no transcript or when ctrl+o picks the
// terminal.

// transcriptMode is what the preview shows for one session.
type transcriptMode int

const (
	// transcriptModeAuto shows the transcript when serve has one, else the pane.
	transcriptModeAuto transcriptMode = iota
	// transcriptModeTerminal always shows the pane capture.
	transcriptModeTerminal
)

const (
	// transcriptFetchTimeout is each call's deadline. A shorter one would
	// count as a stream stall (rpc_stream.go) and mark the host down.
	transcriptFetchTimeout = 30 * time.Second
	// transcriptPollEvery refreshes the open view when events were missed,
	// and reopens an unsupported view so a host update switches it over.
	transcriptPollEvery = 30 * time.Second
	// transcriptDropAfter drops the view of a session not selected for that long.
	transcriptDropAfter = 2 * time.Minute
	// transcriptLoadingOlder is the first line while an older page loads.
	transcriptLoadingOlder = "loading older…"
)

// transcriptFetchKind is what one fetch does.
type transcriptFetchKind int

const (
	transcriptFetchOpen transcriptFetchKind = iota
	transcriptFetchRefresh
	transcriptFetchOlder
)

// transcriptPane is the preview state of one session: its view, mode and the
// one fetch it may have in flight.
type transcriptPane struct {
	view     *usecase.TranscriptView
	mode     transcriptMode
	gen      int
	inFlight bool
	dirty    bool

	subagent string
	// wantOlder is a `[` at the top that waits for the running fetch.
	wantOlder bool
	// olderInFlight is set while the fetch in flight loads an older page.
	olderInFlight bool
	cache         *transcriptLineCache
	render        transcriptRender
	// lead is how many lines precede the render in the viewport (the
	// loading-older line).
	lead     int
	expanded map[string]bool
	cursor   int
	// sub is the sub-agent or process view `enter` opened over the transcript;
	// esc closes it.
	sub        *transcriptSubview
	fetchedAt  time.Time
	selectedAt time.Time
}

// transcriptPageMsg is one fetch's reply. view is the fetched clone; it
// replaces the pane's view only when gen still matches.
type transcriptPageMsg struct {
	session, subagent string
	gen               int
	view              *usecase.TranscriptView
	err               error
	kind              transcriptFetchKind
}

// transcriptShowing reports whether the preview of sessionID draws the
// transcript rather than the pane.
func (m *Model) transcriptShowing(sessionID string) bool {
	p := m.transcripts[sessionID]
	return p != nil && p.mode == transcriptModeAuto && p.view != nil &&
		p.view.Source == transcript.SourceTranscript && !p.view.Unsupported
}

// transcriptPreviewActive reports whether the viewport holds the transcript
// of the session it is previewing.
func (m *Model) transcriptPreviewActive() bool {
	return m.currentTab == tabSessions && m.activeSession != "" && m.transcriptShowing(m.activeSession)
}

func (m *Model) transcriptPane(sessionID string) *transcriptPane {
	if m.transcripts == nil {
		m.transcripts = map[string]*transcriptPane{}
	}
	p := m.transcripts[sessionID]
	if p == nil {
		p = &transcriptPane{cache: newTranscriptLineCache(), expanded: map[string]bool{}}
		m.transcripts[sessionID] = p
	}
	p.selectedAt = time.Now()
	return p
}

// requestTranscriptRefresh brings the session's view up to date with a
// foreground fetch (a key or a selection asked for it).
func (m *Model) requestTranscriptRefresh(sessionID string) tea.Cmd {
	return m.requestTranscriptClass(sessionID, fetchForeground)
}

// requestTranscriptClass starts one fetch for the session, or marks the pane
// dirty while one runs. A background fetch with no free slot is left pending.
func (m *Model) requestTranscriptClass(sessionID string, class fetchClass) tea.Cmd {
	if sessionID == "" {
		return nil
	}
	p := m.transcriptPane(sessionID)
	if p.inFlight {
		p.dirty = true
		return nil
	}
	kind := transcriptFetchRefresh
	if p.view == nil || p.view.Unsupported {
		kind = transcriptFetchOpen
	}
	return m.startTranscriptFetch(sessionID, p, kind, class)
}

// requestTranscriptOlder loads the page before the oldest item, after any
// fetch that is running.
func (m *Model) requestTranscriptOlder(sessionID string) tea.Cmd {
	p := m.transcripts[sessionID]
	if p == nil || p.view == nil || !p.view.HasOlder() || p.olderInFlight || p.wantOlder {
		return nil
	}
	if p.inFlight {
		p.wantOlder = true
		return nil
	}
	return m.startTranscriptFetch(sessionID, p, transcriptFetchOlder, fetchForeground)
}

func (m *Model) startTranscriptFetch(sessionID string, p *transcriptPane, kind transcriptFetchKind, class fetchClass) tea.Cmd {
	s, _ := m.sessionByID(sessionID)
	if s.ID == "" {
		s.ID = sessionID
	}
	release := noRelease
	remote, haveRemote := resolveRemote(m.cfg, s)
	if class == fetchBackground && haveRemote {
		rel, got := m.budgetTry(remote.Host)
		if !got {
			m.markPending("session.transcript", remote.Host, sessionID)
			return nil
		}
		release = rel
	}
	m.transcriptGen++
	p.gen = m.transcriptGen
	p.inFlight = true
	p.olderInFlight = kind == transcriptFetchOlder
	p.fetchedAt = time.Now()
	var view *usecase.TranscriptView
	if kind != transcriptFetchOpen && p.view != nil {
		view = p.view.Clone()
	} else {
		view = usecase.NewTranscriptView(sessionID, p.subagent)
		kind = transcriptFetchOpen
	}
	if p.olderInFlight {
		m.redrawTranscript(sessionID)
	}
	msg := transcriptPageMsg{session: sessionID, subagent: p.subagent, gen: p.gen, kind: kind}
	budget := m.hostBudget
	return func() tea.Msg {
		if !haveRemote {
			msg.err = fmt.Errorf("no remote configured")
			return msg
		}
		ctx, cancel := context.WithTimeout(context.Background(), transcriptFetchTimeout)
		defer cancel()
		if class == fetchForeground {
			rel, err := budgetAcquire(ctx, budget, remote.Host)
			if err != nil {
				msg.err = err
				return msg
			}
			release = rel
		}
		call := usecase.TranscriptCall(transcriptRemote{dialRemoteSSH(remote)}.transcriptRPC)
		var err error
		switch kind {
		case transcriptFetchOpen:
			err = view.Open(ctx, call)
		case transcriptFetchRefresh:
			err = view.Refresh(ctx, call)
		case transcriptFetchOlder:
			_, err = view.Older(ctx, call)
		}
		release(callTimedOut(err))
		msg.view, msg.err = view, err
		return msg
	}
}

// transcriptRemote binds ServeRPC to one remote as a usecase.TranscriptCall.
// It is a named method so the rpc allowlist test sees the forwarded method.
type transcriptRemote struct{ dial usecase.TerminalExecutor }

func (r transcriptRemote) transcriptRPC(ctx context.Context, method string, params any) (json.RawMessage, error) {
	return usecase.ServeRPC(ctx, r.dial, method, params)
}

// applyTranscriptPage takes one reply. A reply of another generation is
// dropped. A dirty pane runs one more refresh; a `[` that waited runs the
// older page after it.
func (m *Model) applyTranscriptPage(msg transcriptPageMsg) tea.Cmd {
	p := m.transcripts[msg.session]
	if p == nil || msg.gen != p.gen || !p.inFlight {
		return nil
	}
	p.inFlight = false
	wasOlder := p.olderInFlight
	p.olderInFlight = false
	anchor, anchorPos := "", 0
	if wasOlder && len(p.render.Rows) > 0 {
		anchor, anchorPos = p.render.Rows[0].ID, p.render.Rows[0].Start+p.lead
	}
	wasShowing := m.transcriptShowing(msg.session)
	if msg.err == nil && msg.view != nil {
		p.view = msg.view
	}
	// A reply that neither leaves nor reaches the transcript leaves the
	// pane where the user scrolled it.
	if wasShowing || m.transcriptShowing(msg.session) {
		m.redrawTranscriptAnchored(msg.session, anchor, anchorPos)
	}

	var cmds []tea.Cmd
	switch {
	case p.dirty:
		p.dirty = false
		cmds = append(cmds, m.requestTranscriptClass(msg.session, fetchBackground))
	case p.wantOlder:
		p.wantOlder = false
		cmds = append(cmds, m.requestTranscriptOlder(msg.session))
	}
	cmds = append(cmds, m.drainPending())
	return tea.Batch(cmds...)
}

// redrawTranscript redraws the viewport when it previews sessionID. It follows
// the bottom as the pane does, else keeps the offset.
func (m *Model) redrawTranscript(sessionID string) {
	m.redrawTranscriptAnchored(sessionID, "", 0)
}

// redrawTranscriptAnchored is redrawTranscript that, when the user is not
// following the bottom, keeps the line of row anchor (drawn at line oldPos
// before) where it was: an older page prepended above it moves the offset by
// the lines it added.
func (m *Model) redrawTranscriptAnchored(sessionID, anchor string, oldPos int) {
	if m.currentTab != tabSessions || sessionID != m.activeSession {
		return
	}
	follow := m.previewFollowing || m.viewport.AtBottom()
	y := m.viewport.YOffset()
	m.setPreviewContent()
	if follow {
		m.viewport.GotoBottom()
		m.previewFollowing = true
		return
	}
	delta := 0
	if p := m.transcripts[sessionID]; anchor != "" && p != nil && m.transcriptShowing(sessionID) {
		for _, r := range p.render.Rows {
			if r.ID == anchor {
				delta = r.Start + p.lead - oldPos
				break
			}
		}
	}
	m.viewport.SetYOffset(y + delta)
	m.previewFollowing = m.viewport.AtBottom()
}

// setTranscriptContent draws the transcript of the active session into the
// viewport. setPreviewContent calls it while the transcript shows.
func (m *Model) setTranscriptContent() {
	p := m.transcripts[m.activeSession]
	width := m.viewport.Width() - m.viewport.Style.GetHorizontalFrameSize()
	if p.sub != nil {
		lines := append([]string{trDim.Render(ansi.Truncate("‹ esc  "+p.sub.Title(), width, "…")), ""}, p.sub.Lines(width)...)
		p.lead = 0
		m.previewCols = 0
		m.viewport.SetXOffset(0)
		m.viewport.SetContent(strings.Join(lines, "\n"))
		return
	}
	opts := transcriptRenderOptions{Width: width, Expanded: p.expanded}
	if m.transcriptFocused {
		if rows := p.render.Rows; len(rows) > 0 {
			p.cursor = min(max(p.cursor, 0), len(rows)-1)
			opts.Selected = rows[p.cursor].ID
		}
	}
	p.render = p.cache.render(p.view.Items, opts)
	lines := p.render.Lines
	p.lead = 0
	if p.olderInFlight {
		lines = append([]string{trDim.Render(transcriptLoadingOlder)}, lines...)
		p.lead = 1
	}
	m.previewCols = 0
	m.viewport.SetXOffset(0)
	m.viewport.SetContent(strings.Join(lines, "\n"))
}

// transcriptSelected opens or refreshes the view of a newly selected session.
func (m *Model) transcriptSelected(s domain.Session) tea.Cmd {
	if s.ID == "" || m.skipSessionPolling(s.ID) {
		return nil
	}
	m.transcriptFocused = false
	if m.transcriptZoom {
		m.transcriptZoom = false
		m.applySessionChrome()
	}
	if p := m.transcripts[s.ID]; p != nil {
		p.sub = nil
	}
	return m.requestTranscriptRefresh(s.ID)
}

// transcriptTick runs on the pane poll: it drops views not selected for two
// minutes and refreshes the selected open view every 30 seconds.
func (m *Model) transcriptTick(s domain.Session) tea.Cmd {
	now := time.Now()
	for id, p := range m.transcripts {
		if id != s.ID && !p.inFlight && now.Sub(p.selectedAt) > transcriptDropAfter {
			delete(m.transcripts, id)
		}
	}
	if s.ID == "" {
		return nil
	}
	p := m.transcriptPane(s.ID)
	if p.inFlight || now.Sub(p.fetchedAt) < transcriptPollEvery {
		return nil
	}
	return m.requestTranscriptClass(s.ID, fetchBackground)
}

// transcriptEvent handles serve's `transcript` event: it refreshes only the
// selected session's open view whose sub-agent matches.
func (m *Model) transcriptEvent(id, subagent string) tea.Cmd {
	if !m.sessionIsSelected(id) {
		return nil
	}
	p := m.transcripts[id]
	if p != nil && p.sub != nil && !p.sub.process && subagent != "" && p.sub.subagent == subagent {
		return p.sub.fetch()
	}
	if p == nil || p.view == nil || p.subagent != subagent {
		return nil
	}
	return m.requestTranscriptClass(id, fetchBackground)
}

// toggleTranscriptMode flips the selected session between the transcript and
// the terminal.
func (m *Model) toggleTranscriptMode() tea.Cmd {
	it, ok := m.selectedSessionItem()
	if !ok || it.session.ID == "" {
		return nil
	}
	p := m.transcriptPane(it.session.ID)
	if p.mode == transcriptModeAuto {
		p.mode = transcriptModeTerminal
		m.transcriptFocused = false
	} else {
		p.mode = transcriptModeAuto
	}
	m.activeSession = previewKey(it.session)
	m.setPreviewContent()
	m.viewport.GotoBottom()
	m.previewFollowing = true
	if p.mode == transcriptModeAuto && !p.inFlight && p.view == nil {
		return m.requestTranscriptRefresh(it.session.ID)
	}
	return nil
}

// handleTranscriptKey takes the preview keys that change with the transcript:
// ctrl+o, ctrl+g, `[` at the top, and pan off in transcript mode.
func (m *Model) handleTranscriptKey(msg tea.KeyMsg) (tea.Cmd, bool) {
	switch msg.String() {
	case "ctrl+o":
		return m.toggleTranscriptMode(), true
	case "ctrl+g":
		if m.transcriptPreviewActive() {
			m.transcriptFocused = true
			if p := m.transcripts[m.activeSession]; p != nil {
				p.cursor = m.transcriptRowAtOffset(p)
			}
			m.redrawTranscript(m.activeSession)
		}
		return nil, true
	}
	if !m.transcriptPreviewActive() {
		return nil, false
	}
	switch msg.String() {
	case "z":
		m.setTranscriptZoom(true)
		return nil, true
	case "left", "right":
		return nil, true
	case "[", "shift+up", "pgup", "shift+pgup":
		if msg.String() == "pgup" && m.consoleOpen {
			return nil, false
		}
		if msg.String() == "pgup" || msg.String() == "shift+pgup" {
			m.scrollPreview(m.viewport.PageUp)
		} else {
			m.scrollPreview(func() { m.viewport.ScrollUp(3) })
		}
		if m.viewport.AtTop() {
			return m.requestTranscriptOlder(m.activeSession), true
		}
		return nil, true
	}
	return nil, false
}

// transcriptRowAtOffset is the first row visible at the viewport's offset.
func (m *Model) transcriptRowAtOffset(p *transcriptPane) int {
	y := m.viewport.YOffset() - p.lead
	for i, r := range p.render.Rows {
		if r.End > y {
			return i
		}
	}
	return max(len(p.render.Rows)-1, 0)
}

// handleTranscriptFocusKey takes keys while ctrl+g has focused the transcript.
func (m *Model) handleTranscriptFocusKey(msg tea.KeyMsg) (tea.Cmd, bool) {
	if m.transcriptZoomActive() {
		// The full screen always has the rows focused.
		m.transcriptFocused = true
	}
	if !m.transcriptFocused {
		return nil, false
	}
	if msg.String() == "ctrl+c" {
		return nil, false
	}
	if !m.transcriptPreviewActive() {
		m.transcriptFocused = false
		if m.transcriptZoom {
			m.setTranscriptZoom(false)
		}
		return nil, false
	}
	p := m.transcripts[m.activeSession]
	rows := p.render.Rows
	if m.transcriptZoom {
		if cmd, handled, done := m.handleZoomInputKey(msg); done {
			return cmd, handled
		}
		if cmd, handled, done := m.handleTranscriptZoomKey(msg, p); done {
			return cmd, handled
		}
	}
	switch msg.String() {
	case "esc", "ctrl+g":
		if p.sub != nil && msg.String() == "esc" {
			p.sub = nil
			m.showTranscriptCursor(p)
			return nil, true
		}
		if m.transcriptZoom {
			m.setTranscriptZoom(false)
			return nil, true
		}
		p.sub = nil
		m.transcriptFocused = false
		m.redrawTranscript(m.activeSession)
	case "j", "down":
		if p.sub != nil {
			m.viewport.ScrollDown(1)
			return nil, true
		}
		if p.cursor < len(rows)-1 {
			p.cursor++
		}
		m.showTranscriptCursor(p)
	case "k", "up":
		if p.sub != nil {
			m.viewport.ScrollUp(1)
			return nil, true
		}
		if p.cursor > 0 {
			p.cursor--
		}
		m.showTranscriptCursor(p)
	case "enter":
		if p.sub == nil && p.cursor < len(rows) {
			return m.openTranscriptRow(p, rows[p.cursor]), true
		}
	case "ctrl+o":
		return m.toggleTranscriptMode(), true
	case "G", "end":
		p.cursor = max(len(rows)-1, 0)
		m.showTranscriptCursor(p)
	default:
		// Any other key leaves the focus and does what it does on the list.
		p.sub = nil
		m.transcriptFocused = false
		m.redrawTranscript(m.activeSession)
		return nil, false
	}
	return nil, true
}

// showTranscriptCursor redraws with the cursor row and scrolls it into view.
func (m *Model) showTranscriptCursor(p *transcriptPane) {
	m.setPreviewContent()
	if p.cursor >= len(p.render.Rows) {
		return
	}
	r := p.render.Rows[p.cursor]
	start, end := r.Start+p.lead, r.End+p.lead
	visible := m.viewport.Height() - m.viewport.Style.GetVerticalFrameSize()
	y := m.viewport.YOffset()
	switch {
	case start < y:
		m.viewport.SetYOffset(start)
	case end > y+visible:
		m.viewport.SetYOffset(max(start, end-visible))
	}
	m.previewFollowing = m.viewport.AtBottom()
}

// openTranscriptRow acts on `enter` over a focused row: a sub-agent or process
// opens its sub-view; any other row expands or collapses, and a truncated item
// that expands is read in full.
func (m *Model) openTranscriptRow(p *transcriptPane, row transcriptRow) tea.Cmd {
	it, ok := transcriptItemByID(p.view, row.ID)
	call := m.transcriptCall(m.activeSession)
	switch {
	case ok && row.Kind == string(transcript.KindSubagent) && it.Subagent != nil && call != nil:
		title := it.Subagent.Name
		if it.Subagent.Description != "" {
			title += " · " + it.Subagent.Description
		}
		p.sub = newSubagentSubview(call, m.activeSession, it.Subagent.ID, "⎇ "+title)
	case ok && row.Kind == string(transcript.KindProcess) && it.Process != nil && call != nil:
		p.sub = newProcessSubview(call, m.activeSession, p.subagent, it.Process.ID, it.Process.Command)
	default:
		p.expanded[row.ID] = !p.expanded[row.ID]
		m.showTranscriptCursor(p)
		if ok && it.Truncated && p.expanded[row.ID] && call != nil {
			return fetchFullItem(call, m.activeSession, p.subagent, row.ID)
		}
		return nil
	}
	m.setPreviewContent()
	m.viewport.GotoTop()
	m.previewFollowing = false
	return p.sub.Init()
}

// transcriptCall binds the transcript methods to the remote of sessionID, or
// returns nil when the session has none.
func (m *Model) transcriptCall(sessionID string) usecase.TranscriptCall {
	s, _ := m.sessionByID(sessionID)
	remote, ok := resolveRemote(m.cfg, s)
	if !ok {
		return nil
	}
	return transcriptRemote{dialRemoteSSH(remote)}.transcriptRPC
}

func transcriptItemByID(v *usecase.TranscriptView, id string) (transcript.Item, bool) {
	if v == nil {
		return transcript.Item{}, false
	}
	for _, it := range v.Items {
		if it.ID == id {
			return it, true
		}
	}
	return transcript.Item{}, false
}

// applyTranscriptSubMsg routes a sub-view message (and a full item) to the
// open sub-view or the parent transcript, then redraws the active session.
func (m *Model) applyTranscriptSubMsg(msg tea.Msg) tea.Cmd {
	var cmds []tea.Cmd
	for id, p := range m.transcripts {
		if im, ok := msg.(transcriptItemMsg); ok && im.err == nil && im.session == id &&
			im.subagent == p.subagent && p.view != nil {
			v := p.view.Clone()
			v.Items = mergeFullItem(v.Items, im.item)
			p.view = v
		}
		if p.sub != nil {
			cmds = append(cmds, p.sub.Update(msg))
		}
	}
	if m.transcriptShowing(m.activeSession) {
		y := m.viewport.YOffset()
		m.setPreviewContent()
		m.viewport.SetYOffset(y)
	}
	return tea.Batch(cmds...)
}

// transcriptZoomActive reports the full-screen transcript: `z` set it and the
// selected session still shows its transcript on the main view.
func (m *Model) transcriptZoomActive() bool {
	return m.transcriptZoom && m.state == viewStateMain && m.currentTab == tabSessions && m.transcriptPreviewActive()
}

// setTranscriptZoom enters or leaves the full-screen transcript. The rows are
// focused while it shows, so j/k, enter and the sub-views work there too.
func (m *Model) setTranscriptZoom(on bool) {
	m.transcriptZoom = on
	m.transcriptFocused = on
	m.zoomEnter(on)
	p := m.transcripts[m.activeSession]
	if on && p != nil {
		p.cursor = m.transcriptRowAtOffset(p)
	}
	m.applySessionChrome()
	if p != nil && p.view != nil {
		m.showTranscriptCursor(p)
	}
}

// applyZoomChrome gives the viewport the screen less the caption line.
func (m *Model) applyZoomChrome() {
	h, v := docStyle.GetFrameSize()
	m.viewport.SetWidth(max(1, m.width-h))
	m.viewport.SetHeight(max(1, m.height-v-1))
}

// handleTranscriptZoomKey takes the keys only the full screen has. done is
// false for a key the focus handler takes as it does in the column.
func (m *Model) handleTranscriptZoomKey(msg tea.KeyMsg, p *transcriptPane) (cmd tea.Cmd, handled, done bool) {
	switch msg.String() {
	case "esc", "ctrl+g", "j", "down", "k", "up", "enter", "G", "end":
		return nil, false, false
	case "tab", "i":
		m.zoomFocusComposer()
		return nil, true, true
	case "ctrl+o":
		m.setTranscriptZoom(false)
		return m.toggleTranscriptMode(), true, true
	case "a", "ctrl+s":
		// Attach the agent's own terminal, as on the list.
		p.sub = nil
		m.setTranscriptZoom(false)
		return nil, false, true
	case "pgup", "ctrl+u", "[":
		m.viewport.PageUp()
		m.previewFollowing = false
		if m.viewport.AtTop() && p.sub == nil {
			return m.requestTranscriptOlder(m.activeSession), true, true
		}
		return nil, true, true
	case "pgdown", "ctrl+d", "]", "space":
		m.viewport.PageDown()
		m.previewFollowing = m.viewport.AtBottom()
		return nil, true, true
	case "g", "home":
		m.viewport.GotoTop()
		m.previewFollowing = false
		return nil, true, true
	}
	// Every other key does nothing here: the list it would act on is hidden.
	return nil, true, true
}

// renderTranscriptZoom draws the full-screen transcript: a caption line, the
// viewport, and the composer or, while the agent waits on a dialog, the
// bottom of the agent's screen.
func (m *Model) renderTranscriptZoom() string {
	h, v := docStyle.GetFrameSize()
	width := max(1, m.width-h)
	name := m.activeSession
	if s, ok := m.sessionByID(m.activeSession); ok && s.Name != "" {
		name = s.Name
	}
	bottom := m.zoomBottom(width)
	p := m.transcripts[m.activeSession]
	var hint string
	switch {
	case p != nil && p.sub != nil:
		hint = "j/k scroll · pgup/pgdn page · esc back to the transcript"
	case m.zoom.rows:
		hint = "j/k move · enter open · tab compose · ctrl+o terminal · a attach · esc back"
	case m.zoomDialog():
		hint = "keys go to the agent · ctrl+g rows · ctrl+o terminal · ctrl+q back"
	default:
		hint = "enter send · tab rows · pgup/pgdn page · ctrl+o terminal · esc back"
	}
	m.viewport.SetWidth(width)
	m.viewport.SetHeight(max(1, m.height-v-1-len(bottom)))
	caption := truncateToWidth(statusStyle.Render(name+" · Transcript")+"  "+trDim.Render(hint), width)
	return docStyle.Render(caption + "\n" + m.viewport.View() + "\n" + strings.Join(bottom, "\n"))
}
