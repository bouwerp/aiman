package main

import (
	"context"

	"github.com/bouwerp/aiman/internal/agentupdate"
	"github.com/bouwerp/aiman/internal/localmodels"
)

// localModelsAgents are the agents whose update reapplies local models.
var localModelsAgents = map[string]bool{"pi": true, "qwen": true, "opencode": true}

// localModelsQwen is the LastResult surface withLocalQwen needs.
type localModelsQwen interface {
	LastResult() (localmodels.Result, bool)
}

// localModelsOnApplied returns an OnApplied hook that re-detects (and
// re-applies) after a successful Pi, Qwen or OpenCode update.
func localModelsOnApplied(r *localmodels.Reconciler, prev func(agentupdate.Applied)) func(agentupdate.Applied) {
	return func(a agentupdate.Applied) {
		if prev != nil {
			prev(a)
		}
		if r == nil || !a.OK || !localModelsAgents[a.Agent] {
			return
		}
		_, _ = r.Detect(context.Background())
	}
}
