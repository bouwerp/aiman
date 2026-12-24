package gateway

import (
	"slices"
	"testing"
)

// Acceptance test for docs/specs/aws-grants.md §4 (piece P4):
// aws.console_refresh mints host credentials again, so it is a destructive
// device method. TestAllowlistDestructiveSet's pinned list gains it too.
// Children must not edit this file.
func TestAllowlistAWSConsoleRefreshIsDestructive(t *testing.T) {
	const m = "aws.console_refresh"
	if !slices.Contains(deviceDestructiveMethods, m) {
		t.Errorf("%s must be in deviceDestructiveMethods", m)
	}
	if deviceAllowed[m] {
		t.Errorf("%s must not be allowed without allow_destructive", m)
	}
	if deviceMayCall(m, false) {
		t.Errorf("%s must need allow_destructive", m)
	}
	if !deviceMayCall(m, true) {
		t.Errorf("%s must be callable with allow_destructive", m)
	}
}
