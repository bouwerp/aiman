package memory

import (
	"context"
	"time"
)

// Engine is the memory engine under the broker: every call the broker makes.
// Any engine answers an unknown bank, memory or page with an error that
// satisfies errors.Is(err, ErrNotFound).
type Engine interface {
	Capabilities() Caps
	Health(ctx context.Context) error
	Version(ctx context.Context) (string, error)
	Banks(ctx context.Context) ([]string, error)
	CreateBank(ctx context.Context, bank string) error
	Retain(ctx context.Context, bank, op string, item RetainItem) error
	// Operation answers "not_found", nil for an unknown op.
	Operation(ctx context.Context, bank, op string) (string, error)
	Recall(ctx context.Context, bank string, q RecallQuery) ([]Hit, error)
	Reflect(ctx context.Context, bank, query string, tags []string) (ReflectResult, error)
	PageTree(ctx context.Context, bank string) ([]Page, error)
	ReadPage(ctx context.Context, bank, id string) (Page, error)
	Forget(ctx context.Context, bank, id string) error
	BankStats(ctx context.Context, bank string) (BankStatus, error)
	LLMTokensSince(ctx context.Context, bank string, since time.Time) (int, error)
}

// Caps says which optional parts an engine has.
type Caps struct {
	Reflect  bool // Reflect answers
	Overview bool // CreateBank makes a repo bank's overview page; recall type "page" reads it
	Pages    bool // PageTree and ReadPage answer (memory.pages)
	Spend    bool // LLMTokensSince counts real LLM tokens
}

// RetainItem is one retain item. Queue rows store it as JSON, so its tags
// are fixed.
type RetainItem struct {
	Content           string            `json:"content"`
	DocumentID        string            `json:"document_id,omitempty"`
	UpdateMode        string            `json:"update_mode,omitempty"` // "", "replace" or "append"
	Strategy          string            `json:"strategy,omitempty"`
	Tags              []string          `json:"tags,omitempty"`
	Entities          []Entity          `json:"entities,omitempty"`
	ObservationScopes [][]string        `json:"observation_scopes,omitempty"`
	Metadata          map[string]string `json:"metadata,omitempty"`
}

// Entity is a named entity on a retain item.
type Entity struct {
	Text string `json:"text"`
}

// RecallQuery is one bank's recall.
type RecallQuery struct {
	Query     string
	Types     []string // world, experience, observation; empty is all
	MaxTokens int      // 0 is no cut
	Tags      []string
	TagsMatch string // any, all, any_strict, all_strict, exact; "" is any
}

// Hit is one recalled memory. Score is the engine's final score.
type Hit struct {
	ID, Text, Type string
	Tags           []string
	MentionedAt    time.Time
	Score          float64
}

var _ Engine = (*Client)(nil)
