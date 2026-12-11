// Acceptance tests for the agent-install design (piece I2). Do not edit.

package config

import (
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestAutoInstallDefault(t *testing.T) {
	var u AgentUpdateConfig
	if got := u.InstallOrDefault(); !slices.Equal(got, []string{"freehand"}) {
		t.Fatalf("unset InstallOrDefault = %v, want [freehand]", got)
	}
	if !u.IsZero() {
		t.Fatal("unset install should leave agents.update zero")
	}
	var cfg Config
	if err := yaml.Unmarshal([]byte("agents:\n  update:\n    mode: auto\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Agents.Update.Install != nil {
		t.Fatalf("missing key parsed as %#v, want nil", cfg.Agents.Update.Install)
	}
	if got := cfg.Agents.Update.InstallOrDefault(); !slices.Equal(got, []string{"freehand"}) {
		t.Fatalf("missing key InstallOrDefault = %v, want [freehand]", got)
	}
}

func TestAutoInstallEmptyListIsSet(t *testing.T) {
	var cfg Config
	if err := yaml.Unmarshal([]byte("agents:\n  update:\n    install: []\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	u := cfg.Agents.Update
	if u.Install == nil || len(u.Install) != 0 {
		t.Fatalf("install: [] parsed as %#v, want a non-nil empty slice", u.Install)
	}
	if got := u.InstallOrDefault(); got == nil || len(got) != 0 {
		t.Fatalf("install: [] InstallOrDefault = %#v, want empty", got)
	}
	if u.IsZero() {
		t.Fatal("install: [] should count as set")
	}
	if cfg.Agents.IsZero() {
		t.Fatal("agents block with install: [] should not be zero")
	}
}

func TestAutoInstallEmptyListMarshals(t *testing.T) {
	cfg := Config{Agents: AgentsConfig{Update: AgentUpdateConfig{Install: []string{}}}}
	body, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), "install: []") {
		t.Fatalf("install: [] not written:\n%s", body)
	}
	var back Config
	if err := yaml.Unmarshal(body, &back); err != nil {
		t.Fatal(err)
	}
	if back.Agents.Update.Install == nil || len(back.Agents.Update.Install) != 0 {
		t.Fatalf("round trip %#v, want a non-nil empty slice\n%s", back.Agents.Update.Install, body)
	}

	serve, err := (&cfg).MarshalServeConfig("h")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(serve), "install: []") {
		t.Fatalf("serve config lost install: []:\n%s", serve)
	}
	var got ServeConfig
	if err := yaml.Unmarshal(serve, &got); err != nil {
		t.Fatal(err)
	}
	if got.Agents.Update.Install == nil || len(got.Agents.Update.Install) != 0 {
		t.Fatalf("serve round trip %#v\n%s", got.Agents.Update.Install, serve)
	}

	unset, err := yaml.Marshal(Config{Agents: AgentsConfig{Update: AgentUpdateConfig{Mode: "auto"}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(unset), "install") {
		t.Fatalf("unset install written:\n%s", unset)
	}
}

func TestAutoInstallListRoundTrips(t *testing.T) {
	cfg := &Config{Agents: AgentsConfig{Update: AgentUpdateConfig{Install: []string{"freehand", "deepcode"}}}}
	body, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var back Config
	if err := yaml.Unmarshal(body, &back); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(back.Agents.Update.Install, []string{"freehand", "deepcode"}) {
		t.Fatalf("round trip %v\n%s", back.Agents.Update.Install, body)
	}
	if got := back.Agents.Update.InstallOrDefault(); !slices.Equal(got, []string{"freehand", "deepcode"}) {
		t.Fatalf("InstallOrDefault %v", got)
	}
	serve, err := cfg.MarshalServeConfig("h")
	if err != nil {
		t.Fatal(err)
	}
	var got ServeConfig
	if err := yaml.Unmarshal(serve, &got); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Agents.Update.Install, []string{"freehand", "deepcode"}) {
		t.Fatalf("serve config install %v\n%s", got.Agents.Update.Install, serve)
	}
}
