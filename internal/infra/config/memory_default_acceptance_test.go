package config

// Acceptance tests for A1. Do not edit.
//
// Contract: docs/specs/shared-memory.md sections 3.8 and 14.1: memory is on
// unless memory.enabled is false.
//
// Run: go test ./internal/infra/config -run TestMemoryDefault

import (
	"testing"

	"gopkg.in/yaml.v3"
)

func TestMemoryDefaultOnUnlessFalse(t *testing.T) {
	on, off := true, false
	for name, c := range map[string]struct {
		m    MemoryConfig
		want bool
	}{
		"unset": {MemoryConfig{}, true},
		"true":  {MemoryConfig{Enabled: &on}, true},
		"false": {MemoryConfig{Enabled: &off}, false},
	} {
		if got := c.m.EnabledOrDefault(); got != c.want {
			t.Errorf("%s: EnabledOrDefault = %v, want %v", name, got, c.want)
		}
	}
}

func TestMemoryDefaultFromYAML(t *testing.T) {
	for src, want := range map[string]bool{
		"":                               true,
		"memory: {}\n":                   true,
		"memory:\n  retain_every: 20m\n": true,
		"memory:\n  enabled: true\n":     true,
		"memory:\n  enabled: false\n":    false,
		"memory:\n  enabled: false\n  port: 19000\n": false,
	} {
		var cfg Config
		if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
			t.Fatalf("%q: %v", src, err)
		}
		if got := cfg.Memory.EnabledOrDefault(); got != want {
			t.Errorf("%q: EnabledOrDefault = %v, want %v", src, got, want)
		}
	}
}

// The opt-out reaches serve: an explicit false is pushed as written, and an
// unset value is not pushed as false.
func TestMemoryDefaultPushedToServe(t *testing.T) {
	off := false
	out, err := (&Config{Memory: MemoryConfig{Enabled: &off}}).MarshalServeConfig("h")
	if err != nil {
		t.Fatal(err)
	}
	var back Config
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if back.Memory.EnabledOrDefault() {
		t.Errorf("enabled: false lost on the way to serve:\n%s", out)
	}

	out, err = (&Config{}).MarshalServeConfig("h")
	if err != nil {
		t.Fatal(err)
	}
	back = Config{}
	if err := yaml.Unmarshal(out, &back); err != nil {
		t.Fatal(err)
	}
	if !back.Memory.EnabledOrDefault() {
		t.Errorf("serve reads unset memory.enabled as off:\n%s", out)
	}
}
