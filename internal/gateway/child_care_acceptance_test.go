package gateway

// Acceptance test for docs/specs/CHILD-CARE.md piece B. Do not edit.

import "testing"

func TestChildrenIsADeviceReadMethod(t *testing.T) {
	if !deviceMayCall("session.children", false) {
		t.Fatal("a paired phone must be able to call session.children")
	}
}
