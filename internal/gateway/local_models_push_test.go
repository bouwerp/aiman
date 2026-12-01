package gateway

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
)

func TestPushKindsLocalModelFound(t *testing.T) {
	kind := domain.NotifyLocalModelFound
	if !pushKinds[kind] {
		t.Fatal("pushKinds lacks local_model_found")
	}
	store, err := OpenPushStore(filepath.Join(t.TempDir(), PushFileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Register(PushDevice{Token: "ExponentPushToken[x]", DeviceID: "d1", States: []string{stateWaitingInput}}); err != nil {
		t.Fatal(err)
	}
	var sent []expoMessage
	sink := NewPhoneSink(store, "regent0", func(_ context.Context, msgs []expoMessage) error {
		sent = append(sent, msgs...)
		return nil
	})
	if err := sink.Send(context.Background(), domain.Notification{Kind: kind, Text: "found llama at http://127.0.0.1:8080/v1"}); err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("sent %d pushes, want 1", len(sent))
	}
	d := sent[0].Data
	if d["session"] != "" || (!strings.HasSuffix(d["url"], "/host") && !strings.HasSuffix(d["url"], "/host?focus=local-models")) {
		t.Fatalf("push data %v, want the Host tab and no session", d)
	}
}
