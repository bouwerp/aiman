//go:build lmux_q1

package config

import (
	"os"
	"testing"
)

// Acceptance tests for docs/specs/local-models-ux.md §1 (piece Q1). Do not edit.

func TestLMUXCanonicalBaseURL(t *testing.T) {
	ok := map[string]string{
		"http://LOCALHOST:8080/v1/":   "http://localhost:8080/v1",
		"https://gpu.lan:8443/v1":     "https://gpu.lan:8443/v1",
		"http://127.0.0.1:11434/v1//": "http://127.0.0.1:11434/v1",
	}
	for in, want := range ok {
		got, err := CanonicalBaseURL(in)
		if err != nil || got != want {
			t.Errorf("CanonicalBaseURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"ftp://x/v1", "http://u:p@x/v1", "http://x/v1?a=1", "http://x/v1#f", "", "not a url"} {
		if _, err := CanonicalBaseURL(bad); err == nil {
			t.Errorf("CanonicalBaseURL(%q) must fail", bad)
		}
	}
}

func TestLMUXValidKeyRef(t *testing.T) {
	for _, s := range []string{"OPENAI_API_KEY", "_X", "A1"} {
		if !ValidKeyRef(s) {
			t.Errorf("%q must be valid", s)
		}
	}
	for _, s := range []string{"", "lower", "1A", "A-B", "A B", "$HOME"} {
		if ValidKeyRef(s) {
			t.Errorf("%q must be invalid", s)
		}
	}
}

func TestLMUXHostFileRoundTrip(t *testing.T) {
	home := t.TempDir()
	if h, err := LoadHostLocalModels(home); err != nil || len(h.Endpoints) != 0 {
		t.Fatalf("missing file: %+v %v", h, err)
	}
	in := HostLocalModels{Rev: 3, Endpoints: []HostEndpoint{{
		ID: "llamacpp", Name: "P4s", BaseURL: "http://127.0.0.1:8080/v1", Kind: "llamacpp", Source: "detected",
		Enabled: true, Lean: true, Reachable: true,
		Observed: []LocalModelEntry{{ID: "q", Context: 114688}},
	}}, Suppressed: []string{"http://127.0.0.1:1234/v1"}}
	if err := SaveHostLocalModels(home, in); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(HostLocalModelsPath(home))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file: %v %v", err, st)
	}
	out, err := LoadHostLocalModels(home)
	if err != nil || out.Rev != 3 || len(out.Endpoints) != 1 || out.Endpoints[0].Observed[0].Context != 114688 || out.Suppressed[0] != "http://127.0.0.1:1234/v1" {
		t.Fatalf("round trip = %+v %v", out, err)
	}
}

func TestLMUXEndpointLocalModel(t *testing.T) {
	e := HostEndpoint{ID: "llamacpp", Name: "P4s", BaseURL: "http://127.0.0.1:8080/v1", Lean: false, KeyRef: "K",
		Observed: []LocalModelEntry{{ID: "obs"}}}
	m := e.LocalModel()
	if m.Name != "llamacpp" || m.ProviderKey() != "aiman-llamacpp" || m.BaseURL != e.BaseURL || m.APIKeyEnv != "K" || m.LeanOn() {
		t.Fatalf("LocalModel = %+v", m)
	}
	if len(m.Models) != 1 || m.Models[0].ID != "obs" {
		t.Fatalf("observed models must be used without an override: %+v", m.Models)
	}
	e.Models = []LocalModelEntry{{ID: "override"}}
	if m := e.LocalModel(); m.Models[0].ID != "override" {
		t.Fatalf("override must win: %+v", m.Models)
	}
}
