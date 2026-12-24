package gateway

// Acceptance test for docs/specs/aws-grants.md §4 (piece P6): a paired device
// reads the session policy spec and reports a grants change, without
// allow_destructive. Children must not edit this file.

import (
	"slices"
	"testing"
)

func TestSessionPolicySpecIsDeviceRead(t *testing.T) {
	if !slices.Contains(deviceReadMethods, "aws.session_policy_spec") {
		t.Error("aws.session_policy_spec must be a device read method")
	}
	if slices.Contains(deviceDestructiveMethods, "aws.session_policy_spec") {
		t.Error("aws.session_policy_spec must not be destructive")
	}
	if !deviceMayCall("aws.session_policy_spec", false) {
		t.Error("a device without allow_destructive must call aws.session_policy_spec")
	}
}

func TestGrantsChangedIsDeviceWrite(t *testing.T) {
	if !slices.Contains(deviceWriteMethods, "aws.grants_changed") {
		t.Error("aws.grants_changed must be a device write method")
	}
	if slices.Contains(deviceReadMethods, "aws.grants_changed") || slices.Contains(deviceDestructiveMethods, "aws.grants_changed") {
		t.Error("aws.grants_changed must be only a device write method")
	}
	if !deviceMayCall("aws.grants_changed", false) {
		t.Error("a device without allow_destructive must call aws.grants_changed")
	}
}
