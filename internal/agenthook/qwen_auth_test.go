package agenthook

import "testing"

func TestEnsureQwenAuthType(t *testing.T) {
	ours := func() map[string]any {
		return map[string]any{"modelProviders": map[string]any{"openai": []any{
			map[string]any{"id": "m", "description": "aiman:p4"},
		}}}
	}
	root := ours()
	if !ensureQwenAuthType(root) {
		t.Fatal("an aiman entry with no auth type must set it")
	}
	if got := root["security"].(map[string]any)["auth"].(map[string]any)["selectedType"]; got != "openai" {
		t.Fatalf("selectedType = %v", got)
	}
	if ensureQwenAuthType(root) {
		t.Fatal("a second run must not change")
	}

	root = ours()
	root["security"] = map[string]any{"auth": map[string]any{"selectedType": "qwen-oauth"}}
	if ensureQwenAuthType(root) {
		t.Fatal("an existing value must be kept")
	}
	if got := root["security"].(map[string]any)["auth"].(map[string]any)["selectedType"]; got != "qwen-oauth" {
		t.Fatalf("selectedType = %v", got)
	}

	user := map[string]any{"modelProviders": map[string]any{"openai": []any{map[string]any{"id": "u"}}}}
	if ensureQwenAuthType(user) {
		t.Fatal("only aiman entries set the auth type")
	}
	if _, has := user["security"]; has {
		t.Fatal("security must stay absent")
	}
}
