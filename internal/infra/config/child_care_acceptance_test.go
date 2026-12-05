package config

// Acceptance tests for docs/specs/CHILD-CARE.md piece B (config). Do not edit.

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestChildCareDefaults(t *testing.T) {
	var c ChildCareConfig
	v := c.Resolve()
	if !v.Auto || v.BlockedAfter != 5*time.Minute || v.StalledAfter != 15*time.Minute ||
		v.SilentAfter != 45*time.Minute || v.FinishedAfter != 10*time.Minute {
		t.Fatalf("defaults %+v", v)
	}
}

func TestChildCareParsesAndKeepsDefaultsForBadValues(t *testing.T) {
	var cfg Config
	src := "coordinator:\n  child_care:\n    auto: false\n    blocked_after: 2m\n    stalled_after: nonsense\n    silent_after: 1h\n"
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		t.Fatal(err)
	}
	v := cfg.Coordinator.ChildCare.Resolve()
	if v.Auto || v.BlockedAfter != 2*time.Minute || v.StalledAfter != 15*time.Minute ||
		v.SilentAfter != time.Hour || v.FinishedAfter != 10*time.Minute {
		t.Fatalf("resolved %+v", v)
	}
}

func TestChildCarePushedToServe(t *testing.T) {
	off := false
	cfg := &Config{Coordinator: CoordinatorConfig{ChildCare: ChildCareConfig{Auto: &off, StalledAfter: "20m"}}}
	out, err := cfg.MarshalServeConfig("h")
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, "child_care:") || !strings.Contains(s, "auto: false") || !strings.Contains(s, "stalled_after: 20m") {
		t.Fatalf("serve config lacks child_care:\n%s", s)
	}
}
