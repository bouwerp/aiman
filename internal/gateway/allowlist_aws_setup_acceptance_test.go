package gateway

import (
	"slices"
	"testing"
)

// Acceptance test for P1 of docs/specs/aws-signin-setup.md: aws.setup_script
// is a device read method (it holds no secret and changes nothing).
func TestAllowlistAWSSetupScriptIsRead(t *testing.T) {
	if !deviceMayCall("aws.setup_script", false) {
		t.Error("aws.setup_script must be a device read method")
	}
	if slices.Contains(deviceDestructiveMethods, "aws.setup_script") {
		t.Error("aws.setup_script must not need allow_destructive")
	}
}
