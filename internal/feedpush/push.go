package feedpush

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	maxLines    = 5
	maxLineRune = 120
)

// Pusher sends at most one note per session per MinGap and keeps the rest.
type Pusher struct {
	Path   string        // ~/.aiman/feed/push.json: {"high_water": n, "last_sent": {"<session id>": "<RFC 3339>"}}
	MinGap time.Duration // feed.push.min_gap, default 30m
	Send   func(ctx context.Context, sessionID, text string) error
	// Record runs after a successful Send with the ids the note shows; nil skips it.
	Record func(ctx context.Context, sessionID string, ids []int64) error
	// Deliver, when set, sends the note in place of Send and returns its
	// steering note id.
	Deliver func(ctx context.Context, sessionID, text string) (int64, error)
	// RecordPush, when set, runs in place of Record with the note id and the
	// note's shown events.
	RecordPush func(ctx context.Context, sessionID string, p Pushed) error
	// Outcomes lists decided pushes since a time; nil turns auto-quiet off.
	Outcomes func(ctx context.Context, since time.Time) ([]RuleOutcome, error)
	// OnQuiet runs once when a rule goes quiet, with the rated pushes counted.
	OnQuiet func(ctx context.Context, sub, rule string, rated int)
	Now     func() time.Time

	mu      sync.Mutex
	loaded  bool
	state   pushState
	pending map[string][]Hit
}

type pushState struct {
	HighWater int64             `json:"high_water"`
	LastSent  map[string]string `json:"last_sent"`
	// Quiet maps "sub|rule" to when the rule went quiet; Reset maps it to
	// the time from which its pushes count again; ResetSubs does so for a
	// whole subscription (Unquiet).
	Quiet     map[string]string `json:"quiet,omitempty"`
	Reset     map[string]string `json:"reset,omitempty"`
	ResetSubs map[string]string `json:"reset_subs,omitempty"`
}

func (p *Pusher) load() {
	if p.loaded {
		return
	}
	p.loaded = true
	p.state.LastSent = map[string]string{}
	p.state.Quiet = map[string]string{}
	p.state.Reset = map[string]string{}
	p.state.ResetSubs = map[string]string{}
	p.pending = map[string][]Hit{}
	if p.Path == "" {
		return
	}
	raw, err := os.ReadFile(p.Path)
	if err != nil {
		return
	}
	var st pushState
	if json.Unmarshal(raw, &st) == nil {
		p.state.HighWater = st.HighWater
		if st.LastSent != nil {
			p.state.LastSent = st.LastSent
		}
		for src, dst := range map[*map[string]string]*map[string]string{&st.Quiet: &p.state.Quiet, &st.Reset: &p.state.Reset, &st.ResetSubs: &p.state.ResetSubs} {
			if *src != nil {
				*dst = *src
			}
		}
	}
}

func (p *Pusher) save() error {
	if p.Path == "" {
		return nil
	}
	raw, err := json.Marshal(p.state)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p.Path), 0o700); err != nil {
		return err
	}
	tmp := p.Path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.Path)
}

// HighWater is the last event id already matched; 0 when none is stored.
func (p *Pusher) HighWater() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	return p.state.HighWater
}

// SetHighWater stores the last event id already matched.
func (p *Pusher) SetHighWater(id int64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	p.state.HighWater = id
	return p.save()
}

// Step adds hits to the pending ones, sends one note per session whose last
// note is at least MinGap old, and keeps the rest. A failed send keeps the
// session's hits and does not set its last_sent. It returns the notes sent.
func (p *Pusher) Step(ctx context.Context, hits []Hit) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	now := time.Now
	if p.Now != nil {
		now = p.Now
	}
	t := now()
	quietChanged := p.updateQuiet(ctx, t)
	hits = p.dropQuiet(slices.Clone(hits))
	for s, h := range p.pending {
		p.pending[s] = p.dropQuiet(h)
	}
	for _, h := range hits {
		if !slices.ContainsFunc(p.pending[h.SessionID], func(o Hit) bool { return o.Event.ID == h.Event.ID }) {
			p.pending[h.SessionID] = append(p.pending[h.SessionID], h)
		}
	}
	sessions := make([]string, 0, len(p.pending))
	for s := range p.pending {
		sessions = append(sessions, s)
	}
	sort.Strings(sessions)
	var sent int
	var errs []error
	for _, s := range sessions {
		pend := p.pending[s]
		if len(pend) == 0 {
			continue
		}
		if last, err := time.Parse(time.RFC3339, p.state.LastSent[s]); err == nil && t.Sub(last) < p.MinGap {
			continue
		}
		text, shown := render(pend)
		note, err := p.send(ctx, s, text)
		if err != nil {
			errs = append(errs, fmt.Errorf("push to %s: %w", s, err))
			continue
		}
		sent++
		delete(p.pending, s)
		p.state.LastSent[s] = t.UTC().Format(time.RFC3339)
		if err := p.record(ctx, s, note, shown); err != nil {
			errs = append(errs, fmt.Errorf("record push to %s: %w", s, err))
		}
	}
	if sent > 0 || quietChanged {
		if err := p.save(); err != nil {
			errs = append(errs, err)
		}
	}
	return sent, errors.Join(errs...)
}

// send delivers a note through Deliver when set, else Send.
func (p *Pusher) send(ctx context.Context, sessionID, text string) (int64, error) {
	if p.Deliver != nil {
		return p.Deliver(ctx, sessionID, text)
	}
	return 0, p.Send(ctx, sessionID, text)
}

// record runs RecordPush when set, else Record.
func (p *Pusher) record(ctx context.Context, sessionID string, note int64, shown []Hit) error {
	if p.RecordPush != nil {
		return p.RecordPush(ctx, sessionID, pushedOf(note, shown))
	}
	if p.Record == nil {
		return nil
	}
	ids := make([]int64, len(shown))
	for i, h := range shown {
		ids[i] = h.Event.ID
	}
	return p.Record(ctx, sessionID, ids)
}

// Note renders one note from a session's pending hits.
func Note(hits []Hit) string {
	text, _ := render(hits)
	return text
}

// render returns the note text and the hits it shows, newest first.
func render(hits []Hit) (string, []Hit) {
	sorted := slices.Clone(hits)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Event.ID > sorted[j].Event.ID })
	shown := sorted
	if len(shown) > maxLines {
		shown = shown[:maxLines]
	}
	lines := make([]string, len(shown))
	strs := make([]string, len(shown))
	for i, h := range shown {
		lines[i] = cleanTitle(h.Event.Title)
		strs[i] = strconv.FormatInt(h.Event.ID, 10)
	}
	body := strings.Join(lines, "; ")
	if more := len(sorted) - len(shown); more > 0 {
		body += fmt.Sprintf("; and %d more", more)
	}
	return "[aiman] feed: " + body + ". Details: aiman feed show " + strings.Join(strs, ", ") + ".", shown
}

// cleanTitle drops control and format characters, collapses white space and
// cuts to 120 runes.
func cleanTitle(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case unicode.IsSpace(r):
			b.WriteRune(' ')
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), unicode.Is(unicode.Cs, r), unicode.Is(unicode.Co, r):
		default:
			b.WriteRune(r)
		}
	}
	out := strings.Join(strings.Fields(b.String()), " ")
	if r := []rune(out); len(r) > maxLineRune {
		out = string(r[:maxLineRune])
	}
	return out
}
