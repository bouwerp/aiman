package agenthook

import (
	"os"
	"path/filepath"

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
		general, _ := root["general"].(map[string]any)
		v, has := general["enableAutoUpdate"]
		_, markerErr := os.Stat(owned)
		marked := markerErr == nil
		if opts.UpdateMode == "off" {
			if marked && has && v == false {
				delete(general, "enableAutoUpdate")
				if len(general) == 0 {
					delete(root, "general")
				}
				changed = true
			}
			dropOwned = marked
		} else if !has {
			if general == nil {
				general = map[string]any{}
				root["general"] = general
			}
			general["enableAutoUpdate"] = false
			changed = true
			wantOwned = true
		} else {
			wantOwned = marked && v == false
		}
		if opts.QwenLedger != nil {
			if c, _ := localmodels.QwenSettings(opts.QwenModels, root, opts.QwenLedger); c {
				changed = true
			}
		}
		return changed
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
