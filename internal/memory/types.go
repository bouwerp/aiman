// Package memory is the shared-memory broker in serve (docs/specs/shared-memory.md
// sections 4 and 5). It is serve's only Hindsight client: it decides every
// bank, tag and filter from the caller, normalises and redacts what it
// retains, queues retains durably in sqlite and holds them while the engine,
// the LLM key or the daily token cap says so.
package memory

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/transcript"
)

// Caller is who asks. The server builds it: the operator, or the caller's
// stored row plus, for a hidden helper, its parent's row.
type Caller struct {
	Operator bool
	Session  domain.Session
	Parent   *domain.Session
}

// Config is the broker's part of the memory config block.
type Config struct {
	RetainEvery       time.Duration // 0 is 10m
	DailyRetainTokens int           // 0 is no cap
	RecallBudget      int           // 0 is 1500
}

// Defaults of Config's zero fields.
const (
	DefaultRetainEvery  = 10 * time.Minute
	DefaultRecallBudget = 1500
)

// Cursor is where a session's transcript was last read to.
type Cursor struct {
	Path   string
	Offset int64
}

// TurnReader reads a session's transcript items after a cursor and answers
// the cursor after them.
type TurnReader interface {
	Turns(ctx context.Context, s domain.Session, after Cursor) ([]transcript.Item, Cursor, error)
}

// ErrNoReader is a TurnReader's answer for an agent with no transcript reader.
var ErrNoReader = errors.New("memory: no transcript reader for this agent")

// Options builds a Broker.
type Options struct {
	// Engine is the memory engine; it wins over Client when both are set.
	Engine Engine
	Client *Client // the Hindsight engine, used when Engine is nil
	DB     *sql.DB // creates memory_retain_queue, memory_cursors, memory_banks
	Dir    string  // queue text in Dir/queue
	Config Config
	Now    func() time.Time // nil is time.Now
	LLM    func() string    // "ok", "missing_key" or "none"; nil is "ok"
	Turns  TurnReader       // nil: every session is no_reader
	// ImageDigest answers the digest of the engine image that runs, for
	// memory.status. nil leaves the digest empty.
	ImageDigest func(ctx context.Context) string
	// WantDigest is the digest the release pins; ImageDigest must match it.
	WantDigest string
}

// LedgerFunc records one ledger row: on the caller's session id, or
// domain.MemoryLedger for the operator.
type LedgerFunc func(ctx context.Context, ledger string, kind domain.EventKind, payload any)

// RecallRequest is memory.recall's parameters.
type RecallRequest struct {
	Query        string
	BudgetTokens int
	Types        []string
	Repo         string
}

// RecallResult is memory.recall's answer.
type RecallResult struct {
	Banks     []string
	Items     []RecallItem
	Text      string
	Truncated bool
}

// RecallItem is one recalled memory or page.
type RecallItem struct {
	ID, Bank, Type, Text string
	Score                float64
	At                   time.Time
}

// RetainRequest is memory.retain's parameters, plus what serve sets for its
// own retains: Group tags an operator's retain (a session's group comes from
// its scope), and Kind is note (empty), import or handover. The memory.retain
// handler never decodes Group or Kind.
type RetainRequest struct {
	Text, Type, Repo string
	Host             bool
	Group, Kind      string
}

// RetainResult is memory.retain's and memory.retain_turns' answer.
type RetainResult struct {
	Queued  bool
	Op      int64
	Ops     []int64
	Banks   []string
	Skipped string
}

// ReflectResult is memory.reflect's answer.
type ReflectResult struct {
	Answer string
	Cited  []string
}

// PagesResult is memory.pages' answer: a list, or one page.
type PagesResult struct {
	Pages []Page
	Page  *Page
}

// Page is one Hindsight page. Text is empty in a list.
type Page struct {
	ID, Bank, Name, Text string
	UpdatedAt            time.Time
}

// QueueRow is one row of the retain queue, without its text.
type QueueRow struct {
	ID                                     int64
	Bank, Document, Kind, SessionID, State string
	Attempts                               int
	Error                                  string
}

// Delta is a normalised transcript delta.
type Delta struct {
	Text  string
	Paths []string
	Cut   bool
}

// Status is memory.status' answer.
type Status struct {
	Enabled         bool
	Engine          EngineStatus
	LLM             string
	Queue           QueueCounts
	Today           Today
	Banks           []BankStatus
	RecallFailed24h int
}

// EngineStatus is the engine's health, API version and image digest.
type EngineStatus struct {
	Healthy              bool
	Version, ImageDigest string
	DigestOK             bool
}

// QueueCounts counts the retain queue's live rows by state.
type QueueCounts struct {
	Queued, Held, Sent, Failed int
}

// Today is the LLM tokens the engine spent since local midnight and the cap.
type Today struct {
	Tokens, Cap int
}

// BankStatus is one bank's counts.
type BankStatus struct {
	ID               string
	Documents, Facts int
}

// Errors the server maps to codes (errors.Is).
var (
	ErrOff           = errors.New("memory is off")                           // unavailable, data.reason "off"
	ErrDown          = errors.New("memory engine is not healthy")            // unavailable, data.reason "down"
	ErrNeedsOperator = errors.New("only the operator may do this")           // needs_operator
	ErrScope         = errors.New("out of this session's scope")             // session_scope
	ErrInvalid       = errors.New("invalid memory request")                  // invalid_params
	ErrBudget        = errors.New("the daily memory token budget is spent")  // memory_budget
	ErrNotFound      = errors.New("not found")                               // not_found
	ErrUnsupported   = errors.New("the memory engine does not support this") // unavailable, data.reason "unsupported"
)
