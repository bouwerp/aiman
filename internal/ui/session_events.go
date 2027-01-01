package ui

import (
	"bufio"
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/ssh"
	"github.com/bouwerp/aiman/internal/notify"
	"github.com/bouwerp/aiman/internal/pane"
	"github.com/bouwerp/aiman/internal/server"
)

// The event stream replaces asking a remote what its sessions are doing with
// being told. serve knows the moment a holder records output or an agent changes
// its terminal title, so the dashboard holds one long-lived `aiman pty events`
// per remote and reacts to what arrives.
//
// The stream is a trigger, not a second source of truth: an event says something
// changed, and the existing classification then decides what it changed to. That
// keeps one authority for session state while letting it run when there is news
// instead of on a fixed timer.
const (
	// eventRefreshInterval rate-limits event-driven refreshes per session. An
	// agent animating a spinner in its title changes it several times a second,
	// and each refresh is an SSH round trip.
	eventRefreshInterval = 1500 * time.Millisecond

	// eventStreamRetryAfter is how long to wait before redialling a stream that
	// ended — most often because serve is not running on that remote.
	eventStreamRetryAfter = 60 * time.Second

	// notifyToastDelay is how long a needs-you toast stays up.
	notifyToastDelay = 8 * time.Second
)

// sessionEventMsg carries one event from a remote's stream.
type sessionEventMsg struct {
	host  string
	event server.SessionEvent
}

// sessionStreamEndedMsg reports that a remote's stream stopped, so it can be
// redialled later.
type sessionStreamEndedMsg struct {
	host string
	err  error
}

// sessionStream is a running `aiman pty events` for one remote.
type sessionStream struct {
	host   string
	events chan server.SessionEvent
	cancel context.CancelFunc
	// todoSwept is set once a full todo.summary has been scheduled for this
	// connection. The first event of any type, keepalive included, is what
	// proves serve is up.
	todoSwept bool
}

// startSessionStream launches the stream for a remote and returns a command that
// waits for its first event.
func (m *Model) startSessionStream(remote config.Remote) tea.Cmd {
	if m.streams == nil {
		m.streams = map[string]*sessionStream{}
	}
	if _, running := m.streams[remote.Host]; running {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	st := &sessionStream{
		host:   remote.Host,
		events: make(chan server.SessionEvent, 64),
		cancel: cancel,
	}
	m.streams[remote.Host] = st

	mgr := ssh.NewManager(ssh.Config{Host: remote.Host, User: remote.User, Root: remote.Root})
	cmd := mgr.SessionEventsCommand(ctx)
	m.log("session events: connecting to %s", remote.Host)

	return tea.Batch(
		runSessionStream(cmd, st),
		waitForSessionEvent(st),
		registerSessionsCmd(remote, sessionsForHost(m.allSessions, remote.Host)),
	)
}

// stopSessionStream ends a remote's stream.
func (m *Model) stopSessionStream(host string) {
	st, ok := m.streams[host]
	if !ok {
		return
	}
	st.cancel()
	delete(m.streams, host)
}

// runSessionStream reads the subprocess's stdout, feeding decoded events into
// the stream's channel until it ends.
func runSessionStream(cmd *exec.Cmd, st *sessionStream) tea.Cmd {
	return func() tea.Msg {
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			close(st.events)
			return sessionStreamEndedMsg{host: st.host, err: err}
		}
		if err := cmd.Start(); err != nil {
			close(st.events)
			return sessionStreamEndedMsg{host: st.host, err: err}
		}
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
		for scanner.Scan() {
			var ev server.SessionEvent
			if jerr := json.Unmarshal(scanner.Bytes(), &ev); jerr != nil {
				continue // a line we do not understand is not worth ending the stream
			}
			select {
			case st.events <- ev:
			default: // a full channel means the UI is behind; dropping is correct
			}
		}
		werr := cmd.Wait()
		close(st.events)
		return sessionStreamEndedMsg{host: st.host, err: werr}
	}
}

// waitForSessionEvent blocks for the stream's next event. Re-issued on each
// event, which is how a channel is consumed in this framework.
func waitForSessionEvent(st *sessionStream) tea.Cmd {
	return func() tea.Msg {
		ev, ok := <-st.events
		if !ok {
			return sessionStreamEndedMsg{host: st.host}
		}
		return sessionEventMsg{host: st.host, event: ev}
	}
}

// applySessionEvent reacts to one event and queues the wait for the next.
func (m *Model) applySessionEvent(msg sessionEventMsg) tea.Cmd {
	// A child's verdict rides on session_created and session_activity. It is
	// state, so it is kept even from a stream that was just stopped.
	m.applyChildCareEvent(msg.event)
	st, ok := m.streams[msg.host]
	if !ok {
		return nil // the stream was stopped; stop consuming it
	}
	next := waitForSessionEvent(st)
	sweep := m.maybeSweepTodos(st)
	follow := func(extra tea.Cmd) tea.Cmd {
		return tea.Batch(next, sweep, extra)
	}

	// A transcript event says the agent's transcript file grew. It is not
	// pane activity, so it never reaches eventSeen or the pane refresh.
	if msg.event.Type == "transcript" {
		return follow(m.transcriptEvent(msg.event.ID, msg.event.Subagent))
	}
	// To-do and steer events carry their own rev or queue count. They are not
	// evidence the pane changed, so they must not fall through to the refresh.
	if cmd, claimed := m.applyTodoEvent(msg.host, msg.event); claimed {
		return follow(cmd)
	}
	// usage is a report change, not pane activity. Refresh the selected
	// session and leave eventSeen alone so the pane is not polled.
	if msg.event.Type == "usage" {
		return follow(m.usageEventFetch(msg.event.ID))
	}
	// A finished review has no pane activity to refresh. Drop its hidden
	// reviewer row so the reviewing marker clears for every reviewer.
	if msg.event.Type == "verify" {
		m.dropReviewerRows(msg.event.ID)
		return follow(nil)
	}
	// serve has already decided this session needs the user. It is not
	// pane activity either, so it never queues a refresh. A CI escalation
	// also reads ci.get so that row shows the needs-you glyph.
	if msg.event.Type == "notify" {
		return follow(tea.Batch(m.notifyToast(msg.event), m.ciEscalationFetch(msg.event)))
	}

	// A feed event names an action or batch, never a session.
	if msg.event.Type == "feed" {
		return follow(m.feedEventFetch(msg.host))
	}
	if msg.event.Type == "local_models" {
		return follow(m.localModelsEventFetch(msg.host))
	}
	if msg.event.Type == "keepalive" || (msg.event.ID == "" && msg.event.Type != "session_created") {
		return follow(nil)
	}
	if msg.event.Type == "session_created" && msg.event.Session != nil {
		m.upsertLiveSession(sessionFromInfo(msg.host, *msg.event.Session))
		// An older serve stores no pin and sends none; the laptop's stays.
		if p := msg.event.Session.Pinned; p != nil {
			m.applyServePin(msg.event.Session.ID, *p)
		}
		return follow(nil)
	}
	// serve sends session_gone once a holder leaves its pty list. A helper or
	// child row has nothing left to show; a worker stays until a scan decides.
	if msg.event.Type == "session_gone" {
		m.dropGoneHelperRow(msg.event.ID)
		return follow(nil)
	}
	if msg.event.Type == "overview" {
		return follow(m.overviewEventFetch(msg.host))
	}
	if msg.event.Type == "session_forgotten" {
		m.dropForgottenRow(msg.event.ID)
		return follow(nil)
	}
	if m.eventSeen == nil {
		m.eventSeen = map[string]sessionEventState{}
	}
	state := m.eventSeen[msg.event.ID]
	state.title = msg.event.Title
	state.titleChanged = parseEventTime(msg.event.TitleChanged)
	state.lastOutput = parseEventTime(msg.event.LastOutput)

	// Immediate feedback while an agent is visibly working: a title that moved a
	// moment ago is direct evidence, and waiting for the next poll to show it
	// wastes the whole point of the stream. Anything more nuanced — blocked,
	// idle, exited — needs the pane, so it stays with the classifier.
	if cmds := m.markSessionBusyFromEvent(msg.event.ID, state); cmds != nil {
		m.eventSeen[msg.event.ID] = state
		return follow(cmds)
	}

	// Otherwise ask the classifier, rate-limited: the title changes several
	// times a second and each refresh is a round trip.
	if time.Since(state.lastRefresh) >= eventRefreshInterval {
		if sess, found := m.sessionByID(msg.event.ID); found {
			state.lastRefresh = time.Now()
			m.eventSeen[msg.event.ID] = state
			return follow(m.queuePreviewTick(sess))
		}
	}
	m.eventSeen[msg.event.ID] = state
	return follow(nil)
}

// notifyToast raises a toast for a notification that needs the user, or a
// host_update or host_pressure with its text, and returns nil for any other kind, so ended
// stays quiet in the TUI.
func (m *Model) notifyToast(ev server.SessionEvent) tea.Cmd {
	kind := domain.NotifyKind(ev.Kind)
	if kind == domain.NotifyHostUpdate || kind == domain.NotifyHostPressure {
		// No session and nothing to answer, but it is the laptop's notice that
		// a host moved to a new release.
		if ev.Text == "" {
			return nil
		}
		return m.showToast("● "+ev.Text, false, notifyToastDelay)
	}
	if kind == domain.NotifyResources && ev.ID == "" {
		// The host's slice is near its limit: no session to name.
		if ev.Text == "" {
			return nil
		}
		return m.showToast("● "+ev.Text, false, notifyToastDelay)
	}
	if !domain.NeedsYou(kind) {
		return nil
	}
	label := ev.ID
	if s, found := m.sessionByID(ev.ID); found {
		label = notify.Label(s.IssueKey, s.Name, s.ID)
	} else if r := []rune(ev.ID); len(r) > 8 {
		label = string(r[:8])
	}
	return m.showToast("● "+label+": "+domain.EventLabel(kind), kind == domain.NotifyError, notifyToastDelay)
}

// sessionEventState is the latest a stream has said about one session.
type sessionEventState struct {
	title        string
	titleChanged time.Time
	lastOutput   time.Time
	lastRefresh  time.Time
}

// markSessionBusyFromEvent shows a session as busy straight away when its title
// has just moved, returning nil when the event says nothing that certain.
func (m *Model) markSessionBusyFromEvent(id string, state sessionEventState) tea.Cmd {
	if state.titleChanged.IsZero() || time.Since(state.titleChanged) > pane.TitleActivityWindow {
		return nil
	}
	items := m.list.Items()
	for idx, it := range items {
		sessItem, ok := it.(item)
		if !ok || sessItem.session.ID != id {
			continue
		}
		if sessItem.activity == "busy" {
			return nil // already shown as busy; nothing to redraw
		}
		sessItem.activity = "busy"
		sessItem.needsInput = false
		items[idx] = sessItem
		m.list.SetItems(items)
		return func() tea.Msg { return nil }
	}
	return nil
}

// applyStreamEnded forgets a dead stream and schedules a redial.
func (m *Model) applyStreamEnded(msg sessionStreamEndedMsg) tea.Cmd {
	delete(m.streams, msg.host)
	// The next stream is a new connection. A host that looked too old, or whose
	// serve was down, gets another chance once that connection is up.
	delete(m.todoUnsupported, msg.host)
	delete(m.ciUnsupported, msg.host)
	if msg.err != nil {
		m.log("session events: %s ended (%v); retrying in %s", msg.host, msg.err, eventStreamRetryAfter)
	}
	host := msg.host
	return tea.Tick(eventStreamRetryAfter, func(time.Time) tea.Msg {
		return sessionStreamRetryMsg{host: host}
	})
}

// sessionStreamRetryMsg asks for a stream to be redialled.
type sessionStreamRetryMsg struct{ host string }

// ensureSessionStreams opens one event stream per configured remote.
// A remote with no sessions yet still needs the stream, or a CLI create
// never reaches the dashboard.
func (m *Model) ensureSessionStreams() tea.Cmd {
	want := map[string]config.Remote{}
	if m.cfg != nil {
		for _, r := range m.cfg.Remotes {
			if r.Host == "" {
				continue
			}
			want[r.Host] = r
		}
	}

	var cmds []tea.Cmd
	for host, remote := range want {
		if _, running := m.streams[host]; !running {
			if cmd := m.startSessionStream(remote); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	}
	for host := range m.streams {
		if _, still := want[host]; !still {
			m.stopSessionStream(host)
		}
	}
	if len(cmds) == 0 {
		return nil
	}
	return tea.Batch(cmds...)
}

// sessionByID finds a session in the model's own list.
func (m *Model) sessionByID(id string) (domain.Session, bool) {
	for _, s := range m.allSessions {
		if s.ID == id {
			return s, true
		}
	}
	return domain.Session{}, false
}

func sessionFromInfo(host string, info server.SessionInfo) domain.Session {
	return domain.Session{
		ID:               info.ID,
		Name:             info.Name,
		Group:            info.Group,
		ParentID:         info.ParentID,
		Role:             domain.SessionRole(info.Role),
		Unprotected:      info.Unprotected,
		IssueKey:         info.IssueKey,
		Branch:           info.Branch,
		RepoName:         info.RepoName,
		RemoteHost:       host,
		TerminalName:     info.TerminalName,
		Backend:          info.Backend,
		WorktreePath:     info.WorktreePath,
		WorkingDirectory: info.WorkingDirectory,
		Tunnels:          info.Tunnels,
		AgentName:        info.AgentName,
		LaunchModel:      info.LaunchModel,
		LaunchEffort:     info.LaunchEffort,
		Tier:             info.Tier,
		ReviewPR:         info.ReviewPR,
		FixPR:            info.FixPR,
		AgentSessionID:   info.AgentSessionID,
		AgentSessionPath: info.AgentSessionPath,
		AgentTitle:       info.Title,
		AgentEnded:       info.Ended,
		Status:           domain.SessionStatus(info.Status),
		Members:          membersFromInfo(info.Repos),
	}
}

// membersFromInfo is serve's repos list as a workspace session's members,
// in the order serve sent them.
func membersFromInfo(repos []server.SessionRepoInfo) []domain.SessionRepo {
	if len(repos) == 0 {
		return nil
	}
	out := make([]domain.SessionRepo, len(repos))
	for i, r := range repos {
		out[i] = domain.SessionRepo{Repo: r.Repo, Branch: r.Branch, BaseBranch: r.BaseBranch, WorktreePath: r.WorktreePath, Ord: i}
	}
	return out
}

func (m *Model) upsertLiveSession(s domain.Session) {
	if s.ID == "" {
		return
	}
	for i, existing := range m.allSessions {
		if existing.ID != s.ID {
			continue
		}
		m.allSessions[i] = overlayPersistedSessionFields(s, existing)
		m.allSessions[i].ID = s.ID
		if m.db != nil && !domain.IsEphemeralSessionID(s.ID) {
			_ = m.db.Save(context.Background(), &m.allSessions[i])
			m.saveMembers(m.allSessions[i])
		}
		m.maybeRefreshSessionList()
		return
	}
	if m.creatingPlaceholderFor(s) != nil {
		return
	}
	m.allSessions = append(m.allSessions, s)
	if m.db != nil && !domain.IsEphemeralSessionID(s.ID) {
		_ = m.db.Save(context.Background(), &s)
		m.saveMembers(s)
	}
	m.maybeRefreshSessionList()
}

// memberSetter is the laptop database's member writer; Save never writes
// members.
type memberSetter interface {
	SetSessionRepos(ctx context.Context, sessionID string, members []domain.SessionRepo) error
}

// saveMembers stores a session's members (workspace or attached) in the
// laptop database, so a restart lists them before serve announces the
// session again.
func (m *Model) saveMembers(s domain.Session) {
	if !s.HasMembers() || m.db == nil {
		return
	}
	if setter, ok := m.db.(memberSetter); ok {
		if err := setter.SetSessionRepos(context.Background(), s.ID, s.Members); err != nil {
			m.log("save members of %s: %v", s.ID, err)
		}
	}
}

func (m *Model) maybeRefreshSessionList() {
	if m.list.Height() > 0 || len(m.list.Items()) > 0 {
		m.applyRemoteFilter()
	}
}

func parseEventTime(v string) time.Time {
	if strings.TrimSpace(v) == "" {
		return time.Time{}
	}
	// The holder publishes RFC3339Nano, so fractional seconds have to parse.
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return time.Time{}
	}
	return t
}

// remoteByHost finds a configured remote by host.
func remoteByHost(cfg *config.Config, host string) (config.Remote, bool) {
	for _, r := range cfg.Remotes {
		if r.Host == host {
			return r, true
		}
	}
	return config.Remote{}, false
}
