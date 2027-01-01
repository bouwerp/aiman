package ui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/bouwerp/aiman/internal/transcript"
	"github.com/bouwerp/aiman/internal/usecase"
)

const (
	processTailMaxBytes     = 256 << 10
	transcriptSubPollEvery  = 2 * time.Second
	transcriptSubCallBudget = 30 * time.Second
)

// transcriptSubview shows a sub-agent's transcript or tails a background
// process's output. It is self-contained: it holds no Model state and only
// talks through the injected call.
type transcriptSubview struct {
	call    usecase.TranscriptCall
	session string
	// subagent is the sub-agent whose transcript (or whose process) this is.
	subagent string
	title    string

	// sub-agent view
	view  *usecase.TranscriptView
	cache *transcriptLineCache

	// process view
	process   bool
	processID string
	command   string
	output    string
	read      int64
	state     string
	exitCode  *int
	loaded    bool
	lastError string
}

type transcriptSubTranscriptMsg struct {
	owner *transcriptSubview
	view  *usecase.TranscriptView
	err   error
}

type transcriptSubProcessMsg struct {
	owner *transcriptSubview
	out   usecase.ProcessOutput
	err   error
}

type transcriptSubPollMsg struct{ owner *transcriptSubview }

// transcriptItemMsg carries one item read in full.
type transcriptItemMsg struct {
	session, subagent string
	item              transcript.Item
	err               error
}

func newSubagentSubview(call usecase.TranscriptCall, session, subagentID, title string) *transcriptSubview {
	return &transcriptSubview{
		call: call, session: session, subagent: subagentID, title: title,
		view:  usecase.NewTranscriptView(session, subagentID),
		cache: newTranscriptLineCache(),
	}
}

func newProcessSubview(call usecase.TranscriptCall, session, subagent, processID, command string) *transcriptSubview {
	return &transcriptSubview{
		call: call, session: session, subagent: subagent, title: command,
		process: true, processID: processID, command: command, state: "running",
	}
}

func (s *transcriptSubview) Init() tea.Cmd { return s.fetch() }

func (s *transcriptSubview) Title() string { return s.title }

// Running reports a process whose state is running.
func (s *transcriptSubview) Running() bool { return s.process && s.state == "running" }

func (s *transcriptSubview) fetch() tea.Cmd {
	call := s.call
	if s.process {
		since := s.read
		session, subagent, id := s.session, s.subagent, s.processID
		return func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), transcriptSubCallBudget)
			defer cancel()
			out, err := usecase.FetchProcessOutput(ctx, call, session, subagent, id, since)
			return transcriptSubProcessMsg{owner: s, out: out, err: err}
		}
	}
	v := s.view.Clone()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), transcriptSubCallBudget)
		defer cancel()
		var err error
		if v.Source == "" {
			err = v.Open(ctx, call)
		} else {
			err = v.Refresh(ctx, call)
		}
		return transcriptSubTranscriptMsg{owner: s, view: v, err: err}
	}
}

func (s *transcriptSubview) Update(msg tea.Msg) tea.Cmd {
	switch m := msg.(type) {
	case transcriptSubTranscriptMsg:
		if m.owner != s {
			return nil
		}
		if m.err != nil {
			s.lastError = m.err.Error()
			return nil
		}
		s.lastError = ""
		s.view = m.view
		s.loaded = true
	case transcriptSubProcessMsg:
		if m.owner != s {
			return nil
		}
		if m.err != nil {
			s.lastError = m.err.Error()
			if s.Running() {
				return s.poll()
			}
			return nil
		}
		s.lastError = ""
		s.loaded = true
		s.applyProcess(m.out)
		if s.Running() {
			return s.poll()
		}
	case transcriptSubPollMsg:
		if m.owner != s || !s.Running() {
			return nil
		}
		return s.fetch()
	case transcriptItemMsg:
		if m.err != nil || m.session != s.session || m.subagent != s.subagent || s.view == nil {
			return nil
		}
		v := s.view.Clone()
		v.Items = mergeFullItem(v.Items, m.item)
		s.view = v
	}
	return nil
}

func (s *transcriptSubview) poll() tea.Cmd {
	return tea.Tick(transcriptSubPollEvery, func(time.Time) tea.Msg { return transcriptSubPollMsg{owner: s} })
}

func (s *transcriptSubview) applyProcess(out usecase.ProcessOutput) {
	if out.Offset < s.read && out.Offset == 0 && s.read > 0 {
		s.output = ""
	}
	s.output += out.Data
	s.read = out.Size
	if out.State != "" {
		s.state = out.State
	}
	s.exitCode = out.ExitCode
	if len(s.output) > processTailMaxBytes {
		cut := s.output[len(s.output)-processTailMaxBytes:]
		if i := strings.IndexByte(cut, '\n'); i >= 0 && i+1 < len(cut) {
			cut = cut[i+1:]
		}
		s.output = cut
	}
}

func (s *transcriptSubview) Lines(width int) []string {
	if width < 1 {
		width = 1
	}
	if s.process {
		return s.processLines(width)
	}
	var lines []string
	if s.view != nil && len(s.view.Items) > 0 {
		lines = s.cache.render(s.view.Items, transcriptRenderOptions{Width: width}).Lines
	} else if s.lastError == "" {
		msg := "loading…"
		if s.loaded {
			msg = "no transcript yet"
		}
		lines = []string{trDim.Render(ansi.Truncate(msg, width, "…"))}
	}
	return s.withError(lines, width)
}

func (s *transcriptSubview) withError(lines []string, width int) []string {
	if s.lastError != "" {
		lines = append(lines, trErr.Render(ansi.Truncate("error: "+s.lastError, width, "…")))
	}
	return lines
}

func (s *transcriptSubview) processLines(width int) []string {
	state := s.state
	if state == "exited" && s.exitCode != nil {
		state = fmt.Sprintf("exited %d", *s.exitCode)
	}
	head := ansi.Truncate("$ "+s.command, max(width-len(state)-3, 1), "…") + " · " + state
	lines := []string{trTool.Render(ansi.Truncate(head, width, "…"))}
	if !s.loaded && s.lastError == "" {
		lines = append(lines, trDim.Render("loading…"))
	}
	text := strings.TrimRight(strings.ReplaceAll(s.output, "\r", ""), "\n")
	if text != "" {
		for _, l := range strings.Split(text, "\n") {
			l = strings.ReplaceAll(l, "\t", "    ")
			wrapped := ansi.Hardwrap(l, width, true)
			lines = append(lines, strings.Split(wrapped, "\n")...)
		}
	}
	return s.withError(lines, width)
}

// fetchFullItem reads one item in full and yields a transcriptItemMsg.
func fetchFullItem(call usecase.TranscriptCall, session, subagent, id string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), transcriptSubCallBudget)
		defer cancel()
		it, err := usecase.FetchTranscriptItem(ctx, call, session, subagent, id)
		return transcriptItemMsg{session: session, subagent: subagent, item: it, err: err}
	}
}

// mergeFullItem returns a copy of items with the item of the same ID replaced
// by full, unless full is older than the current one.
func mergeFullItem(items []transcript.Item, full transcript.Item) []transcript.Item {
	out := append([]transcript.Item(nil), items...)
	for i := range out {
		if out[i].ID == full.ID && full.Rev >= out[i].Rev {
			out[i] = full
		}
	}
	return out
}
