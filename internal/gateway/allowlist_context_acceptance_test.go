// Acceptance tests for memory-notes piece P2. Do not edit.
//
// Contract: docs/specs/memory-notes.md section 13.
//
// Run: go test ./internal/gateway -run TestAllowlist

package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAllowlistContextNotes(t *testing.T) {
	cases := []struct {
		method          string
		plain, withFlag bool
	}{
		{"context.stats", true, true},
		{"context.put", true, true},
		{"context.vote", true, true},
		{"context.forget", false, true},
		{"context.promote", false, true},
		{"context.pin", false, true},
		{"context.verify", false, false},
		{"context.import", false, false},
		{"context.find", false, false},
		{"context.get", false, false},
		{"context.list", false, false},
		{"context.pack", false, false},
	}
	for _, c := range cases {
		if got := deviceMayCall(c.method, false); got != c.plain {
			t.Errorf("deviceMayCall(%s, false) = %v, want %v", c.method, got, c.plain)
		}
		if got := deviceMayCall(c.method, true); got != c.withFlag {
			t.Errorf("deviceMayCall(%s, true) = %v, want %v", c.method, got, c.withFlag)
		}
	}
	for _, m := range []string{"context.forget", "context.promote", "context.pin"} {
		if !deviceDestructive[m] {
			t.Errorf("%s is not destructive", m)
		}
	}
}

func TestAllowlistContextDeviceSource(t *testing.T) {
	for _, m := range []string{"context.put", "context.vote"} {
		out, err := deviceContextParams(m, json.RawMessage(`{"id":"abc","source":"agent"}`))
		if err != nil {
			t.Fatal(err)
		}
		var p map[string]any
		if err := json.Unmarshal(out, &p); err != nil {
			t.Fatal(err)
		}
		if p["source"] != "device" || p["id"] != "abc" {
			t.Errorf("%s params = %v, want source device and id kept", m, p)
		}
	}
	out, err := deviceContextParams("context.put", nil)
	if err != nil || string(out) != `{"source":"device"}` {
		t.Errorf("empty params = %s, %v", out, err)
	}
	in := json.RawMessage(`{"id":"abc"}`)
	if out, err := deviceContextParams("context.stats", in); err != nil || string(out) != string(in) {
		t.Errorf("stats params changed: %s %v", out, err)
	}
	if _, err := deviceContextParams("context.put", json.RawMessage(`[1]`)); err == nil {
		t.Error("non-object params accepted")
	}
}

func TestAllowlistContextHostPut(t *testing.T) {
	cases := []struct {
		params string
		admit  bool
	}{
		{`{"ns":"repo","key":"owner/app","title":"t"}`, true},
		{`{"title":"t"}`, true},
		{`{"ns":"host","title":"t"}`, false},
		{`{"host":true,"title":"t"}`, false},
	}
	for _, c := range cases {
		w := httptest.NewRecorder()
		got := admitContextPut(w, rpcBody{Method: "context.put", Params: json.RawMessage(c.params), ID: "7"})
		if got != c.admit {
			t.Errorf("%s: admit = %v, want %v", c.params, got, c.admit)
			continue
		}
		if c.admit {
			continue
		}
		if w.Code != http.StatusForbidden {
			t.Errorf("%s: status %d", c.params, w.Code)
		}
		var resp struct {
			ID    string `json:"id"`
			Error struct {
				Code string            `json:"code"`
				Data map[string]string `json:"data"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		if resp.ID != "7" || resp.Error.Code != "forbidden" || resp.Error.Data["method"] != "context.put" || resp.Error.Data["needs"] != "allow_destructive" {
			t.Errorf("%s: refusal = %+v", c.params, resp)
		}
	}
	w := httptest.NewRecorder()
	if !admitContextPut(w, rpcBody{Method: "context.vote", Params: json.RawMessage(`{"ns":"host"}`)}) {
		t.Error("admitContextPut refused another method")
	}
}
