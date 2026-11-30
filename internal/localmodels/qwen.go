package localmodels

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
)

// QwenEntry is one model for ~/.qwen/settings.json modelProviders.openai.
type QwenEntry struct {
	ID, Name, BaseURL, EnvKey, Description string // Description = "aiman:" + block name
	ContextWindow                          int
}

const (
	qwenDescPrefix = "aiman:"
	// DefaultQwenEnvKey is the variable a block with no api_key_env names;
	// sessions set it to "none".
	DefaultQwenEnvKey = "AIMAN_LOCAL_KEY"
)

func (e QwenEntry) setting() map[string]any {
	m := map[string]any{
		"id":               e.ID,
		"baseUrl":          e.BaseURL,
		"envKey":           e.EnvKey,
		"description":      e.Description,
		"generationConfig": map[string]any{"contextWindowSize": e.ContextWindow},
	}
	if e.Name != "" {
		m["name"] = e.Name
	}
	return plain(m).(map[string]any)
}

func entryHash(v any) string {
	sum := sha256.Sum256(canonical(v))
	return hex.EncodeToString(sum[:])
}

// QwenSettings makes settings["modelProviders"]["openai"] hold entries. An
// entry whose description starts with "aiman:" is aiman's only when the
// ledger holds its id with the hash of its canonical JSON; those are replaced
// or removed to match entries. Any other entry with a wanted id wins and is
// reported. An aiman entry changed since aiman wrote it is kept and
// reported. Owned entries of a block the ledger lists as unavailable are
// kept. The ledger is updated in memory; the caller writes the file, then
// calls Ledger.Save.
func QwenSettings(entries []QwenEntry, settings map[string]any, ledger *Ledger) (changed bool, conflicts []string) {
	if settings == nil || ledger == nil {
		return false, []string{"qwen: no settings or ledger"}
	}
	providers := map[string]any{}
	if raw, ok := settings["modelProviders"]; ok && raw != nil {
		p, isMap := raw.(map[string]any)
		if !isMap {
			return false, []string{"qwen: modelProviders is not an object; local models not written"}
		}
		providers = p
	}
	var arr []any
	if raw, ok := providers["openai"]; ok && raw != nil {
		a, isArr := raw.([]any)
		if !isArr {
			return false, []string{"qwen: modelProviders.openai is not an array; local models not written"}
		}
		arr = a
	}

	want := map[string]QwenEntry{}
	for _, e := range entries {
		want[e.ID] = e
	}
	handled := map[string]bool{}
	seen := map[string]bool{}
	next := make([]any, 0, len(arr)+len(entries))
	for _, raw := range arr {
		m, ok := raw.(map[string]any)
		if !ok {
			next = append(next, raw)
			continue
		}
		id, _ := m["id"].(string)
		desc, _ := m["description"].(string)
		seen[id] = true
		aimanDesc := strings.HasPrefix(desc, qwenDescPrefix)
		hash, inLedger := ledger.Qwen[id]
		owned := aimanDesc && inLedger && entryHash(m) == hash
		drifted := aimanDesc && inLedger && !owned
		e, wanted := want[id]
		switch {
		case wanted && !handled[id] && owned:
			handled[id] = true
			s := e.setting()
			if h := entryHash(s); h != hash {
				changed = true
				ledger.setQwen(id, h)
			}
			next = append(next, s)
		case wanted && !handled[id]:
			handled[id] = true
			next = append(next, m)
			if drifted {
				conflicts = append(conflicts, fmt.Sprintf("qwen: model %s was edited after aiman wrote it; kept as is", id))
			} else {
				conflicts = append(conflicts, fmt.Sprintf("qwen: model %s is already in settings.json; %s not added", id, e.Description))
			}
		case owned && ledger.held(strings.TrimPrefix(desc, qwenDescPrefix)):
			next = append(next, m)
		case owned:
			changed = true
			ledger.dropQwen(id)
		case drifted:
			next = append(next, m)
			conflicts = append(conflicts, fmt.Sprintf("qwen: model %s was edited after aiman wrote it; kept as is", id))
		default:
			next = append(next, m)
		}
	}
	for _, e := range entries {
		if handled[e.ID] {
			continue
		}
		handled[e.ID] = true
		s := e.setting()
		next = append(next, s)
		ledger.setQwen(e.ID, entryHash(s))
		changed = true
	}
	for id := range ledger.Qwen {
		if !seen[id] && !handled[id] {
			ledger.dropQwen(id)
		}
	}
	if changed {
		providers["openai"] = next
		settings["modelProviders"] = providers
	}
	return changed, conflicts
}
