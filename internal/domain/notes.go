package domain

import "time"

// MaxNotePaths and MaxNoteSymbols bound the anchors one note may carry.
const MaxNotePaths, MaxNoteSymbols = 8, 8

// NoteTier is how a note is served: hot bodies are injected at start, warm
// notes get one index line, cold notes are searched, archive only by request.
type NoteTier string

const (
	NoteTierHot     NoteTier = "hot"
	NoteTierWarm    NoteTier = "warm"
	NoteTierCold    NoteTier = "cold"
	NoteTierArchive NoteTier = "archive"
)

// NoteTaint grades what untrusted input the writing session had seen.
type NoteTaint string

const (
	NoteTaintClean  NoteTaint = "clean"
	NoteTaintWeak   NoteTaint = "weak"
	NoteTaintStrong NoteTaint = "strong"
)

func taintRank(t NoteTaint) int {
	switch t {
	case NoteTaintStrong:
		return 2
	case NoteTaintWeak:
		return 1
	default:
		return 0
	}
}

// MaxTaint is the higher grade of a and b. An empty grade reads as clean.
func MaxTaint(a, b NoteTaint) NoteTaint {
	if taintRank(b) > taintRank(a) {
		a = b
	}
	if a == "" {
		return NoteTaintClean
	}
	return a
}

// NoteState is a note's lifecycle state.
type NoteState string

const (
	NoteStateActive     NoteState = "active"
	NoteStateStale      NoteState = "stale"
	NoteStateSuperseded NoteState = "superseded"
	NoteStateExpired    NoteState = "expired"
	NoteStateForgotten  NoteState = "forgotten"
)

// NoteSource is who wrote a note, as serve saw it.
type NoteSource string

const (
	NoteSourceAgent    NoteSource = "agent"
	NoteSourceHandover NoteSource = "handover"
	NoteSourceNative   NoteSource = "native"
	NoteSourceOperator NoteSource = "operator"
	NoteSourceDevice   NoteSource = "device"
	NoteSourceUnknown  NoteSource = "unknown"
)

// NoteProvenance is serve's record of where a note came from. It lives in
// sqlite; copies in a note file's frontmatter are never trusted.
type NoteProvenance struct {
	ID           string     `json:"-"`
	Hash         string     `json:"hash"`
	Session      string     `json:"session"`
	Vendor       string     `json:"vendor"`
	Model        string     `json:"model"`
	Repo         string     `json:"repo"`
	SHA          string     `json:"sha"`
	Group        string     `json:"group"`
	Source       NoteSource `json:"source"`
	Taint        NoteTaint  `json:"taint"`
	TaintReasons []string   `json:"taint_reasons"`
	State        NoteState  `json:"state"`
	Created      time.Time  `json:"created"`
}

// NoteTierState is a note's tier row.
type NoteTierState struct {
	ID       string    `json:"-"`
	Bank     string    `json:"bank"`
	Tier     NoteTier  `json:"tier"`
	TTLUntil time.Time `json:"ttl_until"`
	Uses     int       `json:"uses"`
	LastUsed time.Time `json:"last_used"`
	Pinned   bool      `json:"pinned"`
	MovedAt  time.Time `json:"moved_at"`
}

const (
	// EventContextDelivered: a session read a note whose taint is not clean.
	// Payload {id, taint}. The reader's taint is strong from then on.
	EventContextDelivered EventKind = "context.delivered"
	// EventContextForgotten: the operator forgot notes. Payload {ids, session?}.
	EventContextForgotten EventKind = "context.forgotten"
)

// NotesLedger is the ledger id of note rows that belong to no session.
const NotesLedger = "notes"
