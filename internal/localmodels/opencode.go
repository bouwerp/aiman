package localmodels

import (
	"bytes"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// OpenCodeProvidersPath is the file the OpenCode launcher reads.
func OpenCodeProvidersPath(home string) string {
	return filepath.Join(home, ".aiman", "opencode", "providers.json")
}

func openCodeProvider(b block) map[string]any {
	apiKey := "none"
	if b.cfg.APIKeyEnv != "" {
		apiKey = "{env:" + b.cfg.APIKeyEnv + "}"
	}
	models := map[string]any{}
	for _, m := range b.models {
		models[m.ID] = map[string]any{
			"name":  m.Name,
			"limit": map[string]any{"context": m.Context, "output": m.Output},
		}
	}
	return map[string]any{
		"package":  "@opencode/ai/providers/openai-compatible",
		"settings": map[string]any{"baseURL": b.cfg.BaseURL, "apiKey": apiKey},
		"models":   models,
	}
}

// writeOpenCode sets the aiman-* providers and the lean list in
// providers.json, keeping held keys and their lean membership. Mode 0600.
func writeOpenCode(home string, want map[string]map[string]any, lean map[string]bool, held map[string]bool) (bool, error) {
	path := OpenCodeProvidersPath(home)
	changed := false
	err := updateFile(path, func(old []byte, exists bool) ([]byte, bool, error) {
		changed = false
		if !exists && len(want) == 0 {
			return nil, false, nil
		}
		doc, err := decodeObject(old)
		if err != nil {
			return nil, false, fmt.Errorf("%s: %w", path, err)
		}
		provChanged, ok := setProviders(doc, want, held)
		if !ok {
			return nil, false, fmt.Errorf("%s: providers is not an object", path)
		}
		if _, has := doc["providers"]; !has {
			doc["providers"] = map[string]any{}
			provChanged = true
		}
		nextLean := leanList(doc["lean"], lean, held)
		leanChanged := !bytes.Equal(canonical(plain(nextLean)), canonical(doc["lean"]))
		doc["lean"] = nextLean
		if !provChanged && !leanChanged && exists {
			return nil, false, nil
		}
		data, err := encodeIndented(doc)
		changed = err == nil
		return data, changed, err
	})
	return changed, err
}

// leanList is the sorted lean list: wanted lean keys, held keys that were
// already lean, and any non-aiman entry already there.
func leanList(cur any, lean, held map[string]bool) []string {
	set := map[string]bool{}
	if arr, ok := cur.([]any); ok {
		for _, v := range arr {
			s, _ := v.(string)
			if s == "" {
				continue
			}
			if !strings.HasPrefix(s, providerPrefix) || held[s] {
				set[s] = true
			}
		}
	}
	for k, on := range lean {
		if on {
			set[k] = true
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
