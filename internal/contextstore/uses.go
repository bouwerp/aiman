package contextstore

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

// UseKind is why a read counted as a use (spec 5.3).
type UseKind string

const (
	UseGet        UseKind = "get"
	UseFindOpen   UseKind = "find_open"
	UseMatch      UseKind = "match"
	UseVote       UseKind = "vote"
	UseDedup      UseKind = "dedup"
	UseDeviceVote UseKind = "device_vote"
)

// counts reports whether a use of kind k counts toward promotion.
func (k UseKind) counts() bool { return k != UseDeviceVote }

func (k UseKind) valid() bool {
	switch k {
	case UseGet, UseFindOpen, UseMatch, UseVote, UseDedup, UseDeviceVote:
		return true
	}
	return false
}

// NoteUse is one row of a note's use log.
type NoteUse struct {
	At   time.Time
	Kind UseKind
}

// Use records one use: the TTL restarts, the count grows, and a note with
// promote_uses counting uses since max(now - window, its last move) moves up
// one tier when its cap allows.
func (n *Notes) Use(ctx context.Context, id string, kind UseKind) (domain.NoteTier, error) {
	if !kind.valid() {
		return "", fmt.Errorf("%w: use kind %q", ErrInvalidNote, kind)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	full, err := n.resolve(ctx, n.rd, id)
	if err != nil {
		return "", err
	}
	return n.useOne(ctx, full, kind, n.now())
}

// useOne is Use on a full id with the lock held.
func (n *Notes) useOne(ctx context.Context, id string, kind UseKind, now time.Time) (domain.NoteTier, error) {
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()
	tier, err := n.useTx(ctx, tx, id, kind, now)
	if err != nil {
		return "", err
	}
	return tier, tx.Commit()
}

func (n *Notes) useTx(ctx context.Context, tx *sql.Tx, id string, kind UseKind, now time.Time) (domain.NoteTier, error) {
	r, err := n.row(ctx, tx, id)
	if err != nil {
		return "", err
	}
	if r.Prov.State == domain.NoteStateForgotten {
		return "", ErrForgotten
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO context_uses(id, at, kind) VALUES(?,?,?)`, id, unix(now), string(kind)); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE context_tiers SET ttl_until = ?, uses = uses + 1, last_used_at = ? WHERE id = ?`,
		unix(n.ttlUntil(r.Tier.Tier, now)), unix(now), id); err != nil {
		return "", err
	}
	tier := r.Tier.Tier
	if !kind.counts() || !movable(r.Prov.State) || tier == domain.NoteTierHot {
		return tier, nil
	}
	up := tierByRank[tierRank(tier)+1]
	if tierRank(up) > tierRank(ceilingOf(r)) {
		return tier, nil
	}
	// The window starts after the use that caused the last move: two uses can
	// share a second, so the move is marked by use sequence, not by time.
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM context_uses
		WHERE id = ? AND kind <> ? AND at > ? AND seq > ?`,
		id, string(UseDeviceVote), unix(now.Add(-n.cfg.PromoteWindow)), r.movedSeq).Scan(&count); err != nil {
		return "", err
	}
	if count < n.cfg.PromoteUses {
		return tier, nil
	}
	if err := n.move(ctx, tx, id, up, now); err != nil {
		return "", err
	}
	return up, nil
}

// Uses is a note's use log, oldest first.
func (n *Notes) Uses(ctx context.Context, id string) ([]NoteUse, error) {
	full, err := n.resolve(ctx, n.rd, id)
	if err != nil {
		return nil, err
	}
	rs, err := n.rd.QueryContext(ctx, `SELECT at, kind FROM context_uses WHERE id = ? ORDER BY seq`, full)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rs.Close() }()
	var out []NoteUse
	for rs.Next() {
		var at int64
		var kind string
		if err := rs.Scan(&at, &kind); err != nil {
			return nil, err
		}
		out = append(out, NoteUse{At: fromUnix(at), Kind: UseKind(kind)})
	}
	return out, rs.Err()
}

// Vote up is a use (a device's does not count toward promotion). Vote down
// ends the TTL now, so the next janitor pass demotes the note; it is no use.
func (n *Notes) Vote(ctx context.Context, id string, up, device bool) (domain.NoteTier, error) {
	if up {
		kind := UseVote
		if device {
			kind = UseDeviceVote
		}
		return n.Use(ctx, id, kind)
	}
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
	_, err = n.db.ExecContext(ctx, `UPDATE context_tiers SET ttl_until = ? WHERE id = ?`, unix(n.now()), full)
	return r.Tier.Tier, err
}

// windowUses counts each note's counting uses after since.
func windowUses(ctx context.Context, q querier, since time.Time) (map[string]int, error) {
	rs, err := q.QueryContext(ctx, `SELECT id, count(*) FROM context_uses WHERE at > ? AND kind <> ? GROUP BY id`,
		unix(since), string(UseDeviceVote))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rs.Close() }()
	out := map[string]int{}
	for rs.Next() {
		var id string
		var c int
		if err := rs.Scan(&id, &c); err != nil {
			return nil, err
		}
		out[id] = c
	}
	return out, rs.Err()
}
