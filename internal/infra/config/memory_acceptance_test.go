package config

// Acceptance tests for the shared-memory design (piece M1). Do not edit.
//
// Contract: docs/specs/shared-memory.md section 3.8 (default on since A1,
// section 14).

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestMemoryConfigDefaults(t *testing.T) {
	var m MemoryConfig
	if !m.EnabledOrDefault() {
		t.Error("memory is off by default; unset must be on")
	}
	if got := m.LLMProviderOrDefault(); got != "anthropic" {
		t.Errorf("LLMProviderOrDefault = %q", got)
	}
	if got := m.LLMModelOrDefault(); got != "claude-haiku-5-5" {
		t.Errorf("LLMModelOrDefault = %q", got)
	}
	if got := m.RetainEveryOrDefault(); got != 10*time.Minute {
		t.Errorf("RetainEveryOrDefault = %v, want 10m", got)
	}
	if got := m.DailyRetainTokensOrDefault(); got != 2_000_000 {
		t.Errorf("DailyRetainTokensOrDefault = %d, want 2000000", got)
	}
	if got := m.RecallBudgetOrDefault(); got != 1500 {
		t.Errorf("RecallBudgetOrDefault = %d, want 1500", got)
	}
	if got := m.PortOrDefault(); got != 18888 {
		t.Errorf("PortOrDefault = %d, want 18888", got)
	}
	if DefaultMemoryRetainEvery != 10*time.Minute || DefaultMemoryRecallBudget != 1500 || DefaultMemoryPort != 18888 {
		t.Error("default constants differ from the spec")
	}
}

func TestMemoryConfigValues(t *testing.T) {
	src := `memory:
  enabled: true
  llm:
    provider: none
    model: claude-sonnet-5-5
  retain_every: 30m
  daily_retain_tokens: 0
  recall_budget: 900
  port: 19999
`
	var cfg Config
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		t.Fatal(err)
	}
	m := cfg.Memory
	if !m.EnabledOrDefault() || m.LLMProviderOrDefault() != "none" || m.LLMModelOrDefault() != "claude-sonnet-5-5" {
		t.Errorf("parsed %+v", m)
	}
	if m.RetainEveryOrDefault() != 30*time.Minute || m.DailyRetainTokensOrDefault() != 0 ||
		m.RecallBudgetOrDefault() != 900 || m.PortOrDefault() != 19999 {
		t.Errorf("values %v %d %d %d", m.RetainEveryOrDefault(), m.DailyRetainTokensOrDefault(), m.RecallBudgetOrDefault(), m.PortOrDefault())
	}
}

func TestMemoryConfigBadValuesKeepDefaults(t *testing.T) {
	neg, zero, huge, low := -5, 0, 100000, 80
	m := MemoryConfig{RetainEvery: "soon", DailyRetainTokens: &neg, RecallBudget: &zero, Port: &low}
	if m.RetainEveryOrDefault() != 10*time.Minute {
		t.Errorf("unparseable retain_every: %v", m.RetainEveryOrDefault())
	}
	if (MemoryConfig{RetainEvery: "10s"}).RetainEveryOrDefault() != 10*time.Minute {
		t.Error("retain_every below 1m is not refused")
	}
	if m.DailyRetainTokensOrDefault() != 2_000_000 {
		t.Errorf("negative daily_retain_tokens: %d", m.DailyRetainTokensOrDefault())
	}
	if m.RecallBudgetOrDefault() != 1500 {
		t.Errorf("zero recall_budget: %d", m.RecallBudgetOrDefault())
	}
	if (MemoryConfig{RecallBudget: &huge}).RecallBudgetOrDefault() != 8000 {
		t.Error("recall_budget above 8000 is not capped")
	}
	if m.PortOrDefault() != 18888 {
		t.Errorf("port 80: %d", m.PortOrDefault())
	}
}

func TestMemoryConfigPushedToServe(t *testing.T) {
	on := true
	cfg := &Config{Memory: MemoryConfig{Enabled: &on, RetainEvery: "20m"}}
	out, err := cfg.MarshalServeConfig("h")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "memory:") || !strings.Contains(s, "enabled: true") || !strings.Contains(s, "retain_every: 20m") {
		t.Fatalf("serve config lacks memory:\n%s", s)
	}
}
