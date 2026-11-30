package localmodels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/config"
)

func testBlock(name string) config.LocalModel {
	return config.LocalModel{Name: name, BaseURL: "http://localhost:8080/v1", Models: []config.LocalModelEntry{{ID: "m-" + name}}}
}

func quiet(string, ...any) {}

func TestUpdateFileRetriesOnceThenGivesUp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "f.json")
	if err := os.WriteFile(path, []byte("a"), 0o600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	err := updateFile(path, func(old []byte, _ bool) ([]byte, bool, error) {
		calls++
		if calls == 1 {
			// Someone else writes between our read and our rename.
			if err := os.WriteFile(path, []byte("b"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		return append(old, '!'), true, nil
	})
	if err != nil || calls != 2 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
	if got, _ := os.ReadFile(path); string(got) != "b!" {
		t.Fatalf("file = %q", got)
	}

	calls = 0
	err = updateFile(path, func(old []byte, _ bool) ([]byte, bool, error) {
		calls++
		if err := os.WriteFile(path, []byte(fmt.Sprint(calls)), 0o600); err != nil {
			t.Fatal(err)
		}
		return []byte("mine"), true, nil
	})
	if err == nil || calls != 2 {
		t.Fatalf("a file that keeps changing must give up: err=%v calls=%d", err, calls)
	}
	if got, _ := os.ReadFile(path); string(got) != "2" {
		t.Fatalf("file = %q", got)
	}
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".f.json.tmp-*"))
	if len(left) != 0 {
		t.Fatalf("temp files left: %v", left)
	}
}

func TestApplySecondRunChangesNothing(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".pi"), 0o700); err != nil {
		t.Fatal(err)
	}
	blocks := []config.LocalModel{testBlock("a")}
	res, err := Apply(context.Background(), blocks, Options{Home: home, Log: quiet})
	if err != nil || !res.Changed {
		t.Fatalf("first run: %+v %v", res, err)
	}
	res, err = Apply(context.Background(), blocks, Options{Home: home, Log: quiet})
	if err != nil || res.Changed {
		t.Fatalf("second run must not write: %+v %v", res, err)
	}
	if len(res.Pi) != 1 || len(res.OpenCode) != 1 {
		t.Fatalf("keys = %+v", res)
	}
}

func TestApplyKeepsOtherAimanKeyOfUnavailableBlock(t *testing.T) {
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".pi"), 0o700); err != nil {
		t.Fatal(err)
	}
	b := testBlock("gone")
	if _, err := Apply(context.Background(), []config.LocalModel{b}, Options{Home: home, Log: quiet}); err != nil {
		t.Fatal(err)
	}
	// The block switches to discovery against a dead server with no last
	// good list: its keys stay where they are.
	b.Models = nil
	fail := func(context.Context, config.LocalModel) ([]config.LocalModelEntry, error) {
		return nil, errors.New("down")
	}
	res, err := Apply(context.Background(), []config.LocalModel{b}, Options{Home: home, Discover: fail, Log: quiet})
	if err != nil || len(res.Unavailable) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	var pi map[string]map[string]any
	raw, _ := os.ReadFile(PiModelsPath(home))
	_ = json.Unmarshal(raw, &pi)
	if _, ok := pi["providers"]["aiman-gone"]; !ok {
		t.Fatal("an unavailable block's Pi key was removed")
	}
	raw, _ = os.ReadFile(OpenCodeProvidersPath(home))
	var oc struct {
		Providers map[string]any `json:"providers"`
		Lean      []string       `json:"lean"`
	}
	_ = json.Unmarshal(raw, &oc)
	if _, ok := oc.Providers["aiman-gone"]; !ok || len(oc.Lean) != 1 {
		t.Fatalf("an unavailable block's OpenCode entry was changed: %s", raw)
	}
	l, _ := LoadLedger(home)
	if len(l.Unavailable) != 1 || l.Unavailable[0] != "gone" {
		t.Fatalf("ledger unavailable = %v", l.Unavailable)
	}
}

func TestQwenSettingsKeepsHeldBlock(t *testing.T) {
	ledger, _ := LoadLedger(t.TempDir())
	e := QwenEntry{ID: "m1", BaseURL: "http://x/v1", EnvKey: DefaultQwenEnvKey, Description: "aiman:p4", ContextWindow: DefaultContext}
	settings := map[string]any{}
	QwenSettings([]QwenEntry{e}, settings, ledger)
	ledger.setUnavailable([]string{"p4"})
	if changed, _ := QwenSettings(nil, settings, ledger); changed {
		t.Fatal("an unavailable block's owned entry must stay")
	}
	ledger.setUnavailable(nil)
	if changed, _ := QwenSettings(nil, settings, ledger); !changed {
		t.Fatal("once available again, an entry no block lists goes")
	}
	if len(ledger.Qwen) != 0 {
		t.Fatalf("ledger = %v", ledger.Qwen)
	}
}

func TestQwenSettingsRefusesBadShape(t *testing.T) {
	ledger, _ := LoadLedger(t.TempDir())
	settings := map[string]any{"modelProviders": map[string]any{"openai": "nope"}}
	changed, conflicts := QwenSettings([]QwenEntry{{ID: "m"}}, settings, ledger)
	if changed || len(conflicts) != 1 || settings["modelProviders"].(map[string]any)["openai"] != "nope" {
		t.Fatalf("changed=%v conflicts=%v", changed, conflicts)
	}
}

func TestDiscoverErrorNeverHoldsKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, r.Header.Get("Authorization"), http.StatusUnauthorized)
	}))
	defer srv.Close()
	t.Setenv("LM_SECRET", "s3cr3t-value")
	var logged strings.Builder
	home := t.TempDir()
	b := config.LocalModel{Name: "p4", BaseURL: srv.URL + "/v1", APIKeyEnv: "LM_SECRET"}
	_, err := Discover(context.Background(), b)
	if err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Fatalf("err = %v", err)
	}
	res, err := Apply(context.Background(), []config.LocalModel{b}, Options{Home: home, Log: func(f string, a ...any) { fmt.Fprintf(&logged, f, a...) }})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logged.String(), "s3cr3t") || strings.Contains(fmt.Sprint(res), "s3cr3t") {
		t.Fatalf("key leaked: %s %+v", logged.String(), res)
	}
}

func TestLedgerSaveMergesConcurrentChange(t *testing.T) {
	home := t.TempDir()
	a, _ := LoadLedger(home)
	b, _ := LoadLedger(home)
	a.setQwen("x", "hx")
	b.setDiscovered("blk", []config.LocalModelEntry{{ID: "m"}})
	if err := a.Save(home); err != nil {
		t.Fatal(err)
	}
	if err := b.Save(home); err != nil {
		t.Fatal(err)
	}
	got, _ := LoadLedger(home)
	if got.Qwen["x"] != "hx" || len(got.Discovered["blk"]) != 1 {
		t.Fatalf("ledger = %+v", got)
	}
}
