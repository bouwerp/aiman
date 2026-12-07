// Acceptance tests for the agent-install design (piece I1). Do not edit.

package gateway

import (
	"slices"
	"testing"
)

func TestAgentsInstallIsDestructive(t *testing.T) {
	if !slices.Contains(deviceDestructiveMethods, "agents.install") {
		t.Fatal("agents.install is not a destructive device method")
	}
	if deviceMayCall("agents.install", false) {
		t.Fatal("agents.install allowed without allow_destructive")
	}
	if !deviceMayCall("agents.install", true) {
		t.Fatal("agents.install refused with allow_destructive")
	}
}
