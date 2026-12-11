package main

// Acceptance tests for the shared-memory design (piece M2). Do not edit.
//
// Run: go test ./cmd/aiman -run TestMemoryMethodsOnRPCAllowlist

import "testing"

func TestMemoryMethodsOnRPCAllowlist(t *testing.T) {
	for _, m := range []string{"memory.recall", "memory.retain", "memory.retain_turns", "memory.reflect",
		"memory.pages", "memory.forget", "memory.status"} {
		if !rpcMethods[m] {
			t.Errorf("%s is not on aiman rpc's allowlist", m)
		}
	}
}
