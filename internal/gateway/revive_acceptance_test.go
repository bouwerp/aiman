package gateway

// Acceptance tests for the serve-revive design (piece P2). Do not edit.
//
// Contract assumed: "session.revive" is in deviceDestructiveMethods (and so in
// deviceDestructive), not in deviceReadMethods; a device without
// allow_destructive gets 403 forbidden with data {method, needs}.

import (
	"net/http"
	"slices"
	"testing"
)

func TestReviveIsDestructiveDeviceMethod(t *testing.T) {
	if !slices.Contains(deviceDestructiveMethods, "session.revive") || !deviceDestructive["session.revive"] {
		t.Fatal("session.revive is not a destructive device method")
	}
	if slices.Contains(deviceReadMethods, "session.revive") || deviceAllowed["session.revive"] {
		t.Fatal("session.revive must not be a device read method")
	}
	if deviceMayCall("session.revive", false) {
		t.Fatal("session.revive allowed without allow_destructive")
	}
	if !deviceMayCall("session.revive", true) {
		t.Fatal("session.revive refused with allow_destructive")
	}
}

func TestReviveRefusedWithNeedsData(t *testing.T) {
	rig := newDeviceRig(t, nil)
	_, plain := rig.device(t, false)
	rec := rig.do(http.MethodPost, "/v1/rpc", plain, `{"id":"1","method":"session.revive","params":{"session":"s1"}}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("code %d body %s", rec.Code, rec.Body.String())
	}
	r := decodeRefusal(t, rec.Body.Bytes())
	if r.Error.Code != "forbidden" || r.Error.Data == nil || r.Error.Data.Needs != "allow_destructive" || r.Error.Data.Method != "session.revive" {
		t.Fatalf("refusal = %+v", r.Error)
	}
	if rig.forwards.Load() != 0 {
		t.Fatal("a refused session.revive was forwarded")
	}

	_, full := rig.device(t, true)
	rec = rig.do(http.MethodPost, "/v1/rpc", full, `{"id":"2","method":"session.revive","params":{"session":"s1"}}`)
	if rec.Code == http.StatusForbidden {
		t.Fatalf("device with allow_destructive refused: %s", rec.Body.String())
	}
}
