//go:build lmux_q4

package gateway

import (
	"encoding/json"
	"testing"
)

// Acceptance tests for docs/specs/local-models-ux.md §6 (piece Q4). Do not edit.

func TestLMUXAllowlist(t *testing.T) {
	if !deviceMayCall("local_models.list", false) {
		t.Error("list is a device read")
	}
	for _, m := range []string{"local_models.detect", "local_models.add", "local_models.set", "local_models.remove"} {
		if deviceMayCall(m, false) {
			t.Errorf("%s must need allow_destructive", m)
		}
		if !deviceMayCall(m, true) {
			t.Errorf("%s must pass with allow_destructive", m)
		}
	}
}

func TestLMUXKeyRefHostOnly(t *testing.T) {
	cases := []struct {
		method string
		params string
		ok     bool
	}{
		{"local_models.add", `{"base_url":"http://x/v1"}`, true},
		{"local_models.add", `{"base_url":"https://x/v1","key_ref":"K"}`, false},
		{"local_models.set", `{"id":"a","key_ref":""}`, false},
		{"local_models.set", `{"id":"a","enabled":true}`, true},
		{"local_models.list", `{}`, true},
	}
	for _, c := range cases {
		if got := deviceLocalModelsParamsOK(c.method, json.RawMessage(c.params)); got != c.ok {
			t.Errorf("%s %s = %v, want %v", c.method, c.params, got, c.ok)
		}
	}
}
