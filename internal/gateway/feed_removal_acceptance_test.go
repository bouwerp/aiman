//go:build acceptance_p8

// Acceptance tests for intel-feed P8 (docs/specs/intel-feed.md §8, §13). Do not edit: the piece's child must make them pass.

package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

func TestFeedActionPushKindRemoved(t *testing.T) {
	kind := domain.NotifyKind("feed_action")
	if pushKinds[kind] {
		t.Fatal("pushKinds still holds feed_action")
	}
	store, err := OpenPushStore(filepath.Join(t.TempDir(), PushFileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Register(PushDevice{Token: "ExponentPushToken[x]", DeviceID: "d1", States: []string{stateWaitingInput, stateExited, stateErrored}}); err != nil {
		t.Fatal(err)
	}
	var sent []expoMessage
	sink := NewPhoneSink(store, "regent0", func(_ context.Context, msgs []expoMessage) error {
		sent = append(sent, msgs...)
		return nil
	})
	if err := sink.Send(context.Background(), domain.Notification{Kind: kind, Text: "Ana asks"}); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 0 {
		t.Fatalf("feed_action pushed %d messages, want none", len(sent))
	}
}

func TestFeedActionMethodsOffAllowlist(t *testing.T) {
	for _, m := range []string{"feed.act", "feed.actions", "feed.memory"} {
		for _, destructive := range []bool{false, true} {
			if deviceMayCall(m, destructive) {
				t.Errorf("%s is still on the device allowlist (destructive=%v)", m, destructive)
			}
		}
	}
	for _, m := range []string{"feed.status", "feed.batches", "feed.events"} {
		if !deviceMayCall(m, false) {
			t.Errorf("%s must stay a device read method", m)
		}
	}
}

// feed.act is off the allowlist: even a device with allow_destructive gets
// 403 with no data, and nothing reaches serve.
func TestFeedActRefusedAtTheGateway(t *testing.T) {
	rig := newDeviceRig(t, nil)
	_, tok := rig.device(t, true)
	rec := rig.do(http.MethodPost, "/v1/rpc", tok, `{"method":"feed.act","params":{"id":12,"op":"dismiss","reason":"handled"}}`)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("code %d body %s, want 403", rec.Code, rec.Body.String())
	}
	if n := rig.forwards.Load(); n != 0 {
		t.Errorf("%d calls reached serve", n)
	}
	var resp struct {
		Error struct {
			Code string          `json:"code"`
			Data json.RawMessage `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("body %s: %v", rec.Body.String(), err)
	}
	if resp.Error.Code != "forbidden" || len(resp.Error.Data) != 0 {
		t.Errorf("refusal %+v, want forbidden with no data (the flag would not lift it)", resp.Error)
	}
}

func TestFeedGateFileRemoved(t *testing.T) {
	if _, err := os.Stat("gate_feed.go"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("gate_feed.go still exists (%v)", err)
	}
}
