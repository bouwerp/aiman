//go:build lmux_q3

package ui

import (
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/localmodels"
)

// Acceptance tests for docs/specs/local-models-ux.md §5 (piece Q3). Do not edit.

func lmuxEndpoint() localmodels.EndpointState {
	return localmodels.EndpointState{
		HostEndpoint: config.HostEndpoint{ID: "llamacpp", Name: "llamacpp", BaseURL: "http://127.0.0.1:8080/v1", Kind: "llamacpp",
			Source: "detected", Enabled: false, Lean: true, Reachable: true, Observed: []config.LocalModelEntry{{ID: "Qwen3.6"}}},
		Provider: "aiman-llamacpp",
	}
}

func TestLMUXRow(t *testing.T) {
	e := lmuxEndpoint()
	row := localModelRow(e)
	for _, want := range []string{"llamacpp", "http://127.0.0.1:8080/v1", "off", "lean", "candidate"} {
		if !strings.Contains(row, want) {
			t.Errorf("row %q lacks %q", row, want)
		}
	}
	e.Enabled = true
	e.Reachable = false
	e.Lean = false
	e.Applied = localmodels.Applied{OK: false, Error: "permission denied"}
	row = localModelRow(e)
	for _, want := range []string{"on", "full", "down", "error: permission denied"} {
		if !strings.Contains(row, want) {
			t.Errorf("row %q lacks %q", row, want)
		}
	}
	if strings.Contains(row, "candidate") {
		t.Errorf("an enabled endpoint is not a candidate: %q", row)
	}
}

func TestLMUXKeys(t *testing.T) {
	e := lmuxEndpoint()
	m, p, confirm := localModelsKey("space", e)
	if m != "local_models.set" || p["id"] != "llamacpp" || p["enabled"] != true || !strings.Contains(confirm, "trusts the service") {
		t.Fatalf("enable a candidate: %q %v %q", m, p, confirm)
	}
	e.Enabled = true
	m, p, confirm = localModelsKey("space", e)
	if m != "local_models.set" || p["enabled"] != false || confirm != "" {
		t.Fatalf("disable: %q %v %q", m, p, confirm)
	}
	m, p, _ = localModelsKey("L", e)
	if m != "local_models.set" || p["lean"] != false {
		t.Fatalf("lean toggle: %q %v", m, p)
	}
	m, p, confirm = localModelsKey("x", e)
	if m != "local_models.remove" || p["id"] != "llamacpp" || confirm == "" {
		t.Fatalf("remove: %q %v %q", m, p, confirm)
	}
	if m, _, _ = localModelsKey("d", e); m != "local_models.detect" {
		t.Fatalf("detect: %q", m)
	}
	if m, _, _ = localModelsKey("q", e); m != "" {
		t.Fatalf("an unknown key must do nothing: %q", m)
	}
}
