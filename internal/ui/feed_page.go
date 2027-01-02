package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// Feed page tabs: tab cycles them.
const (
	feedTabEvents = iota
	feedTabTopics
	feedTabDaily
	feedTabSources
)

var feedTabNames = []string{"Events", "Topics", "Daily", "Sources"}

// feedSearchPage is how many events one feed.search read asks for.
const feedSearchPage = 50

// feedEventHit is one feed.search entry.
type feedEventHit struct {
	domain.FeedEvent
	Snippet string `json:"snippet"`
}

// feedSourceView is one feed.sources subscription as the page shows it.
type feedSourceView struct {
	ID          string     `json:"id"`
	Kind        string     `json:"kind"`
	Account     string     `json:"account"`
	Enabled     bool       `json:"enabled"`
	PausedUntil *time.Time `json:"paused_until"`
	Interval    string     `json:"interval"`
	State       string     `json:"state"`
	Detail      string     `json:"detail"`
	Events7d    int        `json:"events_7d"`
	Stats7d     feedStats  `json:"stats_7d"`
	Health      struct {
		Error string `json:"error"`
	} `json:"health"`
}

// feedStats is serve's FeedStats: cost and acted-on figures of a period.
type feedStats struct {
	CostUSD      float64  `json:"cost_usd"`
	CostUnpriced int      `json:"cost_unpriced_batches"`
	Opened       int      `json:"opened"`
	Referenced   int      `json:"referenced"`
	Ignored      int      `json:"ignored"`
	IntelReads   int      `json:"intel_reads"`
	Quiet        []string `json:"quiet"`
}

// costText is the cost with two decimals; "-" when only unpriced batches ran.
func (st feedStats) costText() string {
	if st.CostUSD == 0 && st.CostUnpriced > 0 {
		return "-"
	}
	return fmt.Sprintf("$%.2f", st.CostUSD)
}

// actedText is opened/rated, "-" when nothing is rated.
func (st feedStats) actedText() string {
	rated := st.Opened + st.Referenced + st.Ignored
	if rated == 0 {
		return "-"
	}
	return fmt.Sprintf("%d/%d", st.Opened, rated)
}

// feedAccountView is one feed.sources account.
type feedAccountView struct {
	Kind       string `json:"kind"`
	Name       string `json:"name"`
	Subscribed bool   `json:"subscribed"`
	Detail     string `json:"detail"`
}

// feedEventDetail is feed.event's answer.
type feedEventDetail struct {
	Event    domain.FeedEvent `json:"event"`
	Document *struct {
		Bytes int    `json:"bytes"`
		Text  string `json:"text"`
		EOF   bool   `json:"eof"`
	} `json:"document"`
	Insights []domain.FeedInsight `json:"insights"`
	Related  []domain.FeedEvent   `json:"related"`
}

// feedPageView is the Feed page opened with F: one host's events, topic
// insights, daily summaries and subscriptions.
type feedPageView struct {
	host string
	tab  int
	// topic narrows the Topics tab to one topic; entity narrows Events.
	topic, entity string
	events        []feedEventHit
	nextBefore    int64
	insights      []domain.FeedInsight
	sources       []feedSourceView
	accounts      []feedAccountView
	detail        *feedEventDetail
	cursor        int
	loading       bool
	err, notice   string
}

// feedPageMsg answers one page read.
type feedPageMsg struct {
	host       string
	tab        int
	events     []feedEventHit
	nextBefore int64
	more       bool
	insights   []domain.FeedInsight
	sources    []feedSourceView
	accounts   []feedAccountView
	detail     *feedEventDetail
	err        error
}

// feedSourceOpMsg answers one change of a subscription.
type feedSourceOpMsg struct {
	host, notice string
	err          error
}

// feedPageHost is the selected session's host when its feed is on, else the
// first host with a feed.
func (m *Model) feedPageHost() (string, bool) {
	if it, ok := m.selectedSessionItem(); ok {
		if h, ok := m.feedOnFor(it.session); ok {
			return h, true
		}
	}
	hosts := m.feedHosts()
	if len(hosts) == 0 {
		return "", false
	}
	return hosts[0], true
}

// enterFeedPage opens the Feed page on its Events tab.
func (m *Model) enterFeedPage() tea.Cmd {
	return m.openFeedPage(feedTabEvents, "")
}

// openFeedTopic opens the Feed page's Topics tab on one topic.
func (m *Model) openFeedTopic(topic string) tea.Cmd {
	return m.openFeedPage(feedTabTopics, topic)
}

func (m *Model) openFeedPage(tab int, topic string) tea.Cmd {
	host, ok := m.feedPageHost()
	if !ok {
		return m.showToast("feed: no host has the feed on (Admin Menu → Feed)", false, 4*time.Second)
	}
	m.feedPage = &feedPageView{host: host, tab: tab, topic: topic, loading: true}
	m.state = viewStateFeed
	return m.feedPageReadCmd(m.feedPage)
}

// feedPageReadCmd reads what the page's tab shows, waiting for a foreground
// slot.
func (m *Model) feedPageReadCmd(p *feedPageView) tea.Cmd {
	return m.feedPageCall(p.host, func(ctx context.Context, rpc serveCall, r config.Remote) feedPageMsg {
		return readFeedTab(ctx, rpc, r, p.tab, p.topic, p.entity, 0)
	})
}

// feedPageCall runs read in a foreground slot of host.
func (m *Model) feedPageCall(host string, read func(context.Context, serveCall, config.Remote) feedPageMsg) tea.Cmd {
	r, ok := m.feedRemote(host)
	if !ok {
		return nil
	}
	budget := m.hostBudget
	rpc := feedRPC
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), feedRPCTimeout)
		defer cancel()
		release, err := budgetAcquire(ctx, budget, r.Host)
		if err != nil {
			return feedPageMsg{host: r.Host, tab: -1, err: err}
		}
		msg := read(ctx, rpc, r)
		msg.host = r.Host
		release(callTimedOut(msg.err))
		return msg
	}
}

func decodeFeed(raw json.RawMessage, err error, method string, into any) error {
	if err != nil {
		return err
	}
	if uerr := json.Unmarshal(raw, into); uerr != nil {
		return fmt.Errorf("%s: %w", method, uerr)
	}
	return nil
}

// readFeedTab reads one tab; before > 0 reads the next older events.
func readFeedTab(ctx context.Context, rpc serveCall, r config.Remote, tab int, topic, entity string, before int64) feedPageMsg {
	out := feedPageMsg{tab: tab, more: before > 0}
	switch tab {
	case feedTabEvents:
		params := map[string]any{"limit": feedSearchPage}
		if entity != "" {
			params["entity"] = entity
		}
		if before > 0 {
			params["before_id"] = before
		}
		var res struct {
			Events       []feedEventHit `json:"events"`
			More         bool           `json:"more"`
			NextBeforeID int64          `json:"next_before_id"`
		}
		raw, err := rpc(ctx, r, "feed.search", params)
		out.err = decodeFeed(raw, err, "feed.search", &res)
		out.events = res.Events
		if res.More {
			out.nextBefore = res.NextBeforeID
		}
	case feedTabTopics, feedTabDaily:
		kind := domain.FeedInsightTopic
		if tab == feedTabDaily {
			kind = domain.FeedInsightDaily
		}
		params := map[string]any{"kind": string(kind), "limit": 200}
		if topic != "" {
			params["topic"] = topic
		}
		var res struct {
			Insights []domain.FeedInsight `json:"insights"`
		}
		raw, err := rpc(ctx, r, "feed.insights", params)
		out.err = decodeFeed(raw, err, "feed.insights", &res)
		out.insights = res.Insights
	case feedTabSources:
		var res struct {
			Subscriptions []feedSourceView  `json:"subscriptions"`
			Accounts      []feedAccountView `json:"accounts"`
		}
		raw, err := rpc(ctx, r, "feed.sources", map[string]any{})
		out.err = decodeFeed(raw, err, "feed.sources", &res)
		out.sources, out.accounts = res.Subscriptions, res.Accounts
	}
	return out
}

func (m *Model) applyFeedPage(msg feedPageMsg) {
	p := m.feedPage
	if p == nil || p.host != msg.host {
		return
	}
	p.loading = false
	if msg.err != nil {
		p.err = msg.err.Error()
		return
	}
	p.err = ""
	if msg.detail != nil {
		p.detail = msg.detail
		return
	}
	if msg.tab != p.tab {
		return
	}
	switch msg.tab {
	case feedTabEvents:
		if msg.more {
			p.events = append(p.events, msg.events...)
		} else {
			p.events = msg.events
		}
		p.nextBefore = msg.nextBefore
	case feedTabTopics, feedTabDaily:
		p.insights = msg.insights
		sort.SliceStable(p.insights, func(i, j int) bool { return p.insights[i].At.After(p.insights[j].At) })
	case feedTabSources:
		p.sources, p.accounts = msg.sources, msg.accounts
	}
	p.cursor = min(p.cursor, max(0, m.feedPageLen()-1))
}

func (m *Model) applyFeedSourceOp(msg feedSourceOpMsg) tea.Cmd {
	p := m.feedPage
	if p == nil || p.host != msg.host {
		return nil
	}
	if msg.err != nil {
		p.err = msg.err.Error()
		return nil
	}
	p.err, p.notice = "", msg.notice
	if p.tab == feedTabSources && m.state == viewStateFeed {
		return m.feedPageReadCmd(p)
	}
	return nil
}

// feedPageLen is the number of selectable rows in the current tab.
func (m *Model) feedPageLen() int {
	p := m.feedPage
	switch p.tab {
	case feedTabEvents:
		return len(p.events)
	case feedTabTopics, feedTabDaily:
		return len(p.insights)
	case feedTabSources:
		return len(p.sources)
	}
	return 0
}

func (m *Model) handleFeedPageUpdate(msg tea.Msg) (tea.Model, tea.Cmd) {
	km, ok := msg.(tea.KeyPressMsg)
	p := m.feedPage
	if !ok || p == nil {
		return m, nil
	}
	if p.detail != nil {
		if s := km.String(); s == "esc" || s == "q" || s == "enter" {
			p.detail = nil
		}
		return m, nil
	}
	switch km.String() {
	case "esc", "q":
		if p.topic != "" || p.entity != "" {
			p.topic, p.entity, p.cursor, p.loading = "", "", 0, true
			return m, m.feedPageReadCmd(p)
		}
		m.state = viewStateMain
		return m, nil
	case "tab", "shift+tab":
		step := 1
		if km.String() == "shift+tab" {
			step = len(feedTabNames) - 1
		}
		p.tab = (p.tab + step) % len(feedTabNames)
		p.topic, p.entity, p.cursor, p.loading, p.notice = "", "", 0, true, ""
		return m, m.feedPageReadCmd(p)
	case "r", "R":
		p.loading = true
		return m, m.feedPageReadCmd(p)
	case "j", "down":
		if p.cursor < m.feedPageLen()-1 {
			p.cursor++
		} else if p.tab == feedTabEvents && p.nextBefore > 0 && !p.loading {
			p.loading = true
			before, entity := p.nextBefore, p.entity
			return m, m.feedPageCall(p.host, func(ctx context.Context, rpc serveCall, r config.Remote) feedPageMsg {
				return readFeedTab(ctx, rpc, r, feedTabEvents, "", entity, before)
			})
		}
	case "k", "up":
		if p.cursor > 0 {
			p.cursor--
		}
	case "enter":
		return m, m.feedPageEnter(p)
	default:
		if p.tab == feedTabSources {
			return m, m.feedSourceKey(p, km.String())
		}
	}
	return m, nil
}

// feedPageEnter opens the row under the cursor: an event's detail, or the
// events of a topic.
func (m *Model) feedPageEnter(p *feedPageView) tea.Cmd {
	if m.feedPageLen() == 0 {
		return nil
	}
	switch p.tab {
	case feedTabEvents:
		id := p.events[p.cursor].ID
		p.loading = true
		return m.feedPageCall(p.host, func(ctx context.Context, rpc serveCall, r config.Remote) feedPageMsg {
			var d feedEventDetail
			raw, err := rpc(ctx, r, "feed.event", map[string]any{"id": id})
			if err := decodeFeed(raw, err, "feed.event", &d); err != nil {
				return feedPageMsg{tab: -1, err: err}
			}
			return feedPageMsg{tab: -1, detail: &d}
		})
	case feedTabTopics:
		p.tab, p.entity, p.topic, p.cursor, p.loading = feedTabEvents, p.insights[p.cursor].Topic, "", 0, true
		return m.feedPageReadCmd(p)
	}
	return nil
}

// feedSourceKey changes the subscription under the cursor: o switches it on
// or off, p pauses it for an hour or resumes it, t queues a test.
func (m *Model) feedSourceKey(p *feedPageView, key string) tea.Cmd {
	if len(p.sources) == 0 {
		return nil
	}
	r, ok := m.feedRemote(p.host)
	if !ok {
		return nil
	}
	s := p.sources[p.cursor]
	params := map[string]any{"id": s.ID}
	var notice string
	test := false
	switch key {
	case "o":
		params["enabled"] = !s.Enabled
		notice = s.ID + " switched " + onOffText(!s.Enabled)
	case "p":
		if s.PausedUntil != nil {
			params["paused_until"] = time.Time{}.Format(time.RFC3339)
			notice = s.ID + " resumed"
		} else {
			params["paused_until"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
			notice = s.ID + " paused for 1h"
		}
	case "t":
		test = true
		notice = "test queued for " + s.ID
	default:
		return nil
	}
	rpc := feedRPC
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), feedRPCTimeout)
		defer cancel()
		var err error
		if test {
			_, err = rpc(ctx, r, "feed.source_test", params)
		} else {
			_, err = rpc(ctx, r, "feed.source_set", params)
		}
		return feedSourceOpMsg{host: r.Host, notice: notice, err: err}
	}
}

func onOffText(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func (m *Model) renderFeedPage() string {
	p := m.feedPage
	if p == nil {
		return docStyle.Render("\n  No feed.\n")
	}
	title := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	errStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("1"))
	width := max(m.width-8, 40)

	var tabs []string
	for i, name := range feedTabNames {
		if i == p.tab {
			tabs = append(tabs, lipgloss.NewStyle().Bold(true).Render("["+name+"]"))
		} else {
			tabs = append(tabs, dim.Render(name))
		}
	}
	var b strings.Builder
	b.WriteString("\n  " + title.Render("Feed on "+remoteNameForHost(m.cfg, p.host)) + "\n")
	b.WriteString("  " + m.feedStatusLine(p.host) + "\n")
	b.WriteString("  " + strings.Join(tabs, "  ") + "\n")
	if f := p.topic + p.entity; f != "" {
		b.WriteString("  " + dim.Render("filter "+f+" · esc clears") + "\n")
	}
	b.WriteString("\n")

	var lines []string
	if p.detail != nil {
		lines = feedDetailLines(p.detail, width)
	} else {
		lines = m.feedPageLines(p, width)
	}
	if p.loading && len(lines) == 0 {
		lines = []string{dim.Render("Reading…")}
	}
	room := max(m.height-12, 5)
	start := 0
	if p.detail == nil && p.cursor >= room/2 {
		start = min(p.cursor*feedRowsPer(p), max(0, len(lines)-room))
	}
	end := min(len(lines), start+room)
	for _, l := range lines[start:end] {
		b.WriteString("  " + l + "\n")
	}
	b.WriteString("\n")
	if p.err != "" {
		b.WriteString("  " + errStyle.Render(firstLineOf(p.err)) + "\n")
	}
	if p.notice != "" {
		b.WriteString("  " + dim.Render(p.notice) + "\n")
	}
	b.WriteString("  " + dim.Render(feedPageHelp(p)) + "\n")
	return docStyle.Render(b.String())
}

// feedRowsPer is how many lines one row of the tab takes.
func feedRowsPer(p *feedPageView) int {
	if p.tab == feedTabSources {
		return 1
	}
	return 2
}

func feedPageHelp(p *feedPageView) string {
	switch {
	case p.detail != nil:
		return "esc back"
	case p.tab == feedTabEvents:
		return "tab next tab · j/k move · enter open · r reload · esc back"
	case p.tab == feedTabTopics:
		return "tab next tab · j/k move · enter events of the topic · r reload · esc back"
	case p.tab == feedTabSources:
		return "tab next tab · j/k move · o on/off · p pause 1h/resume · t test · r reload · esc back (other changes: aiman feed source)"
	}
	return "tab next tab · j/k move · r reload · esc back"
}

// feedStatusLine is the host's collector state, last batch and today's runs.
func (m *Model) feedStatusLine(host string) string {
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	st := m.feed[host]
	if st == nil || !st.read {
		return dim.Render("status not read yet")
	}
	s := st.status
	parts := []string{"collector " + s.Collector.State}
	if b := s.LastBatch; b != nil {
		line := fmt.Sprintf("last batch %d %s %s", b.ID, b.State, overviewTime(feedBatchTime(*b)))
		if b.Agent != "" {
			line += " · " + strings.TrimSpace(b.Agent+" "+b.Model)
		}
		parts = append(parts, line)
	}
	parts = append(parts, fmt.Sprintf("%d batches today", s.BatchesToday), fmt.Sprintf("%d pending events", s.Pending))
	line := dim.Render(strings.Join(parts, " · "))
	st7 := s.Stats7d
	return line + "\n  " + dim.Render(fmt.Sprintf("7d: %s · %s acted · %d intel reads", st7.costText(), st7.actedText(), st7.IntelReads))
}

// feedPageLines draws the tab. Titles, snippets and insight text are
// untrusted and shown as plain text.
func (m *Model) feedPageLines(p *feedPageView, width int) []string {
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	cur := func(i int) string {
		if i == p.cursor {
			return "▸ "
		}
		return "  "
	}
	var lines []string
	switch p.tab {
	case feedTabEvents:
		if len(p.events) == 0 && !p.loading {
			return []string{dim.Render("No events.")}
		}
		for i, e := range p.events {
			lines = append(lines, truncatePlain(fmt.Sprintf("%s%s %-18s %s", cur(i), overviewTime(e.At), e.Sub, feedPlain(e.Title)), width),
				dim.Render(truncatePlain("      "+feedPlain(e.Snippet), width)))
		}
		if p.nextBefore > 0 {
			lines = append(lines, dim.Render("  j past the end loads older events"))
		}
	case feedTabTopics, feedTabDaily:
		if len(p.insights) == 0 && !p.loading {
			return []string{dim.Render("No insights yet.")}
		}
		for i, in := range p.insights {
			lines = append(lines, truncatePlain(fmt.Sprintf("%s%s v%d %s  %d events", cur(i), in.Topic, in.Version, overviewTime(in.At), len(in.EventIDs)), width),
				truncatePlain("      "+feedPlain(in.Text), width))
		}
	case feedTabSources:
		if len(p.sources) == 0 && !p.loading {
			lines = append(lines, dim.Render("No subscriptions. Add one with aiman feed source add."))
		}
		for i, s := range p.sources {
			lines = append(lines, truncatePlain(cur(i)+feedSourceLine(s), width))
		}
		if len(p.accounts) > 0 {
			lines = append(lines, "", dim.Render("accounts"))
		}
		for _, a := range p.accounts {
			mark := "  "
			if a.Subscribed {
				mark = "✓ "
			}
			lines = append(lines, dim.Render(truncatePlain("  "+mark+a.Kind+"/"+a.Name+"  "+feedPlain(a.Detail), width)))
		}
	}
	return lines
}

func feedSourceLine(s feedSourceView) string {
	state := strings.ReplaceAll(s.State, "_", " ")
	if s.Detail != "" {
		state += " (" + feedPlain(s.Detail) + ")"
	}
	if s.PausedUntil != nil {
		state += " until " + s.PausedUntil.Local().Format("Jan 2 15:04")
	}
	if s.Health.Error != "" {
		state += " · " + feedPlain(s.Health.Error)
	}
	if len(s.Stats7d.Quiet) > 0 {
		state += " · quiet: " + strings.Join(s.Stats7d.Quiet, ", ")
	}
	return fmt.Sprintf("%-26s %-12s %-3s every %-4s %4d/7d %7s/7d acted %-5s  %s", s.ID, s.Account, onOffText(s.Enabled), s.Interval, s.Events7d,
		s.Stats7d.costText(), s.Stats7d.actedText(), state)
}

// feedDetailLines draws one event: its fields, insights, the start of its
// document and related events, all as plain text.
func feedDetailLines(d *feedEventDetail, width int) []string {
	dim := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	e := d.Event
	lines := []string{
		truncatePlain(fmt.Sprintf("event %d · %s · %s · %s", e.ID, e.Sub, e.Kind, overviewTime(e.At)), width),
		truncatePlain(feedPlain(e.Title), width),
	}
	if e.URL != "" {
		lines = append(lines, dim.Render(truncatePlain(feedPlain(e.URL), width)))
	}
	lines = append(lines, feedWrap(e.Body, width, 12)...)
	for _, in := range d.Insights {
		lines = append(lines, "", dim.Render(fmt.Sprintf("%s v%d", in.Topic, in.Version)))
		lines = append(lines, feedWrap(in.Text, width, 6)...)
	}
	if d.Document != nil {
		lines = append(lines, "", dim.Render(fmt.Sprintf("document, %d bytes (aiman feed show %d for all of it)", d.Document.Bytes, e.ID)))
		lines = append(lines, feedWrap(d.Document.Text, width, 12)...)
	}
	if len(d.Related) > 0 {
		lines = append(lines, "", dim.Render("related"))
	}
	for _, r := range d.Related {
		lines = append(lines, truncatePlain(fmt.Sprintf("  %d %s %s", r.ID, r.Sub, feedPlain(r.Title)), width))
	}
	return lines
}

// feedWrap cuts untrusted text into at most n lines of width.
func feedWrap(s string, width, n int) []string {
	var out []string
	for _, para := range strings.Split(s, "\n") {
		para = feedPlain(para)
		for para != "" && len(out) < n {
			cut := min(len([]rune(para)), width)
			r := []rune(para)
			out = append(out, string(r[:cut]))
			para = strings.TrimSpace(string(r[cut:]))
		}
		if len(out) >= n {
			break
		}
	}
	return out
}
