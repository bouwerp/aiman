package gateway

import "testing"

func TestHostPushDataOpensHostTab(t *testing.T) {
	d := hostPushData("regent0")
	if d["url"] != "aimanphone://h/regent0/host" {
		t.Fatalf("url = %q", d["url"])
	}
	if d["session"] != "" || d["host"] != "regent0" {
		t.Fatalf("data = %v", d)
	}
}
