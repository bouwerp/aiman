package gateway

// Acceptance tests for the shared-memory design (piece M2). Do not edit.
//
// docs/specs/shared-memory.md 5: memory.recall, memory.pages and memory.status
// are device read methods; memory.forget needs allow_destructive; memory.retain,
// memory.retain_turns and memory.reflect are on no device list.
//
// Run: go test ./internal/gateway -run TestMemory

import (
	"slices"
	"testing"
)

func TestMemoryAllowlistClassification(t *testing.T) {
	for _, m := range []string{"memory.recall", "memory.pages", "memory.status"} {
		if !slices.Contains(deviceReadMethods, m) || !deviceMayCall(m, false) {
			t.Errorf("%s must be a device read method", m)
		}
	}
	if deviceMayCall("memory.forget", false) {
		t.Error("memory.forget must need allow_destructive")
	}
	if !slices.Contains(deviceDestructiveMethods, "memory.forget") || !deviceMayCall("memory.forget", true) {
		t.Error("memory.forget must be a destructive device method")
	}
	for _, m := range []string{"memory.retain", "memory.retain_turns", "memory.reflect"} {
		if deviceMayCall(m, true) {
			t.Errorf("%s must be on no device list", m)
		}
	}
}
