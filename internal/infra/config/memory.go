package config

import (
	"slices"
	"time"
)

// Memory defaults (docs/specs/shared-memory.md section 3.8).
const (
	DefaultMemoryRetainEvery       = 10 * time.Minute
	DefaultMemoryDailyRetainTokens = 2_000_000
	DefaultMemoryRecallBudget      = 1500
	DefaultMemoryLLMProvider       = "anthropic"
	DefaultMemoryLLMModel          = "claude-haiku-5-5"
	DefaultMemoryPort              = 18888

	memoryMinRetainEvery  = time.Minute
	memoryMaxRecallBudget = 8000
)

// MemoryConfig configures the shared memory engine (Hindsight) and serve's
// broker. It is on unless enabled is false.
type MemoryConfig struct {
	Enabled           *bool           `yaml:"enabled,omitempty"`
	LLM               MemoryLLMConfig `yaml:"llm,omitempty"`
	RetainEvery       string          `yaml:"retain_every,omitempty"`
	DailyRetainTokens *int            `yaml:"daily_retain_tokens,omitempty"`
	RecallBudget      *int            `yaml:"recall_budget,omitempty"`
	Port              *int            `yaml:"port,omitempty"`
}

// MemoryLLMConfig names the engine's LLM provider and model.
type MemoryLLMConfig struct {
	Provider string `yaml:"provider,omitempty"`
	Model    string `yaml:"model,omitempty"`
}

// EnabledOrDefault is true unless enabled is explicitly false.
func (m MemoryConfig) EnabledOrDefault() bool { return m.Enabled == nil || *m.Enabled }

// LLMProviderOrDefault is anthropic when unset. Serve resolves the
// provider from LLMProviderSetting; this stays for the auto pick's first choice.
func (m MemoryConfig) LLMProviderOrDefault() string {
	if m.LLM.Provider == "" {
		return DefaultMemoryLLMProvider
	}
	return m.LLM.Provider
}

// LLMModelOrDefault is claude-haiku-5-5 when unset.
func (m MemoryConfig) LLMModelOrDefault() string {
	if m.LLM.Model == "" {
		return DefaultMemoryLLMModel
	}
	return m.LLM.Model
}

// RetainEveryOrDefault parses retain_every as a Go duration; an unparseable
// value or one below a minute keeps the default.
func (m MemoryConfig) RetainEveryOrDefault() time.Duration {
	d, err := time.ParseDuration(m.RetainEvery)
	if err != nil || d < memoryMinRetainEvery {
		return DefaultMemoryRetainEvery
	}
	return d
}

// DailyRetainTokensOrDefault: nil or negative is the default, 0 is no cap.
func (m MemoryConfig) DailyRetainTokensOrDefault() int {
	if m.DailyRetainTokens == nil || *m.DailyRetainTokens < 0 {
		return DefaultMemoryDailyRetainTokens
	}
	return *m.DailyRetainTokens
}

// RecallBudgetOrDefault: nil, 0 or negative is the default; the cap is 8000.
func (m MemoryConfig) RecallBudgetOrDefault() int {
	if m.RecallBudget == nil || *m.RecallBudget <= 0 {
		return DefaultMemoryRecallBudget
	}
	return min(*m.RecallBudget, memoryMaxRecallBudget)
}

// PortOrDefault: nil or a port outside 1024..65535 is the default.
func (m MemoryConfig) PortOrDefault() int {
	if m.Port == nil || *m.Port < 1024 || *m.Port > 65535 {
		return DefaultMemoryPort
	}
	return *m.Port
}

// MemoryLLMAuto picks the provider from the logins on the host.
const MemoryLLMAuto = "auto"

// memoryLLMProviders are the memory.llm.provider values serve honours.
var memoryLLMProviders = []string{"anthropic", "claude-code", "openai-codex", "xai-oauth", "none", MemoryLLMAuto}

// LLMProviderSetting is memory.llm.provider as written, auto when unset.
func (m MemoryConfig) LLMProviderSetting() string {
	if m.LLM.Provider == "" {
		return MemoryLLMAuto
	}
	return m.LLM.Provider
}

// MemoryWarnings lists memory settings Load accepts but does not honour.
func (m MemoryConfig) MemoryWarnings() []string {
	p := m.LLMProviderSetting()
	if slices.Contains(memoryLLMProviders, p) {
		return nil
	}
	return []string{"memory.llm.provider " + p + " is not supported; the engine runs with provider none (use auto, anthropic, claude-code, openai-codex, xai-oauth or none)"}
}
