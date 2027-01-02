package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/bouwerp/aiman/internal/domain"
)

// feedPanelRows is how many insights the panel under the session list shows.
const feedPanelRows = 4

// feedSessionIntel is what the TUI knows of the feed for one session: the
// newest topic insights for its entities and feed.intel's count.
type feedSessionIntel struct {
	topics   []string
	insights []domain.FeedInsight
	count    int
	inflight bool
	readAt   time.Time
}

// feedIntelMsg answers one read of a session's insights and intel count.
type feedIntelMsg struct {
	host, session string
	topics        []string
	insights      []domain.FeedInsight
	count         int
	err           error
}

// feedSessionTopics are the feed topics a session names: its issue and its
// repositories, in that order.
func feedSessionTopics(s domain.Session) []string {
	var cands []domain.FeedEntity
	if s.IssueKey != "" {
		cands = append(cands, domain.FeedEntity{Kind: domain.FeedEntityIssue, Value: s.IssueKey})
	}
	if s.RepoName != "" {
		cands = append(cands, domain.FeedEntity{Kind: domain.FeedEntityRepo, Value: s.RepoName})
	}
	for _, mem := range s.Members {
		cands = append(cands, domain.FeedEntity{Kind: domain.FeedEntityRepo, Value: mem.Repo})
	}
	var out []string
	seen := map[string]bool{}
	for _, e := range cands {
		n, ok := domain.NormalizeFeedEntity(e)
		if !ok || seen[n.Topic()] {
			continue
		}
		seen[n.Topic()] = true
		out = append(out, n.Topic())
	}
	return out
}

// feedOnFor reports the host of s when its feed is on.
func (m *Model) feedOnFor(s domain.Session) (string, bool) {
	r, ok := resolveRemote(m.cfg, s)
	if !ok {
		return "", false
	}
	st := m.feed[r.Host]
	if st == nil || !st.read || st.off {
		return "", false
	}
	return r.Host, true
}

// feedIntelFetch reads a session's panel insights and intel count. A
// background read takes a free slot or is left to drainPending.
func (m *Model) feedIntelFetch(s domain.Session, class fetchClass) tea.Cmd {
	host, ok := m.feedOnFor(s)
	if !ok || s.ID == "" || s.Role.Hidden() {
		return nil
	}
	r, ok := m.feedRemote(host)
	if !ok {
		return nil
	}
	if m.feedIntel == nil {
		m.feedIntel = map[string]*feedSessionIntel{}
	}
	st := m.feedIntel[s.ID]
	if st == nil {
		st = &feedSessionIntel{}
		m.feedIntel[s.ID] = st
	}
	if st.inflight {
		return nil
	}
	topics := feedSessionTopics(s)
	rpc := feedRPC
	read := func(ctx context.Context) feedIntelMsg {
		out := feedIntelMsg{host: host, session: s.ID, topics: topics}
		if len(topics) > 0 {
			raw, err := rpc(ctx, r, "feed.insights", map[string]any{"kind": string(domain.FeedInsightTopic), "topics": topics, "limit": feedPanelRows})
			if err != nil {
				out.err = err
				return out
			}
			var res struct {
				Insights []domain.FeedInsight `json:"insights"`
			}
			if err := json.Unmarshal(raw, &res); err != nil {
				out.err = fmt.Errorf("feed.insights: %w", err)
				return out
			}
			out.insights = res.Insights
		}
		raw, err := rpc(ctx, r, "feed.intel", map[string]any{"session": s.ID})
		if err != nil {
			out.err = err
			return out
		}
		var res struct {
			Count int `json:"count"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			out.err = fmt.Errorf("feed.intel: %w", err)
			return out
		}
		out.count = res.Count
		return out
	}
	budget := m.hostBudget
	if class == fetchForeground {
		st.inflight = true
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), feedRPCTimeout)
			defer cancel()
			release, err := budgetAcquire(ctx, budget, host)
			if err != nil {
				return feedIntelMsg{host: host, session: s.ID, err: err}
			}
			msg := read(ctx)
			release(callTimedOut(msg.err))
			return msg
		}
	}
	release, ok := m.budgetTry(host)
	if !ok {
		m.markPending("feed.intel", host, s.ID)
		return nil
	}
	st.inflight = true
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), feedRPCTimeout)
		defer cancel()
		msg := read(ctx)
		release(callTimedOut(msg.err))
		return msg
	}
}

// feedIntelSelected reads the selected session's intel when it is on host.
func (m *Model) feedIntelSelected(host string) tea.Cmd {
	it, ok := m.selectedSessionItem()
	if !ok {
		return nil
	}
	if h, ok := m.feedOnFor(it.session); !ok || h != host {
		return nil
	}
	return m.feedIntelFetch(it.session, fetchBackground)
}

func (m *Model) applyFeedIntel(msg feedIntelMsg) {
	if m.feedIntel == nil {
		m.feedIntel = map[string]*feedSessionIntel{}
	}
	st := m.feedIntel[msg.session]
	if st == nil {
		st = &feedSessionIntel{}
		m.feedIntel[msg.session] = st
	}
	st.inflight = false
	if msg.err != nil {
		if feedUnsupported(msg.err) {
			st.insights, st.count = nil, 0
		}
		return
	}
	ins := append([]domain.FeedInsight(nil), msg.insights...)
	sort.SliceStable(ins, func(i, j int) bool { return ins[i].At.After(ins[j].At) })
	if len(ins) > feedPanelRows {
		ins = ins[:feedPanelRows]
	}
	st.topics, st.insights, st.count, st.readAt = msg.topics, ins, msg.count, time.Now()
	if m.focus == focusFeed {
		m.feedCursor = min(m.feedCursor, max(0, len(ins)-1))
	}
}

// selectedFeedIntel is the selected session's intel, nil when none is known.
func (m *Model) selectedFeedIntel() *feedSessionIntel {
	it, ok := m.selectedSessionItem()
	if !ok || m.feedIntel == nil {
		return nil
	}
	return m.feedIntel[it.session.ID]
}

// feedPanelHeight is the rows the panel takes under the columns.
func (m *Model) feedPanelHeight() int {
	if m.currentTab != tabSessions {
		return 0
	}
	st := m.selectedFeedIntel()
	if st == nil || len(st.insights) == 0 {
		return 0
	}
	return len(st.insights) + 1
}

// renderFeedPanel lists the newest insights for the selected session's
// entities. Insight text is untrusted and shown as plain text.
func (m *Model) renderFeedPanel(width int) string {
	if m.currentTab != tabSessions {
		return ""
	}
	st := m.selectedFeedIntel()
	if st == nil || len(st.insights) == 0 {
		return ""
	}
	head := lipgloss.NewStyle().Foreground(a1Dim)
	title := "intel"
	if m.focus == focusFeed {
		title = lipgloss.NewStyle().Bold(true).Render("intel")
	} else {
		title = head.Render(title)
	}
	lines := []string{title + head.Render(" · "+strings.Join(st.topics, " "))}
	for i, in := range st.insights {
		marker := "  "
		if m.focus == focusFeed && i == m.feedCursor {
			marker = "▸ "
		}
		meta := fmt.Sprintf("%s v%d %s  ", in.Topic, in.Version, overviewTime(in.At))
		lines = append(lines, truncatePlain(marker+meta+feedPlain(in.Text), width))
	}
	return strings.Join(lines, "\n")
}

// withFeedIntel adds "intel <n>" to the meta line when feed.intel counted
// events for the session.
func (m *Model) withFeedIntel(meta, id string) string {
	st := m.feedIntel[id]
	if st == nil || st.count <= 0 {
		return meta
	}
	item := lipgloss.NewStyle().Foreground(a1Dim).Render(fmt.Sprintf("intel %d", st.count))
	if meta == "" {
		return item
	}
	return meta + lipgloss.NewStyle().Foreground(a1Dim).Render(" · ") + item
}

// enterFeedFocus moves the keys to the panel when it has rows.
func (m *Model) enterFeedFocus() {
	st := m.selectedFeedIntel()
	if st == nil || len(st.insights) == 0 {
		return
	}
	m.focus = focusFeed
	m.feedCursor = min(m.feedCursor, len(st.insights)-1)
}

func (m *Model) handleFeedKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	st := m.selectedFeedIntel()
	if st == nil || len(st.insights) == 0 {
		m.focus = focusList
		return m, nil
	}
	switch msg.String() {
	case "esc", "ctrl+e":
		m.focus = focusList
	case "j", "down":
		if m.feedCursor < len(st.insights)-1 {
			m.feedCursor++
		}
	case "k", "up":
		if m.feedCursor > 0 {
			m.feedCursor--
		}
	case "enter":
		in := st.insights[min(m.feedCursor, len(st.insights)-1)]
		m.focus = focusList
		return m, m.openFeedTopic(in.Topic)
	}
	return m, nil
}

// feedPlain folds untrusted text to one line of printable characters, so a
// control sequence in it cannot reach the terminal.
func feedPlain(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}
