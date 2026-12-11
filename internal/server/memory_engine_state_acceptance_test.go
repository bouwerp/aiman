package server

// Acceptance tests for A1. Do not edit.
//
// Contract: docs/specs/shared-memory.md sections 5 and 14.5. memory.status'
// engine object carries the reconciler's state and error, read through:
//
//	func (s *Server) SetMemoryEngineState(fn func() (state, errText string))
//
// nil (the default) answers "" for both. The keys are always present, with
// or without a broker. Session callers read them too.
//
// Run: go test ./internal/server -run TestMemoryStatusEngineState

import (
	"encoding/json"
	"testing"

	"github.com/bouwerp/aiman/internal/memory"
)

type memEngineStateAnswer struct {
	Enabled bool `json:"enabled"`
	Engine  struct {
		Healthy bool    `json:"healthy"`
		State   *string `json:"state"`
		Error   *string `json:"error"`
	} `json:"engine"`
}

func memEngineState(t *testing.T, srv *Server, caller string) memEngineStateAnswer {
	t.Helper()
	resp := rpc(t, srv, caller, "memory.status", map[string]any{})
	if resp.Error != nil {
		t.Fatalf("memory.status: %+v", resp.Error)
	}
	raw, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatal(err)
	}
	var out memEngineStateAnswer
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if out.Engine.State == nil || out.Engine.Error == nil {
		t.Fatalf("engine lacks state or error: %s", raw)
	}
	return out
}

func TestMemoryStatusEngineStateWithoutBroker(t *testing.T) {
	srv := memServer(t)

	got := memEngineState(t, srv, "")
	if got.Enabled || *got.Engine.State != "" || *got.Engine.Error != "" {
		t.Errorf("no source: %+v state %q error %q", got, *got.Engine.State, *got.Engine.Error)
	}

	srv.SetMemoryEngineState(func() (string, string) {
		return "no_docker", "docker: 'compose' is not a docker command"
	})
	got = memEngineState(t, srv, "")
	if got.Enabled {
		t.Error("enabled true with no broker")
	}
	if *got.Engine.State != "no_docker" || *got.Engine.Error != "docker: 'compose' is not a docker command" {
		t.Errorf("state %q error %q", *got.Engine.State, *got.Engine.Error)
	}

	srv.SetMemoryEngineState(func() (string, string) { return "disabled", "" })
	got = memEngineState(t, srv, memA)
	if *got.Engine.State != "disabled" || *got.Engine.Error != "" {
		t.Errorf("session caller: state %q error %q", *got.Engine.State, *got.Engine.Error)
	}

	srv.SetMemoryEngineState(nil)
	got = memEngineState(t, srv, "")
	if *got.Engine.State != "" {
		t.Errorf("nil source: state %q", *got.Engine.State)
	}
}

func TestMemoryStatusEngineStateWithBroker(t *testing.T) {
	r := memRig(t, memory.Config{})

	got := memEngineState(t, r.srv, "")
	if !got.Enabled || *got.Engine.State != "" {
		t.Errorf("broker, no source: enabled %v state %q", got.Enabled, *got.Engine.State)
	}

	calls := 0
	r.srv.SetMemoryEngineState(func() (string, string) {
		calls++
		return "pulling", ""
	})
	got = memEngineState(t, r.srv, "")
	if !got.Enabled || *got.Engine.State != "pulling" || *got.Engine.Error != "" {
		t.Errorf("enabled %v state %q error %q", got.Enabled, *got.Engine.State, *got.Engine.Error)
	}
	if calls == 0 {
		t.Error("source not read")
	}

	r.srv.SetMemoryEngineState(func() (string, string) {
		return "failing", "docker compose pull: exit status 1: manifest unknown"
	})
	got = memEngineState(t, r.srv, memA)
	if *got.Engine.State != "failing" || *got.Engine.Error != "docker compose pull: exit status 1: manifest unknown" {
		t.Errorf("state %q error %q", *got.Engine.State, *got.Engine.Error)
	}
}
