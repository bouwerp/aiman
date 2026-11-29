package gateway

import (
	"slices"
	"testing"
)

// Acceptance test for P1a of docs/specs/aws-console-login.md: the console
// sign-in methods are destructive device methods (D4). A device token without
// allow_destructive cannot submit a sign-in code or log a profile out.
func TestAllowlistAWSConsoleMethodsAreDestructive(t *testing.T) {
	for _, m := range []string{"aws.login_start", "aws.login_code", "aws.logout"} {
		if !slices.Contains(deviceDestructiveMethods, m) {
			t.Errorf("%s must be in deviceDestructiveMethods", m)
		}
		if deviceMayCall(m, false) {
			t.Errorf("%s must need allow_destructive", m)
		}
		if !deviceMayCall(m, true) {
			t.Errorf("%s must be callable with allow_destructive", m)
		}
	}
	for _, m := range []string{"aws.status", "aws.login_status"} {
		if !deviceMayCall(m, false) {
			t.Errorf("%s must stay a device read method", m)
		}
	}
}
