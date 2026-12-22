package main

import "testing"

// Acceptance test for docs/specs/aws-grants.md §4 (piece P4): aiman rpc may
// relay aws.console_refresh. Children must not edit this file.
func TestConsoleRefreshRPCAllowlist(t *testing.T) {
	if !rpcMethods["aws.console_refresh"] {
		t.Error("aws.console_refresh is not on aiman rpc's allowlist")
	}
}
