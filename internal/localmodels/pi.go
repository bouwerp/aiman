package localmodels

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const providerPrefix = "aiman-"

// PiModelsPath is Pi's custom provider file under home.
func PiModelsPath(home string) string {
	return filepath.Join(home, ".pi", "agent", "models.json")
}

// piProvider is the providers entry Pi reads for one block.
func piProvider(b block) map[string]any {
	apiKey := "none"
	if b.cfg.APIKeyEnv != "" {
		apiKey = "!printenv " + b.cfg.APIKeyEnv
	}
	models := make([]any, 0, len(b.models))
	for _, m := range b.models {
		models = append(models, map[string]any{
			"id":            m.ID,
			"name":          m.Name,
			"contextWindow": m.Context,
			"maxTokens":     m.Output,
		})
	}
	return map[string]any{
		"baseUrl": b.cfg.BaseURL,
		"api":     "openai-completions",
		"apiKey":  apiKey,
		"compat": map[string]any{
			"supportsDeveloperRole":   false,
			"supportsReasoningEffort": false,
		},
		"models": models,
	}
}

// writePi sets every aiman-* provider in Pi's models.json to want, keeping
// held keys as they are. It reports whether the file changed. Without ~/.pi
// nothing is written.
func writePi(home string, want map[string]map[string]any, held map[string]bool) (bool, error) {
	if _, err := os.Stat(filepath.Join(home, ".pi")); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	path := PiModelsPath(home)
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
		next, ok := setProviders(doc, want, held)
		if !ok {
			return nil, false, fmt.Errorf("%s: providers is not an object", path)
		}
		if !next {
			return nil, false, nil
		}
		data, err := encodeIndented(doc)
		changed = err == nil
		return data, changed, err
	})
	return changed, err
}

// setProviders replaces the aiman-* keys of doc["providers"] with want,
// leaving every other key and every held key alone. It reports whether doc
// changed, and false for ok when providers is not an object.
func setProviders(doc map[string]any, want map[string]map[string]any, held map[string]bool) (changed, ok bool) {
	prov := map[string]any{}
	if raw, has := doc["providers"]; has && raw != nil {
		p, isMap := raw.(map[string]any)
		if !isMap {
			return false, false
		}
		prov = p
	} else if len(want) == 0 {
		return false, true
	}
	for k := range prov {
		if strings.HasPrefix(k, providerPrefix) && want[k] == nil && !held[k] {
			delete(prov, k)
			changed = true
		}
	}
	for k, v := range want {
		pv := plain(v)
		if !bytes.Equal(canonical(prov[k]), canonical(pv)) {
			prov[k] = pv
			changed = true
		}
	}
	doc["providers"] = prov
	return changed, true
}

func piExists(home string) bool {
	_, err := os.Stat(filepath.Join(home, ".pi"))
	return err == nil
}
