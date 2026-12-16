package domain

import "time"

// SteerKindFeed marks a feed push note: typed alone at a prompt, never leased
// by a hook claim and never joined with other text.
const SteerKindFeed = "feed"

// SteerRecord is a queued steering note for a session: a change to the
// agent's to-do list or a free-text prompt, kept until it is delivered.
type SteerRecord struct {
	ID        int64
	SessionID string
	Author    TodoAuthor
	// From is the sending session of a peer note; empty for user and aiman
	// notes.
	From        string `json:"from,omitempty"`
	Text        string
	CreatedAt   time.Time
	DeliveredAt time.Time
	// Quiet marks a to-do note that need not wake an idle agent.
	Quiet bool
	// Kind is SteerKindFeed for a feed push note, empty for every other note.
	Kind string `json:"kind,omitempty"`
}
