// Acceptance tests for docs/specs/ART-STYLE.md piece P (default sharing). Do not edit.

package gateway

import (
	"slices"
	"testing"
)

// Both defaults methods exist in serve and stay off the device list, with or
// without allow_destructive (Decision 27).
func TestArtifactDefaultsOffDeviceList(t *testing.T) {
	methods := serveMethods(t)
	for _, m := range []string{"artifact.defaults", "artifact.defaults_set"} {
		if !methods[m] {
			t.Errorf("serve does not dispatch %s", m)
		}
		for _, list := range [][]string{deviceReadMethods, deviceWriteMethods, deviceDestructiveMethods} {
			if slices.Contains(list, m) {
				t.Errorf("%s is on a device list", m)
			}
		}
		for _, destructive := range []bool{false, true} {
			if deviceMayCall(m, destructive) {
				t.Errorf("deviceMayCall(%q, %v) = true", m, destructive)
			}
		}
	}
}
