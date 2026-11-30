//go:build acceptance_p2

package agenthook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/localmodels"
)

// Acceptance tests for docs/specs/local-agents.md §3 (piece P2). Do not edit.

func p2Home(t *testing.T, settings string) string {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".qwen"), 0o700); err != nil {
		t.Fatal(err)
	}
	if settings != "" {
		if err := os.WriteFile(filepath.Join(home, ".qwen", "settings.json"), []byte(settings), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home
}

func p2Settings(t *testing.T, home string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(home, ".qwen", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func p2HookCommands(t *testing.T, settings map[string]any, event string) []string {
	t.Helper()
	hooks, _ := settings["hooks"].(map[string]any)
	groups, _ := hooks[event].([]any)
	var out []string
	for _, g := range groups {
		gm, _ := g.(map[string]any)
		inner, _ := gm["hooks"].([]any)
		for _, h := range inner {
			hm, _ := h.(map[string]any)
			if c, ok := hm["command"].(string); ok {
				out = append(out, c)
			}
		}
	}
	return out
}

func TestP2QwenHooksRegistered(t *testing.T) {
	home := p2Home(t, `{"model":{"name":"x"}}`)
	if _, err := EnsureOnHostWith(home, Options{}); err != nil {
		t.Fatal(err)
	}
	s := p2Settings(t, home)
	for _, ev := range []string{"SessionStart", "SessionEnd", "Notification", "Stop", "UserPromptSubmit", "PreCompact"} {
		cmds := p2HookCommands(t, s, ev)
		found := false
		for _, c := range cmds {
			if strings.Contains(c, Marker) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: reporter not registered: %v", ev, cmds)
		}
	}
	if m, _ := s["model"].(map[string]any); m["name"] != "x" {
		t.Errorf("unrelated settings lost: %v", s["model"])
	}
	// Idempotent.
	res, err := EnsureOnHostWith(home, Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		if strings.HasSuffix(r.Path, filepath.Join(".qwen", "settings.json")) && r.Action != ActionCurrent {
			t.Errorf("second run changed qwen settings: %+v", r)
		}
	}
}

func TestP2NoQwenDirNoSettings(t *testing.T) {
	home := t.TempDir()
	if _, err := EnsureOnHostWith(home, Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".qwen")); !os.IsNotExist(err) {
		t.Fatalf("~/.qwen must not be created: %v", err)
	}
}

func p2AutoUpdate(s map[string]any) (any, bool) {
	g, _ := s["general"].(map[string]any)
	v, ok := g["enableAutoUpdate"]
	return v, ok
}

func TestP2QwenUpdateGuardOwned(t *testing.T) {
	home := p2Home(t, `{}`)
	owned := filepath.Join(home, ".aiman", "hooks", "qwen-update.owned")
	if _, err := EnsureOnHostWith(home, Options{UpdateMode: "auto"}); err != nil {
		t.Fatal(err)
	}
	if v, ok := p2AutoUpdate(p2Settings(t, home)); !ok || v != false {
		t.Fatalf("enableAutoUpdate = %v %v", v, ok)
	}
	if _, err := os.Stat(owned); err != nil {
		t.Fatalf("owned marker: %v", err)
	}
	if _, err := EnsureOnHostWith(home, Options{UpdateMode: "off"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := p2AutoUpdate(p2Settings(t, home)); ok {
		t.Fatal("mode off must remove the key aiman owns")
	}
	if _, err := os.Stat(owned); !os.IsNotExist(err) {
		t.Fatalf("owned marker must go: %v", err)
	}
}

func TestP2QwenUpdateGuardKeepsUserValue(t *testing.T) {
	home := p2Home(t, `{"general":{"enableAutoUpdate":true}}`)
	if _, err := EnsureOnHostWith(home, Options{UpdateMode: "auto"}); err != nil {
		t.Fatal(err)
	}
	if v, _ := p2AutoUpdate(p2Settings(t, home)); v != true {
		t.Fatalf("a user value must be kept: %v", v)
	}
	home = p2Home(t, `{"general":{"enableAutoUpdate":false}}`)
	if _, err := EnsureOnHostWith(home, Options{UpdateMode: "off"}); err != nil {
		t.Fatal(err)
	}
	if v, ok := p2AutoUpdate(p2Settings(t, home)); !ok || v != false {
		t.Fatalf("a user false must be kept with mode off: %v %v", v, ok)
	}
}

func TestP2QwenModelsInSameTransaction(t *testing.T) {
	home := p2Home(t, `{"modelProviders":{"openai":[{"id":"user-model"}]}}`)
	ledger, err := localmodels.LoadLedger(home)
	if err != nil {
		t.Fatal(err)
	}
	entry := localmodels.QwenEntry{ID: "Qwen3.6-35B", Name: "Qwen3.6", BaseURL: "http://localhost:8080/v1", EnvKey: "AIMAN_LOCAL_KEY", Description: "aiman:p4", ContextWindow: 114688}
	if _, err := EnsureOnHostWith(home, Options{UpdateMode: "auto", QwenModels: []localmodels.QwenEntry{entry}, QwenLedger: ledger}); err != nil {
		t.Fatal(err)
	}
	s := p2Settings(t, home)
	mp, _ := s["modelProviders"].(map[string]any)
	arr, _ := mp["openai"].([]any)
	ids := map[string]bool{}
	for _, e := range arr {
		ids[e.(map[string]any)["id"].(string)] = true
	}
	if !ids["user-model"] || !ids["Qwen3.6-35B"] {
		t.Fatalf("modelProviders.openai ids = %v", ids)
	}
	if len(p2HookCommands(t, s, "Stop")) == 0 {
		t.Fatal("hooks missing after the models write")
	}
	if _, err := os.Stat(filepath.Join(home, ".aiman", "local-models.json")); err != nil {
		t.Fatalf("ledger not saved: %v", err)
	}
}
