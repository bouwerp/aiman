package feedpush

import (
	"context"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	// QuietMinRated is the rated pushes of one (subscription, rule) with no
	// opened one that quiet the rule.
	QuietMinRated = 10
	// QuietWindow is how far back rated pushes count and how long a rule
	// stays quiet.
	QuietWindow = 14 * 24 * time.Hour
)

// RuleOutcome is one decided push for one (subscription, rule).
type RuleOutcome struct {
	Sub, Rule string
	At        time.Time // pushed at
	Outcome   string
}

func quietKey(sub, rule string) string { return sub + "|" + rule }

func rated(outcome string) bool {
	return outcome == OutcomeOpened || outcome == OutcomeReferenced || outcome == OutcomeIgnored
}

// Quiet lists "sub|rule" keys quiet now, sorted.
func (p *Pusher) Quiet() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	now := p.clock()
	p.expireQuiet(now)
	out := make([]string, 0, len(p.state.Quiet))
	for k := range p.state.Quiet {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Unquiet ends every quiet rule of sub and resets its count.
func (p *Pusher) Unquiet(sub string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.load()
	now := p.clock().UTC().Format(time.RFC3339Nano)
	prefix := sub + "|"
	for k := range p.state.Quiet {
		if strings.HasPrefix(k, prefix) {
			delete(p.state.Quiet, k)
			p.state.Reset[k] = now
		}
	}
	p.state.ResetSubs[sub] = now
	return p.save()
}

func (p *Pusher) clock() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

func parseT(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

// expireQuiet ends rules quiet for QuietWindow; the end becomes the reset
// time. It reports whether state changed.
func (p *Pusher) expireQuiet(now time.Time) bool {
	changed := false
	for k, v := range p.state.Quiet {
		end := parseT(v).Add(QuietWindow)
		if !now.Before(end) {
			delete(p.state.Quiet, k)
			p.state.Reset[k] = end.UTC().Format(time.RFC3339Nano)
			changed = true
		}
	}
	return changed
}

// resetAt is the latest of a rule's and its subscription's reset time.
func (p *Pusher) resetAt(sub, rule string) time.Time {
	a, b := parseT(p.state.Reset[quietKey(sub, rule)]), parseT(p.state.ResetSubs[sub])
	if b.After(a) {
		return b
	}
	return a
}

// updateQuiet reads decided pushes and quiets rules that qualify. It returns
// whether state changed.
func (p *Pusher) updateQuiet(ctx context.Context, now time.Time) bool {
	changed := p.expireQuiet(now)
	if p.Outcomes == nil {
		return changed
	}
	outs, err := p.Outcomes(ctx, now.Add(-QuietWindow))
	if err != nil {
		return changed
	}
	type tally struct{ rated, opened int }
	counts := map[string]*tally{}
	for _, o := range outs {
		if !rated(o.Outcome) || !o.At.After(p.resetAt(o.Sub, o.Rule)) {
			continue
		}
		k := quietKey(o.Sub, o.Rule)
		if counts[k] == nil {
			counts[k] = &tally{}
		}
		counts[k].rated++
		if o.Outcome == OutcomeOpened {
			counts[k].opened++
		}
	}
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		c := counts[k]
		if _, q := p.state.Quiet[k]; q || c.rated < QuietMinRated || c.opened > 0 {
			continue
		}
		p.state.Quiet[k] = now.UTC().Format(time.RFC3339Nano)
		changed = true
		if p.OnQuiet != nil {
			sub, rule, _ := strings.Cut(k, "|")
			p.OnQuiet(ctx, sub, rule, c.rated)
		}
	}
	return changed
}

// dropQuiet removes hits of quiet rules from hs.
func (p *Pusher) dropQuiet(hs []Hit) []Hit {
	if len(p.state.Quiet) == 0 {
		return hs
	}
	return slices.DeleteFunc(hs, func(h Hit) bool {
		_, q := p.state.Quiet[quietKey(h.Event.Sub, h.Rule)]
		return q
	})
}
