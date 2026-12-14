package config

import (
	"strings"
	"time"
)

// MemoryConfig configures shared notes. Enabled is notes injection at
// session start; it is on unless enabled is false.
//
// LLM, RetainEvery, DailyRetainTokens, RecallBudget and Port belonged to the
// retired memory engine: Load still accepts them and MemoryWarnings names
// them once.
type MemoryConfig struct {
	Enabled           *bool           `yaml:"enabled,omitempty"`
	LLM               MemoryLLMConfig `yaml:"llm,omitempty"`
	RetainEvery       string          `yaml:"retain_every,omitempty"`
	DailyRetainTokens *int            `yaml:"daily_retain_tokens,omitempty"`
	RecallBudget      *int            `yaml:"recall_budget,omitempty"`
	Port              *int            `yaml:"port,omitempty"`

	// Note tiers (docs/specs/memory-notes.md section 5.1). Durations are
	// "<n>d" or a Go duration.
	HotTTL        string `yaml:"hot_ttl,omitempty"`
	WarmTTL       string `yaml:"warm_ttl,omitempty"`
	ColdTTL       string `yaml:"cold_ttl,omitempty"`
	PromoteWindow string `yaml:"promote_window,omitempty"`
	HotTokens     *int   `yaml:"hot_tokens,omitempty"`
	WarmTokens    *int   `yaml:"warm_tokens,omitempty"`
	MatchNotes    *int   `yaml:"match_notes,omitempty"`
	PromoteUses   *int   `yaml:"promote_uses,omitempty"`
}

// MemoryLLMConfig is the retired engine's memory.llm block, accepted only.
type MemoryLLMConfig struct {
	Provider string `yaml:"provider,omitempty"`
	Model    string `yaml:"model,omitempty"`
}

// EnabledOrDefault is true unless enabled is explicitly false.
func (m MemoryConfig) EnabledOrDefault() bool { return m.Enabled == nil || *m.Enabled }

// MemoryWarnings gives one warning naming the retired engine's keys that are
// set; nil when none is.
func (m MemoryConfig) MemoryWarnings() []string {
	var keys []string
	if m.LLM.Provider != "" {
		keys = append(keys, "memory.llm.provider")
	}
	if m.LLM.Model != "" {
		keys = append(keys, "memory.llm.model")
	}
	if m.RetainEvery != "" {
		keys = append(keys, "memory.retain_every")
	}
	if m.DailyRetainTokens != nil {
		keys = append(keys, "memory.daily_retain_tokens")
	}
	if m.RecallBudget != nil {
		keys = append(keys, "memory.recall_budget")
	}
	if m.Port != nil {
		keys = append(keys, "memory.port")
	}
	if len(keys) == 0 {
		return nil
	}
	return []string{strings.Join(keys, ", ") + " no longer apply: the memory engine is retired and notes need no LLM; remove them"}
}

// NoteTierSettings are the note tier limits with defaults applied.
type NoteTierSettings struct {
	HotTTL, WarmTTL, ColdTTL, PromoteWindow        time.Duration
	HotTokens, WarmTokens, MatchNotes, PromoteUses int
}

// Note tier defaults (docs/specs/memory-notes.md section 5.1).
const (
	DefaultNoteHotTTL        = 14 * 24 * time.Hour
	DefaultNoteWarmTTL       = 30 * 24 * time.Hour
	DefaultNoteColdTTL       = 90 * 24 * time.Hour
	DefaultNotePromoteWindow = 7 * 24 * time.Hour
	DefaultNoteHotTokens     = 2000
	DefaultNoteWarmTokens    = 3000
	DefaultNoteMatchNotes    = 5
	DefaultNotePromoteUses   = 3
)

// NoteTiers reads the note tier keys. A duration that does not parse or is
// at or below 0, and an int at or below 0, keep their default.
func (m MemoryConfig) NoteTiers() NoteTierSettings {
	return NoteTierSettings{
		HotTTL:        positiveDuration(m.HotTTL, DefaultNoteHotTTL),
		WarmTTL:       positiveDuration(m.WarmTTL, DefaultNoteWarmTTL),
		ColdTTL:       positiveDuration(m.ColdTTL, DefaultNoteColdTTL),
		PromoteWindow: positiveDuration(m.PromoteWindow, DefaultNotePromoteWindow),
		HotTokens:     positiveInt(m.HotTokens, DefaultNoteHotTokens),
		WarmTokens:    positiveInt(m.WarmTokens, DefaultNoteWarmTokens),
		MatchNotes:    positiveInt(m.MatchNotes, DefaultNoteMatchNotes),
		PromoteUses:   positiveInt(m.PromoteUses, DefaultNotePromoteUses),
	}
}

func positiveDuration(v string, def time.Duration) time.Duration {
	d, ok := parseFeedDuration(v)
	if !ok || d <= 0 {
		return def
	}
	return d
}

func positiveInt(v *int, def int) int {
	if v == nil || *v <= 0 {
		return def
	}
	return *v
}
