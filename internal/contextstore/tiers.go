package contextstore

import (
	"context"
	"sort"
	"time"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/domain"
)

// TierConfig holds the tier TTLs, per-bank token caps and promotion rule
// (spec 5.1).
type TierConfig struct {
	HotTTL, WarmTTL, ColdTTL, PromoteWindow        time.Duration
	HotTokens, WarmTokens, MatchNotes, PromoteUses int
}

const day = 24 * time.Hour

// DefaultTierConfig is spec 5.1's defaults.
func DefaultTierConfig() TierConfig {
	return TierConfig{
		HotTTL: 14 * day, WarmTTL: 30 * day, ColdTTL: 90 * day, PromoteWindow: 7 * day,
		HotTokens: 2000, WarmTokens: 3000, MatchNotes: 5, PromoteUses: 3,
	}
}

func (c TierConfig) withDefaults() TierConfig {
	d := DefaultTierConfig()
	durs := []struct{ v, def *time.Duration }{
		{&c.HotTTL, &d.HotTTL}, {&c.WarmTTL, &d.WarmTTL}, {&c.ColdTTL, &d.ColdTTL}, {&c.PromoteWindow, &d.PromoteWindow},
	}
	for _, x := range durs {
		if *x.v <= 0 {
			*x.v = *x.def
		}
	}
	ints := []struct{ v, def *int }{
		{&c.HotTokens, &d.HotTokens}, {&c.WarmTokens, &d.WarmTokens}, {&c.MatchNotes, &d.MatchNotes}, {&c.PromoteUses, &d.PromoteUses},
	}
	for _, x := range ints {
		if *x.v <= 0 {
			*x.v = *x.def
		}
	}
	return c
}

// EstimateTokens is (runes + 3) / 4.
func EstimateTokens(s string) int { return (utf8.RuneCountInString(s) + 3) / 4 }

// HotCost is what a note's injected body costs.
func HotCost(e domain.ContextEntry) int { return EstimateTokens(e.Title + "\n" + e.Body) }

// WarmCost is what a note's index line costs.
func WarmCost(e domain.ContextEntry) int { return EstimateTokens(e.Title) + 12 }

func tierRank(t domain.NoteTier) int {
	switch t {
	case domain.NoteTierHot:
		return 3
	case domain.NoteTierWarm:
		return 2
	case domain.NoteTierCold:
		return 1
	default:
		return 0
	}
}

var tierByRank = []domain.NoteTier{domain.NoteTierArchive, domain.NoteTierCold, domain.NoteTierWarm, domain.NoteTierHot}

func minTier(a, b domain.NoteTier) domain.NoteTier {
	if tierRank(b) < tierRank(a) {
		return b
	}
	return a
}

// TierCap is the highest tier a note of type typ and taint may reach:
// episodes cold, weak taint warm, strong taint cold, else hot.
func TierCap(typ domain.ContextType, taint domain.NoteTaint) domain.NoteTier {
	if IsEpisode(typ) {
		return domain.NoteTierCold
	}
	switch taint {
	case domain.NoteTaintStrong:
		return domain.NoteTierCold
	case domain.NoteTaintWeak:
		return domain.NoteTierWarm
	default:
		return domain.NoteTierHot
	}
}

// StartTier is the tier a put lands in when it asks for none (spec 4): warm
// for agent, operator and device notes, cold for the rest, capped by TierCap.
func StartTier(src domain.NoteSource, typ domain.ContextType, taint domain.NoteTaint) domain.NoteTier {
	start := domain.NoteTierCold
	switch src {
	case domain.NoteSourceAgent, domain.NoteSourceOperator, domain.NoteSourceDevice:
		start = domain.NoteTierWarm
	}
	return minTier(start, TierCap(typ, taint))
}

// floored types stop at warm on TTL and caps (spec 5.6).
func floored(t domain.ContextType) bool {
	return t == domain.ContextTypeUser || t == domain.ContextTypeFeedback
}

// ceilingOf is the highest tier r may move to: the taint and type cap, and
// cold for a stale note.
func ceilingOf(r noteRow) domain.NoteTier {
	c := TierCap(r.Entry.Type, r.Prov.Taint)
	if r.Prov.State == domain.NoteStateStale {
		c = minTier(c, domain.NoteTierCold)
	}
	return c
}

// movable reports whether a note in state st may change tier by use or TTL.
func movable(st domain.NoteState) bool {
	return st == domain.NoteStateActive || st == domain.NoteStateStale
}

func (n *Notes) ttlFor(t domain.NoteTier) time.Duration {
	switch t {
	case domain.NoteTierHot:
		return n.cfg.HotTTL
	case domain.NoteTierWarm:
		return n.cfg.WarmTTL
	case domain.NoteTierCold:
		return n.cfg.ColdTTL
	default:
		return 0
	}
}

// ttlUntil is now plus the tier's TTL; archive has none (zero).
func (n *Notes) ttlUntil(t domain.NoteTier, now time.Time) time.Time {
	d := n.ttlFor(t)
	if d == 0 {
		return time.Time{}
	}
	return now.Add(d)
}

// Pin pins a note hot, or unpins it (spec 5.6).
func (n *Notes) Pin(ctx context.Context, id string, pinned bool) (domain.NoteTier, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	full, err := n.resolve(ctx, n.rd, id)
	if err != nil {
		return "", err
	}
	r, err := n.row(ctx, n.rd, full)
	if err != nil {
		return "", err
	}
	if r.Prov.State == domain.NoteStateForgotten {
		return "", ErrForgotten
	}
	now := n.now()
	if !pinned {
		_, err := n.db.ExecContext(ctx, `UPDATE context_tiers SET pinned = 0, ttl_until = ? WHERE id = ?`,
			unix(now.Add(n.cfg.HotTTL)), full)
		return r.Tier.Tier, err
	}
	if ceilingOf(r) != domain.NoteTierHot || !movable(r.Prov.State) {
		return "", ErrTainted
	}
	hot, err := n.rows(ctx, n.rd, `WHERE t.bank = ? AND t.tier = 'hot' AND ci.id <> ?`, r.Tier.Bank, full)
	if err != nil {
		return "", err
	}
	cost := HotCost(r.Entry)
	for _, h := range hot {
		cost += HotCost(h.Entry)
	}
	if cost > n.cfg.HotTokens {
		return "", ErrHotFull
	}
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	if r.Tier.Tier != domain.NoteTierHot {
		if err := n.move(ctx, tx, full, domain.NoteTierHot, now); err != nil {
			return "", err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE context_tiers SET pinned = 1, ttl_until = ? WHERE id = ?`,
		unix(now.Add(n.cfg.HotTTL)), full); err != nil {
		return "", err
	}
	return domain.NoteTierHot, tx.Commit()
}

// Promote clears a note's taint. Its tier stays; uses move it from there.
func (n *Notes) Promote(ctx context.Context, id string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	full, err := n.resolve(ctx, n.rd, id)
	if err != nil {
		return err
	}
	r, err := n.row(ctx, n.rd, full)
	if err != nil {
		return err
	}
	if r.Prov.State == domain.NoteStateForgotten {
		return ErrForgotten
	}
	_, err = n.db.ExecContext(ctx, `UPDATE context_provenance SET taint = 'clean', taint_reasons = '[]' WHERE id = ?`, full)
	return err
}

// JanitorReport counts what one janitor pass changed.
type JanitorReport struct{ Demoted, Capped, Expired, Pruned int }

// Janitor runs spec 5.5: expiry, TTL demotion, per-bank hot and warm caps,
// then prunes use rows older than the promotion window.
func (n *Notes) Janitor(ctx context.Context) (JanitorReport, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	var rep JanitorReport
	now := n.now()
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return rep, err
	}
	defer func() { _ = tx.Rollback() }()
	all, err := n.rows(ctx, tx, `ORDER BY ci.id`)
	if err != nil {
		return rep, err
	}
	setTier := func(r *noteRow, t domain.NoteTier) error {
		r.Tier.Tier = t
		return n.move(ctx, tx, r.Entry.ID, t, now)
	}
	for i := range all {
		r := &all[i]
		if movable(r.Prov.State) && !r.Entry.ValidUntil.IsZero() && r.Entry.ValidUntil.Before(now) {
			r.Prov.State = domain.NoteStateExpired
			if err := setState(ctx, tx, r.Entry.ID, domain.NoteStateExpired); err != nil {
				return rep, err
			}
			if err := setTier(r, domain.NoteTierArchive); err != nil {
				return rep, err
			}
			rep.Expired++
		}
	}
	for i := range all {
		r := &all[i]
		if !movable(r.Prov.State) || r.Tier.Tier == domain.NoteTierArchive ||
			r.Tier.TTLUntil.IsZero() || !r.Tier.TTLUntil.Before(now) {
			continue
		}
		if r.Tier.Pinned && r.Tier.Tier == domain.NoteTierHot {
			continue
		}
		if floored(r.Entry.Type) && r.Tier.Tier == domain.NoteTierWarm {
			if _, err := tx.ExecContext(ctx, `UPDATE context_tiers SET ttl_until = ? WHERE id = ?`,
				unix(now.Add(n.cfg.WarmTTL)), r.Entry.ID); err != nil {
				return rep, err
			}
			continue
		}
		if err := setTier(r, tierByRank[tierRank(r.Tier.Tier)-1]); err != nil {
			return rep, err
		}
		rep.Demoted++
	}
	window, err := windowUses(ctx, tx, now.Add(-n.cfg.PromoteWindow))
	if err != nil {
		return rep, err
	}
	banks := map[string][]*noteRow{}
	var order []string
	for i := range all {
		r := &all[i]
		if _, ok := banks[r.Tier.Bank]; !ok {
			order = append(order, r.Tier.Bank)
		}
		banks[r.Tier.Bank] = append(banks[r.Tier.Bank], r)
	}
	for _, bank := range order {
		for _, step := range []struct {
			tier, to domain.NoteTier
			limit    int
			cost     func(domain.ContextEntry) int
		}{
			{domain.NoteTierHot, domain.NoteTierWarm, n.cfg.HotTokens, HotCost},
			{domain.NoteTierWarm, domain.NoteTierCold, n.cfg.WarmTokens, WarmCost},
		} {
			sum := 0
			var cands []*noteRow
			for _, r := range banks[bank] {
				if r.Tier.Tier != step.tier {
					continue
				}
				sum += step.cost(r.Entry)
				if r.Tier.Pinned || (step.tier == domain.NoteTierWarm && floored(r.Entry.Type)) {
					continue
				}
				cands = append(cands, r)
			}
			sortLeastUsed(cands, window)
			for len(cands) > 0 && sum > step.limit {
				r := cands[0]
				cands = cands[1:]
				sum -= step.cost(r.Entry)
				if err := setTier(r, step.to); err != nil {
					return rep, err
				}
				rep.Capped++
			}
		}
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM context_uses WHERE at <= ?`, unix(now.Add(-n.cfg.PromoteWindow)))
	if err != nil {
		return rep, err
	}
	pruned, _ := res.RowsAffected()
	rep.Pruned = int(pruned)
	return rep, tx.Commit()
}

// sortLeastUsed orders the least used first: fewest counting uses in the
// window, then the oldest last use, then the oldest note, then the smallest id.
func sortLeastUsed(list []*noteRow, window map[string]int) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if wa, wb := window[a.Entry.ID], window[b.Entry.ID]; wa != wb {
			return wa < wb
		}
		if !a.Tier.LastUsed.Equal(b.Tier.LastUsed) {
			return a.Tier.LastUsed.Before(b.Tier.LastUsed)
		}
		if !a.Prov.Created.Equal(b.Prov.Created) {
			return a.Prov.Created.Before(b.Prov.Created)
		}
		return a.Entry.ID < b.Entry.ID
	})
}

// TierCounts is the number of notes per tier in one bank.
type TierCounts struct {
	Hot     int `json:"hot"`
	Warm    int `json:"warm"`
	Cold    int `json:"cold"`
	Archive int `json:"archive"`
}

// NoteStats counts notes per bank and tier, plus stale and tainted notes.
// Forgotten notes are left out.
type NoteStats struct {
	Banks   map[string]TierCounts
	Stale   int
	Tainted int
}

// TierStats counts the notes that are not forgotten.
func (n *Notes) TierStats(ctx context.Context) (NoteStats, error) {
	out := NoteStats{Banks: map[string]TierCounts{}}
	rs, err := n.rd.QueryContext(ctx, `SELECT t.bank, t.tier, p.state, p.taint FROM context_tiers t
		JOIN context_provenance p ON p.id = t.id WHERE p.state <> 'forgotten'`)
	if err != nil {
		return out, err
	}
	defer func() { _ = rs.Close() }()
	for rs.Next() {
		var bank, tier, state, taint string
		if err := rs.Scan(&bank, &tier, &state, &taint); err != nil {
			return out, err
		}
		c := out.Banks[bank]
		switch domain.NoteTier(tier) {
		case domain.NoteTierHot:
			c.Hot++
		case domain.NoteTierWarm:
			c.Warm++
		case domain.NoteTierCold:
			c.Cold++
		default:
			c.Archive++
		}
		out.Banks[bank] = c
		if domain.NoteState(state) == domain.NoteStateStale {
			out.Stale++
		}
		if domain.NoteTaint(taint) != domain.NoteTaintClean {
			out.Tainted++
		}
	}
	return out, rs.Err()
}
