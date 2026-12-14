// Acceptance tests for memory-notes piece P2. Do not edit.
//
// Contract: docs/specs/memory-notes.md sections 5.1 and 22.4.
//
// Run: go test ./internal/infra/config -run TestMemoryConfig

package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const mnDay = 24 * time.Hour

func TestMemoryConfigNoteTierDefaults(t *testing.T) {
	got := MemoryConfig{}.NoteTiers()
	want := NoteTierSettings{
		HotTTL: 14 * mnDay, WarmTTL: 30 * mnDay, ColdTTL: 90 * mnDay, PromoteWindow: 7 * mnDay,
		HotTokens: 2000, WarmTokens: 3000, MatchNotes: 5, PromoteUses: 3,
	}
	if got != want {
		t.Errorf("NoteTiers() = %+v, want %+v", got, want)
	}
}

func TestMemoryConfigNoteTierValues(t *testing.T) {
	src := `memory:
  hot_ttl: 7d
  warm_ttl: 720h
  cold_ttl: 60d
  promote_window: 3d
  hot_tokens: 1000
  warm_tokens: 1500
  match_notes: 3
  promote_uses: 2
`
	var cfg Config
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		t.Fatal(err)
	}
	got := cfg.Memory.NoteTiers()
	want := NoteTierSettings{
		HotTTL: 7 * mnDay, WarmTTL: 30 * mnDay, ColdTTL: 60 * mnDay, PromoteWindow: 3 * mnDay,
		HotTokens: 1000, WarmTokens: 1500, MatchNotes: 3, PromoteUses: 2,
	}
	if got != want {
		t.Errorf("NoteTiers() = %+v, want %+v", got, want)
	}
}

func TestMemoryConfigNoteTierBadValues(t *testing.T) {
	zero, neg := 0, -3
	m := MemoryConfig{HotTTL: "soon", WarmTTL: "0d", ColdTTL: "-5d", PromoteWindow: "-1h",
		HotTokens: &zero, WarmTokens: &neg, MatchNotes: &zero, PromoteUses: &neg}
	if got, want := m.NoteTiers(), (MemoryConfig{}).NoteTiers(); got != want {
		t.Errorf("bad values = %+v, want defaults %+v", got, want)
	}
}

func TestMemoryConfigNoteTiersPushedToServe(t *testing.T) {
	n := 1200
	cfg := &Config{Memory: MemoryConfig{HotTTL: "10d", HotTokens: &n}}
	out, err := cfg.MarshalServeConfig("h")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "hot_ttl: 10d") || !strings.Contains(s, "hot_tokens: 1200") {
		t.Fatalf("serve config lacks the tier keys:\n%s", s)
	}
}
