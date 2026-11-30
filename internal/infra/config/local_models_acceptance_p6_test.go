//go:build acceptance_p6

package config

import (
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

// Acceptance tests for docs/specs/local-agents.md §2 (piece P6). Do not edit.

func p6Block(name string) LocalModel {
	return LocalModel{
		Name:    name,
		BaseURL: "http://localhost:8080/v1",
		Models:  []LocalModelEntry{{ID: "Qwen3.6-35B-A3B-UD-Q4_K_M.gguf", Name: "Qwen3.6", Context: 114688, Output: 32768}},
	}
}

func TestP6LocalModelsForFirstRemoteWins(t *testing.T) {
	cfg := &Config{Remotes: []Remote{
		{Name: "a", Host: "gpu", LocalModels: []LocalModel{p6Block("first")}},
		{Name: "b", Host: "gpu", LocalModels: []LocalModel{p6Block("second")}},
		{Name: "c", Host: "other", LocalModels: []LocalModel{p6Block("other")}},
	}}
	got := cfg.LocalModelsFor("gpu")
	if len(got) != 1 || got[0].Name != "first" {
		t.Fatalf("LocalModelsFor(gpu) = %+v", got)
	}
	if got := cfg.LocalModelsFor("none"); len(got) != 0 {
		t.Fatalf("LocalModelsFor(none) = %+v", got)
	}
}

func TestP6MarshalServeConfigCarriesLocalModels(t *testing.T) {
	cfg := &Config{Remotes: []Remote{{Name: "a", Host: "gpu", LocalModels: []LocalModel{p6Block("p4")}}}}
	body, err := cfg.MarshalServeConfig("gpu")
	if err != nil {
		t.Fatal(err)
	}
	var serve ServeConfig
	if err := yaml.Unmarshal(body, &serve); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(serve.LocalModels, cfg.Remotes[0].LocalModels) {
		t.Fatalf("serve local_models = %+v\n%s", serve.LocalModels, body)
	}
	var back Config
	if err := yaml.Unmarshal(body, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(back.LocalModels, cfg.Remotes[0].LocalModels) {
		t.Fatalf("Config read back = %+v", back.LocalModels)
	}
}

func TestP6LocalModelDefaultsAndValidation(t *testing.T) {
	m := p6Block("p4")
	if !m.LeanOn() {
		t.Error("lean must default to on")
	}
	off := false
	m.Lean = &off
	if m.LeanOn() {
		t.Error("lean: false must turn it off")
	}
	if m.ProviderKey() != "aiman-p4" {
		t.Errorf("ProviderKey = %q", m.ProviderKey())
	}
	bad := []LocalModel{
		{Name: "Bad Name", BaseURL: "http://x/v1"},
		{Name: "ok", BaseURL: "ftp://x"},
		{Name: "", BaseURL: "http://x/v1"},
	}
	kept, errs := ValidateLocalModels(append([]LocalModel{p6Block("good")}, bad...))
	if len(kept) != 1 || kept[0].Name != "good" {
		t.Fatalf("kept = %+v", kept)
	}
	if len(errs) != len(bad) {
		t.Fatalf("errs = %v", errs)
	}
}
