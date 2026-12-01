package gateway

import "testing"

func TestHostPushDataOpensHostTab(t *testing.T) {
	d := hostPushData("regent0", "")
	if d["url"] != "aimanphone://h/regent0/host" {
		t.Fatalf("url = %q", d["url"])
	}
	if d["session"] != "" || d["host"] != "regent0" {
		t.Fatalf("data = %v", d)
	}
}

// Acceptance test for phone-local-models piece A. Do not edit.
func TestLocalModelFoundPushFocusesSection(t *testing.T) {
	d := hostPushData("regent0", "local-models")
	if d["url"] != "aimanphone://h/regent0/host?focus=local-models" {
		t.Fatalf("url = %q", d["url"])
	}
}
