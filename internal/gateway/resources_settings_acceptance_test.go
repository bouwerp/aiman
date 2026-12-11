package gateway

// Acceptance tests for the host-resources design (piece P1). Do not edit.
//
// Contract: resources.settings is a device read method. resources.settings_set
// needs allow_destructive. session.limits with no size, no clear and no force
// is a device read; any write needs allow_destructive (403, data.needs
// "allow_destructive"), decided on the params before serve is called.

import (
	"net/http"
	"strings"
	"testing"
)

func TestResourcesSettingsDeviceMethods(t *testing.T) {
	tests := []struct {
		name        string
		body        string
		destructive bool
		wantCode    int
	}{
		{"settings read", `{"method":"resources.settings","params":{}}`, false, http.StatusOK},
		{"settings set plain", `{"method":"resources.settings_set","params":{"session":{"memory_high":"12G"}}}`, false, http.StatusForbidden},
		{"settings set destructive", `{"method":"resources.settings_set","params":{"session":{"memory_high":"12G"}}}`, true, http.StatusOK},
		{"limits read", `{"method":"session.limits","params":{"session":"s1"}}`, false, http.StatusOK},
		{"limits set plain", `{"method":"session.limits","params":{"session":"s1","memory_high":"12G"}}`, false, http.StatusForbidden},
		{"limits clear plain", `{"method":"session.limits","params":{"session":"s1","clear":true}}`, false, http.StatusForbidden},
		{"limits set destructive", `{"method":"session.limits","params":{"session":"s1","memory_max":"20G"}}`, true, http.StatusOK},
		{"limits clear destructive", `{"method":"session.limits","params":{"session":"s1","clear":true}}`, true, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newDeviceRig(t, nil)
			fake := &todoSocket{}
			rig.srv.Socket = fake.start(t)
			_, tok := rig.device(t, tt.destructive)
			rec := rig.do(http.MethodPost, "/v1/rpc", tok, tt.body)
			if rec.Code != tt.wantCode {
				t.Fatalf("code %d body %s", rec.Code, rec.Body.String())
			}
			method := "resources.settings"
			if strings.Contains(tt.body, "settings_set") {
				method = "resources.settings_set"
			} else if strings.Contains(tt.body, "session.limits") {
				method = "session.limits"
			}
			if fake.saw(method) != (tt.wantCode == http.StatusOK) {
				t.Fatalf("forwarded=%v with code %d", fake.saw(method), rec.Code)
			}
			if tt.wantCode == http.StatusForbidden && !strings.Contains(rec.Body.String(), "allow_destructive") {
				t.Fatalf("refusal does not name allow_destructive: %s", rec.Body.String())
			}
		})
	}
}
