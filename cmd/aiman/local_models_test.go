package main

import (
	"context"
	"testing"

	"github.com/bouwerp/aiman/internal/agentupdate"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/localmodels"
)

func TestLocalModelsOnAppliedRedetectsPiQwenOpenCode(t *testing.T) {
	home := t.TempDir()
	probes := 0
	r := localmodels.NewReconciler(localmodels.ReconcilerOptions{
		Home: home,
		Probe: func(context.Context, string, string) (string, []config.LocalModelEntry, error) {
			probes++
			return "", nil, context.Canceled
		},
		Apply: func(context.Context, []config.LocalModel) (localmodels.Result, error) {
			return localmodels.Result{}, nil
		},
		Ports: []int{8080},
	})
	fn := localModelsOnApplied(r, nil)
	fn(agentupdate.Applied{Agent: "claude", OK: true})
	if probes != 0 {
		t.Fatalf("claude update probed %d times", probes)
	}
	fn(agentupdate.Applied{Agent: "qwen", OK: false})
	if probes != 0 {
		t.Fatalf("failed qwen update probed %d times", probes)
	}
	fn(agentupdate.Applied{Agent: "opencode", OK: true})
	if probes == 0 {
		t.Fatal("an opencode update must re-detect")
	}
}
