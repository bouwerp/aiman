// Acceptance tests for the agent-install design (piece I1). Do not edit.

package main

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"github.com/bouwerp/aiman/internal/agentupdate"
	"github.com/bouwerp/aiman/internal/infra/config"
)

func TestAgentsInstallOnRPCAllowlist(t *testing.T) {
	if !rpcMethods["agents.install"] {
		t.Fatal("agents.install is not on aiman rpc's allowlist")
	}
}

func TestParseAgentsInstallArgs(t *testing.T) {
	got, err := parseAgentsArgs([]string{"install", "freehand"})
	if err != nil {
		t.Fatal(err)
	}
	if got.method != "agents.install" || !reflect.DeepEqual(got.params, map[string]any{"agent": "freehand"}) {
		t.Fatalf("parsed %+v", got)
	}
	for _, bad := range [][]string{{"install"}, {"install", "a", "b"}, {"install", "--all"}} {
		if _, err := parseAgentsArgs(bad); err == nil {
			t.Fatalf("%v: want error", bad)
		}
	}
}

func TestAgentInstallNotified(t *testing.T) {
	for _, mode := range []string{"off", "notify", "auto"} {
		t.Run(mode, func(t *testing.T) {
			m := newAgentUpdates(config.AgentUpdateConfig{Mode: mode}, t.TempDir(), agentUpdateDeps{Exec: &claudeHost{installed: "1.0.0"}, HTTP: claudeLatest{}, Logf: t.Logf})
			n := &fakeNotifier{}
			wireAgentUpdateNotify(context.Background(), m, n, "regent")
			if m.OnApplied == nil {
				t.Fatal("OnApplied not wired")
			}
			m.OnApplied(agentupdate.Applied{Agent: "freehand", To: "0.1.1", OK: true, Install: true})
			m.OnApplied(agentupdate.Applied{Agent: "freehand", OK: false, Err: "uv tool install: exit status 1\nmore", Install: true})
			want := []string{
				"|freehand|agent_update|installed freehand 0.1.1 on regent",
				"|freehand|agent_update|freehand install failed: uv tool install: exit status 1",
			}
			if !slices.Equal(n.sent, want) {
				t.Fatalf("sent %q, want %q", n.sent, want)
			}
		})
	}
}
