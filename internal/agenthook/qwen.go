package agenthook

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/bouwerp/aiman/internal/localmodels"
)

// qwenOwnedPath marks that aiman, not the user, set general.enableAutoUpdate.
func qwenOwnedPath(home string) string {
	return filepath.Join(home, ".aiman", "hooks", "qwen-update.owned")
}

// ensureQwen registers Qwen Code's hooks, the update guard and the local
// model entries in ~/.qwen/settings.json as one document, written once. The
// ledger is saved after the file.
func ensureQwen(home, command string, opts Options) (InstallResult, error) {
	dir := filepath.Join(home, ".qwen")
	if !isDir(dir) {
		return InstallResult{}, nil
	}
	owned := qwenOwnedPath(home)
	var ownedErr error
	wantOwned, dropOwned := false, false
	res, err := upsertJSONFile(filepath.Join(dir, "settings.json"), func(root map[string]any) bool {
		// A rerun after a lost race starts from scratch.
		wantOwned, dropOwned = false, false
		changed := upsertIdentityHooks(root, command)
		changed = upsertCompactHook(root, command) || changed
		changed = upsertTurnHooks(root, command) || changed
		changed = toggleMemoryHooks(root, home, MemoryVendorQwen, opts.MemoryHooks) || changed
		general, _ := root["general"].(map[string]any)
		v, has := general["enableAutoUpdate"]
		_, markerErr := os.Stat(owned)
		marked := markerErr == nil
		switch {
		case opts.UpdateMode == "off":
			if marked && has && v == false {
				delete(general, "enableAutoUpdate")
				if len(general) == 0 {
					delete(root, "general")
				}
				changed = true
			}
			dropOwned = marked
		case !has:
			if general == nil {
				general = map[string]any{}
				root["general"] = general
			}
			general["enableAutoUpdate"] = false
			changed = true
			wantOwned = true
		default:
			wantOwned = marked && v == false
		}
		if opts.QwenLedger != nil {
			if c, _ := localmodels.QwenSettings(opts.QwenModels, root, opts.QwenLedger); c {
				changed = true
			}
		}
		return ensureQwenAuthType(root) || changed
	})
	if err != nil {
		return res, err
	}
	if wantOwned {
		_, ownedErr = writeTextFile(owned, "aiman set general.enableAutoUpdate\n", 0o600)
	} else if dropOwned {
		if rerr := os.Remove(owned); rerr != nil && !os.IsNotExist(rerr) {
			ownedErr = rerr
		}
	}
	if opts.QwenLedger != nil {
		if serr := opts.QwenLedger.Save(home); serr != nil && ownedErr == nil {
			ownedErr = serr
		}
	}
	return res, ownedErr
}

// ensureQwenAuthType sets security.auth.selectedType to openai when the
// settings hold an aiman model entry and no auth type: Qwen does not start
// without one. An existing value is never changed.
func ensureQwenAuthType(root map[string]any) bool {
	providers, _ := root["modelProviders"].(map[string]any)
	entries, _ := providers["openai"].([]any)
	ours := false
	for _, e := range entries {
		m, _ := e.(map[string]any)
		if d, _ := m["description"].(string); strings.HasPrefix(d, "aiman:") {
			ours = true
			break
		}
	}
	if !ours {
		return false
	}
	security, _ := root["security"].(map[string]any)
	auth, _ := security["auth"].(map[string]any)
	if _, has := auth["selectedType"]; has {
		return false
	}
	if security == nil {
		security = map[string]any{}
		root["security"] = security
	}
	if auth == nil {
		auth = map[string]any{}
		security["auth"] = auth
	}
	auth["selectedType"] = "openai"
	return true
}
