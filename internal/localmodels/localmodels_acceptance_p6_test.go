//go:build acceptance_p6

package localmodels

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/config"
)

// Acceptance tests for docs/specs/local-agents.md §2 (piece P6). Do not edit.

const p6Model = "Qwen3.6-35B-A3B-UD-Q4_K_M.gguf"

func p6Block(name string) config.LocalModel {
	return config.LocalModel{
		Name:    name,
		BaseURL: "http://localhost:8080/v1",
		Models:  []config.LocalModelEntry{{ID: p6Model, Name: "Qwen3.6", Context: 114688, Output: 32768}},
	}
}

func p6Home(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".pi", "agent"), 0o700); err != nil {
		t.Fatal(err)
	}
	user := `{"providers":{"llamacpp":{"baseUrl":"http://localhost:8080/v1","api":"openai-completions","apiKey":"none","models":[{"id":"x"}]}}}`
	if err := os.WriteFile(filepath.Join(home, ".pi", "agent", "models.json"), []byte(user), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func p6ReadJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return m
}

func p6Providers(t *testing.T, path string) map[string]any {
	t.Helper()
	p, _ := p6ReadJSON(t, path)["providers"].(map[string]any)
	return p
}

func noDiscover(context.Context, config.LocalModel) ([]config.LocalModelEntry, error) {
	return nil, errors.New("discovery must not run for a block with models")
}

func TestP6PiProviderWrittenUserKeyKept(t *testing.T) {
	home := p6Home(t)
	res, err := Apply(context.Background(), []config.LocalModel{p6Block("p4")}, Options{Home: home, Discover: noDiscover})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Pi) != 1 || res.Pi[0] != "aiman-p4" {
		t.Fatalf("res.Pi = %v", res.Pi)
	}
	prov := p6Providers(t, filepath.Join(home, ".pi", "agent", "models.json"))
	if _, ok := prov["llamacpp"]; !ok {
		t.Fatal("the user's llamacpp provider was removed")
	}
	p, ok := prov["aiman-p4"].(map[string]any)
	if !ok {
		t.Fatalf("aiman-p4 missing: %v", prov)
	}
	if p["baseUrl"] != "http://localhost:8080/v1" || p["api"] != "openai-completions" || p["apiKey"] != "none" {
		t.Errorf("aiman-p4 = %v", p)
	}
	compat, _ := p["compat"].(map[string]any)
	if compat["supportsDeveloperRole"] != false || compat["supportsReasoningEffort"] != false {
		t.Errorf("compat = %v", compat)
	}
	models, _ := p["models"].([]any)
	if len(models) != 1 {
		t.Fatalf("models = %v", models)
	}
	m := models[0].(map[string]any)
	if m["id"] != p6Model || m["contextWindow"] != float64(114688) || m["maxTokens"] != float64(32768) {
		t.Errorf("model = %v", m)
	}
}

func TestP6PiAPIKeyEnv(t *testing.T) {
	home := p6Home(t)
	b := p6Block("p4")
	b.APIKeyEnv = "P4_KEY"
	if _, err := Apply(context.Background(), []config.LocalModel{b}, Options{Home: home, Discover: noDiscover}); err != nil {
		t.Fatal(err)
	}
	p := p6Providers(t, filepath.Join(home, ".pi", "agent", "models.json"))["aiman-p4"].(map[string]any)
	if p["apiKey"] != "!printenv P4_KEY" {
		t.Errorf("apiKey = %v", p["apiKey"])
	}
}

func TestP6NoPiDirNoPiFile(t *testing.T) {
	home := t.TempDir()
	if _, err := Apply(context.Background(), []config.LocalModel{p6Block("p4")}, Options{Home: home, Discover: noDiscover}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".pi")); !os.IsNotExist(err) {
		t.Fatalf("~/.pi must not be created: %v", err)
	}
}

func TestP6OpenCodeProvidersFile(t *testing.T) {
	home := p6Home(t)
	off := false
	quiet := p6Block("cloudy")
	quiet.Lean = &off
	quiet.APIKeyEnv = "CLOUDY_KEY"
	res, err := Apply(context.Background(), []config.LocalModel{p6Block("p4"), quiet}, Options{Home: home, Discover: noDiscover})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.OpenCode) != 2 {
		t.Fatalf("res.OpenCode = %v", res.OpenCode)
	}
	path := filepath.Join(home, ".aiman", "opencode", "providers.json")
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", st.Mode().Perm())
	}
	doc := p6ReadJSON(t, path)
	prov := doc["providers"].(map[string]any)
	p := prov["aiman-p4"].(map[string]any)
	if p["package"] != "@opencode/ai/providers/openai-compatible" {
		t.Errorf("package = %v", p["package"])
	}
	s := p["settings"].(map[string]any)
	if s["baseURL"] != "http://localhost:8080/v1" || s["apiKey"] != "none" {
		t.Errorf("settings = %v", s)
	}
	limit := p["models"].(map[string]any)[p6Model].(map[string]any)["limit"].(map[string]any)
	if limit["context"] != float64(114688) || limit["output"] != float64(32768) {
		t.Errorf("limit = %v", limit)
	}
	if prov["aiman-cloudy"].(map[string]any)["settings"].(map[string]any)["apiKey"] != "{env:CLOUDY_KEY}" {
		t.Errorf("cloudy apiKey = %v", prov["aiman-cloudy"])
	}
	lean, _ := doc["lean"].([]any)
	if len(lean) != 1 || lean[0] != "aiman-p4" {
		t.Errorf("lean = %v", lean)
	}
}

func TestP6AbsentBlockRemovesOnlyOwned(t *testing.T) {
	home := p6Home(t)
	if _, err := Apply(context.Background(), []config.LocalModel{p6Block("p4")}, Options{Home: home, Discover: noDiscover}); err != nil {
		t.Fatal(err)
	}
	res, err := Apply(context.Background(), nil, Options{Home: home, Discover: noDiscover})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Qwen) != 0 {
		t.Fatalf("res.Qwen = %v", res.Qwen)
	}
	prov := p6Providers(t, filepath.Join(home, ".pi", "agent", "models.json"))
	if _, ok := prov["aiman-p4"]; ok {
		t.Error("aiman-p4 must be removed from Pi")
	}
	if _, ok := prov["llamacpp"]; !ok {
		t.Error("the user's llamacpp provider was removed")
	}
	oc := filepath.Join(home, ".aiman", "opencode", "providers.json")
	if _, err := os.Stat(oc); err == nil {
		if p := p6Providers(t, oc); len(p) != 0 {
			t.Errorf("OpenCode providers left: %v", p)
		}
	}
}

func TestP6DiscoveryFailureKeepsLastGood(t *testing.T) {
	home := p6Home(t)
	b := p6Block("p4")
	b.Models = nil
	ok := func(context.Context, config.LocalModel) ([]config.LocalModelEntry, error) {
		return []config.LocalModelEntry{{ID: p6Model, Context: 114688}}, nil
	}
	fail := func(context.Context, config.LocalModel) ([]config.LocalModelEntry, error) {
		return nil, errors.New("connection refused")
	}

	// No last good list: unavailable, nothing written.
	res, err := Apply(context.Background(), []config.LocalModel{b}, Options{Home: home, Discover: fail})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Unavailable) != 1 || res.Unavailable[0] != "p4" {
		t.Fatalf("Unavailable = %v", res.Unavailable)
	}
	if _, has := p6Providers(t, filepath.Join(home, ".pi", "agent", "models.json"))["aiman-p4"]; has {
		t.Fatal("an unavailable block must write nothing")
	}

	if _, err := Apply(context.Background(), []config.LocalModel{b}, Options{Home: home, Discover: ok}); err != nil {
		t.Fatal(err)
	}
	// A later failure keeps what the last good discovery wrote.
	res, err = Apply(context.Background(), []config.LocalModel{b}, Options{Home: home, Discover: fail})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Unavailable) != 0 {
		t.Fatalf("a last good list exists, Unavailable = %v", res.Unavailable)
	}
	p, has := p6Providers(t, filepath.Join(home, ".pi", "agent", "models.json"))["aiman-p4"].(map[string]any)
	if !has {
		t.Fatal("a failed probe must not delete")
	}
	if m := p["models"].([]any)[0].(map[string]any); m["id"] != p6Model {
		t.Errorf("model = %v", m)
	}
	// An empty answer counts as a failure too.
	empty := func(context.Context, config.LocalModel) ([]config.LocalModelEntry, error) { return nil, nil }
	if _, err := Apply(context.Background(), []config.LocalModel{b}, Options{Home: home, Discover: empty}); err != nil {
		t.Fatal(err)
	}
	if _, has := p6Providers(t, filepath.Join(home, ".pi", "agent", "models.json"))["aiman-p4"]; !has {
		t.Fatal("an empty probe must not delete")
	}
}

func TestP6QwenEntriesAndConflicts(t *testing.T) {
	home := p6Home(t)
	a := p6Block("p4")
	b := p6Block("other")
	b.Models = append(b.Models, config.LocalModelEntry{ID: "unique-model"})
	b.APIKeyEnv = "OTHER_KEY"
	res, err := Apply(context.Background(), []config.LocalModel{a, b}, Options{Home: home, Discover: noDiscover})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Conflicts) == 0 {
		t.Fatal("a model id shared by two blocks must be a conflict")
	}
	if len(res.Qwen) != 1 {
		t.Fatalf("Qwen = %+v", res.Qwen)
	}
	q := res.Qwen[0]
	if q.ID != "unique-model" || q.EnvKey != "OTHER_KEY" || q.Description != "aiman:other" || q.BaseURL != "http://localhost:8080/v1" {
		t.Errorf("entry = %+v", q)
	}
	if q.ContextWindow != 32768 {
		t.Errorf("default context = %d, want 32768", q.ContextWindow)
	}
	res, _ = Apply(context.Background(), []config.LocalModel{a}, Options{Home: home, Discover: noDiscover})
	if len(res.Qwen) != 1 || res.Qwen[0].EnvKey != "AIMAN_LOCAL_KEY" {
		t.Errorf("no api_key_env must give AIMAN_LOCAL_KEY: %+v", res.Qwen)
	}
}

func qwenDoc(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func openaiEntries(settings map[string]any) []map[string]any {
	mp, _ := settings["modelProviders"].(map[string]any)
	arr, _ := mp["openai"].([]any)
	var out []map[string]any
	for _, e := range arr {
		out = append(out, e.(map[string]any))
	}
	return out
}

func TestP6QwenSettingsOwnership(t *testing.T) {
	home := t.TempDir()
	ledger, err := LoadLedger(home)
	if err != nil {
		t.Fatal(err)
	}
	entry := QwenEntry{ID: p6Model, Name: "Qwen3.6", BaseURL: "http://localhost:8080/v1", EnvKey: "AIMAN_LOCAL_KEY", Description: "aiman:p4", ContextWindow: 114688}

	// A user entry with the same id wins.
	settings := qwenDoc(t, `{"modelProviders":{"openai":[{"id":"`+p6Model+`","baseUrl":"http://elsewhere/v1"}]},"other":1}`)
	changed, conflicts := QwenSettings([]QwenEntry{entry}, settings, ledger)
	if changed || len(conflicts) == 0 {
		t.Fatalf("user id must win: changed=%v conflicts=%v", changed, conflicts)
	}
	if got := openaiEntries(settings); len(got) != 1 || got[0]["baseUrl"] != "http://elsewhere/v1" {
		t.Fatalf("user entry changed: %v", got)
	}

	// Fresh settings: the entry is added and owned.
	settings = qwenDoc(t, `{"other":1}`)
	changed, _ = QwenSettings([]QwenEntry{entry}, settings, ledger)
	if !changed {
		t.Fatal("first write must change")
	}
	got := openaiEntries(settings)
	if len(got) != 1 || got[0]["id"] != p6Model || got[0]["envKey"] != "AIMAN_LOCAL_KEY" || got[0]["description"] != "aiman:p4" {
		t.Fatalf("entry = %v", got)
	}
	gc, _ := got[0]["generationConfig"].(map[string]any)
	if gc["contextWindowSize"] != float64(114688) && gc["contextWindowSize"] != 114688 {
		t.Errorf("generationConfig = %v", gc)
	}
	if settings["other"] == nil {
		t.Error("an unrelated key was dropped")
	}
	if err := ledger.Save(home); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(filepath.Join(home, ".aiman", "local-models.json"))
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("ledger: %v %v", err, st)
	}

	// Equal desired state: no change.
	if changed, _ := QwenSettings([]QwenEntry{entry}, settings, ledger); changed {
		t.Error("an equal entry must not change")
	}

	// Drift: the user edited the owned entry; it is kept and reported.
	openaiEntries(settings)[0]["name"] = "my edit"
	entry2 := entry
	entry2.ContextWindow = 65536
	changed, conflicts = QwenSettings([]QwenEntry{entry2}, settings, ledger)
	if changed || len(conflicts) == 0 {
		t.Fatalf("drift must be kept and reported: changed=%v conflicts=%v", changed, conflicts)
	}
	if openaiEntries(settings)[0]["name"] != "my edit" {
		t.Fatal("drifted entry was overwritten")
	}
}

func TestP6QwenSettingsRemovesOwned(t *testing.T) {
	home := t.TempDir()
	ledger, _ := LoadLedger(home)
	entry := QwenEntry{ID: "m1", BaseURL: "http://localhost:8080/v1", EnvKey: "AIMAN_LOCAL_KEY", Description: "aiman:p4", ContextWindow: 32768}
	settings := qwenDoc(t, `{"modelProviders":{"openai":[{"id":"user-model"}]}}`)
	QwenSettings([]QwenEntry{entry}, settings, ledger)
	changed, _ := QwenSettings(nil, settings, ledger)
	if !changed {
		t.Fatal("removing an owned entry must change")
	}
	got := openaiEntries(settings)
	if len(got) != 1 || got[0]["id"] != "user-model" {
		t.Fatalf("entries = %v", got)
	}
}

func TestP6DiscoverHTTP(t *testing.T) {
	var auth string
	models := `{"data":[{"id":"only-model"}]}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/v1/models":
			_, _ = w.Write([]byte(models))
		case "/props":
			_, _ = w.Write([]byte(`{"default_generation_settings":{"n_ctx":114688}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("P6_TEST_KEY", "secret-value")
	b := config.LocalModel{Name: "p4", BaseURL: srv.URL + "/v1", APIKeyEnv: "P6_TEST_KEY"}
	got, err := Discover(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "only-model" || got[0].Context != 114688 {
		t.Fatalf("one model = %+v", got)
	}
	if auth != "Bearer secret-value" {
		t.Errorf("Authorization = %q", auth)
	}
	models = `{"data":[{"id":"a"},{"id":"b"}]}`
	got, err = Discover(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("two models = %+v", got)
	}
	for _, m := range got {
		if m.Context == 114688 {
			t.Errorf("n_ctx must not apply when the server lists two models: %+v", m)
		}
	}
	if _, err := Discover(context.Background(), config.LocalModel{Name: "x", BaseURL: "http://127.0.0.1:1/v1"}); err == nil {
		t.Error("an unreachable server must be an error")
	}
}
