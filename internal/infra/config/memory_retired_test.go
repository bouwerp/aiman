package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestMemoryWarningsNameRetiredKeysOnce(t *testing.T) {
	if w := (MemoryConfig{}).MemoryWarnings(); w != nil {
		t.Fatalf("no keys: %q", w)
	}
	var m MemoryConfig
	in := "enabled: true\nllm:\n  provider: claude-code\nretain_every: 5m\nport: 19000\nhot_ttl: 7d\n"
	if err := yaml.Unmarshal([]byte(in), &m); err != nil {
		t.Fatal(err)
	}
	w := m.MemoryWarnings()
	if len(w) != 1 {
		t.Fatalf("warnings %q, want one", w)
	}
	for _, k := range []string{"memory.llm.provider", "memory.retain_every", "memory.port"} {
		if !strings.Contains(w[0], k) {
			t.Errorf("warning %q lacks %s", w[0], k)
		}
	}
	if strings.Contains(w[0], "hot_ttl") || !m.EnabledOrDefault() {
		t.Errorf("warning %q or enabled wrong", w[0])
	}
}
