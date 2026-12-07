//go:build acceptance_p9

// Acceptance tests for intel-feed P9 (docs/specs/intel-feed.md §11.1, §7.3, §13). Do not edit: the piece's child must make them pass.

package gateway

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestFeedIntelAllowlistRows(t *testing.T) {
	reads := []string{
		"feed.search", "feed.event", "feed.insights", "feed.intel", "feed.sources",
		"feed.status", "feed.batches", "feed.events",
		"google.status", "google.meet_list", "google.meet_transcript", "google.calendar_list",
	}
	destructive := []string{
		"feed.source_add", "feed.source_remove", "feed.source_test", "feed.source_backfill",
		"feed.source_purge", "feed.source_dryrun",
		"google.auth_start", "google.logout",
	}
	off := []string{
		"google.client_set", "google.drive_search", "google.drive_read", "google.gmail_search", "google.gmail_thread",
		"feed.act", "feed.actions", "feed.memory",
	}
	for _, m := range reads {
		if !deviceMayCall(m, false) {
			t.Errorf("%s: a device without allow_destructive is refused; want a device read", m)
		}
	}
	for _, m := range destructive {
		if deviceMayCall(m, false) || !deviceMayCall(m, true) {
			t.Errorf("%s: want allowed only with allow_destructive", m)
		}
	}
	for _, m := range off {
		if deviceMayCall(m, true) {
			t.Errorf("%s: want off the device list", m)
		}
	}
	// feed.source_set is checked by its gate: any device may reach it.
	if !deviceMayCall("feed.source_set", false) {
		t.Error("feed.source_set: a pause-only call must reach the gate for any device")
	}
}

func TestFeedSourceSetPauseRule(t *testing.T) {
	tests := []struct {
		name        string
		params      string
		destructive bool
		forwarded   bool
	}{
		{"pause only", `{"id":"aws_alarms/prod","paused_until":"2026-12-07T10:00:00Z"}`, false, true},
		{"resume (zero time) only", `{"id":"aws_alarms/prod","paused_until":"0001-01-01T00:00:00Z"}`, false, true},
		{"pause and condense", `{"id":"aws_alarms/prod","paused_until":"2026-12-07T10:00:00Z","condense":false}`, false, false},
		{"enabled", `{"id":"aws_alarms/prod","enabled":false}`, false, false},
		{"scope", `{"id":"aws_alarms/prod","scope":{"regions":["eu-west-1"]}}`, false, false},
		{"push", `{"id":"aws_alarms/prod","push":true}`, false, false},
		{"scope with the flag", `{"id":"aws_alarms/prod","scope":{"regions":["eu-west-1"]}}`, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rig := newDeviceRig(t, nil)
			_, tok := rig.device(t, tt.destructive)
			before := rig.forwards.Load()
			rec := rig.do(http.MethodPost, "/v1/rpc", tok, `{"method":"feed.source_set","params":`+tt.params+`}`)
			forwarded := rig.forwards.Load() > before
			if tt.forwarded {
				if rec.Code != http.StatusOK || !forwarded {
					t.Fatalf("code %d forwarded=%v body %s; want forwarded", rec.Code, forwarded, rec.Body.String())
				}
				return
			}
			if rec.Code != http.StatusForbidden || forwarded {
				t.Fatalf("code %d forwarded=%v body %s; want 403 and not forwarded", rec.Code, forwarded, rec.Body.String())
			}
			var resp struct {
				Error struct {
					Code string `json:"code"`
					Data struct {
						Method string `json:"method"`
						Needs  string `json:"needs"`
					} `json:"data"`
				} `json:"error"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
				t.Fatal(err)
			}
			if resp.Error.Code != "forbidden" || resp.Error.Data.Method != "feed.source_set" || resp.Error.Data.Needs != "allow_destructive" {
				t.Fatalf("refusal %+v, want forbidden with data {feed.source_set, allow_destructive}", resp.Error)
			}
		})
	}
}
