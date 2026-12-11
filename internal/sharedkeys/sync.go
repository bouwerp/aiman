package sharedkeys

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// CredentialID is the id aiman gives the Anthropic key it imports into
// OpenCode, so a rotation can log out exactly that credential.
const CredentialID = "aiman-pi-anthropic" //nolint:gosec // G101: an id, not a secret

// CredentialLabel is how `opencode auth list` shows the imported key.
const CredentialLabel = "Pi (aiman)"

// Runner runs a command with stdin and returns its combined output.
type Runner interface {
	Run(ctx context.Context, stdin string, argv ...string) (string, error)
}

// Summary counts what Sync did. It never holds a key.
type Summary struct {
	Imported  int `json:"imported"`
	Unchanged int `json:"unchanged"`
	Skipped   int `json:"skipped"`
}

// LedgerPath is ~/.aiman/shared-keys.json.
func LedgerPath(home string) string {
	return filepath.Join(home, ".aiman", "shared-keys.json")
}

// PiAuthPath is Pi's credential store.
func PiAuthPath(home string) string {
	return filepath.Join(home, ".pi", "agent", "auth.json")
}

type ledgerEntry struct {
	ID     string `json:"id,omitempty"`
	SHA256 string `json:"sha256"`
}

// ledger keeps one map per target agent. Each sync rewrites the whole file,
// so every target is a field here or another sync would drop it.
type ledger struct {
	OpenCode map[string]ledgerEntry `json:"opencode,omitempty"`
	Freehand map[string]ledgerEntry `json:"freehand,omitempty"`
}

// Sync copies Pi's Anthropic API key into OpenCode's credential store. The
// ledger holds the key's sha256, so an unchanged key runs nothing. A changed
// key logs out the credential aiman imported before, then imports the new one
// through stdin. The key never goes on argv, into Summary, an error or a log;
// a failed import's output is dropped because it can echo stdin. No Pi auth
// file, or no Anthropic entry, is nothing to do; an entry that is not an API
// key (an OAuth login) is skipped.
func Sync(ctx context.Context, home string, run Runner) (Summary, error) {
	var sum Summary
	key, found, err := readPiAnthropic(home)
	if err != nil || !found {
		return sum, err
	}
	if key == "" {
		sum.Skipped++
		return sum, nil
	}
	led, err := loadLedger(home)
	if err != nil {
		return sum, err
	}
	digest := sha256.Sum256([]byte(key))
	hash := hex.EncodeToString(digest[:])
	prev, had := led.OpenCode["anthropic"]
	if had && prev.SHA256 == hash {
		sum.Unchanged++
		return sum, nil
	}
	if had && prev.ID != "" {
		// A credential the operator already removed fails to log out; the
		// import below still replaces it.
		_, _ = run.Run(ctx, "", "opencode", "auth", "logout", "anthropic", prev.ID, "--standalone")
	}
	body, err := json.Marshal([]map[string]any{{
		"id":            CredentialID,
		"integrationID": "anthropic",
		"label":         CredentialLabel,
		"active":        true,
		"value":         map[string]any{"type": "key", "key": key},
	}})
	if err != nil {
		return sum, errors.New("encode the OpenCode credential")
	}
	if _, err := run.Run(ctx, string(body), "opencode", "auth", "import", "--standalone"); err != nil {
		return sum, errors.New("opencode auth import failed")
	}
	if led.OpenCode == nil {
		led.OpenCode = map[string]ledgerEntry{}
	}
	led.OpenCode["anthropic"] = ledgerEntry{ID: CredentialID, SHA256: hash}
	if err := saveLedger(home, led); err != nil {
		return sum, err
	}
	sum.Imported++
	return sum, nil
}

// SyncFreehand copies Pi's Anthropic API key into FreeHand's store with
// `freehand login anthropic`, the key on stdin. The ledger's freehand entry
// holds the key's sha256, so an unchanged key runs nothing. A non-empty
// ANTHROPIC_API_KEY is what FreeHand uses then, so the sync is skipped. The
// key never goes on argv, into Summary, an error or a log; the login output is
// dropped because it can echo stdin. No Pi auth file, or no Anthropic entry,
// is nothing to do; an entry that is not an API key is skipped.
func SyncFreehand(ctx context.Context, home string, run Runner) (Summary, error) {
	var sum Summary
	if os.Getenv("ANTHROPIC_API_KEY") != "" {
		sum.Skipped++
		return sum, nil
	}
	key, found, err := readPiAnthropic(home)
	if err != nil || !found {
		return sum, err
	}
	if key == "" {
		sum.Skipped++
		return sum, nil
	}
	led, err := loadLedger(home)
	if err != nil {
		return sum, err
	}
	digest := sha256.Sum256([]byte(key))
	hash := hex.EncodeToString(digest[:])
	if prev, had := led.Freehand["anthropic"]; had && prev.SHA256 == hash {
		sum.Unchanged++
		return sum, nil
	}
	if _, err := run.Run(ctx, key+"\n", "freehand", "login", "anthropic"); err != nil {
		return sum, errors.New("freehand login anthropic failed")
	}
	if led.Freehand == nil {
		led.Freehand = map[string]ledgerEntry{}
	}
	led.Freehand["anthropic"] = ledgerEntry{SHA256: hash}
	if err := saveLedger(home, led); err != nil {
		return sum, err
	}
	sum.Imported++
	return sum, nil
}

// readPiAnthropic returns Pi's Anthropic API key. ok is false when there is no
// auth file or no Anthropic entry; an entry of another type is ok with an
// empty key. Errors never quote the file.
func readPiAnthropic(home string) (key string, found bool, err error) {
	raw, err := os.ReadFile(PiAuthPath(home))
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read Pi auth: %w", err)
	}
	var doc map[string]struct {
		Type string `json:"type"`
		Key  string `json:"key"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return "", false, errors.New("the Pi auth file is not valid JSON")
	}
	entry, found := doc["anthropic"]
	if !found {
		return "", false, nil
	}
	if entry.Type != "api_key" {
		return "", true, nil
	}
	return entry.Key, true, nil
}

func loadLedger(home string) (ledger, error) {
	var led ledger
	raw, err := os.ReadFile(LedgerPath(home))
	if os.IsNotExist(err) {
		return led, nil
	}
	if err != nil {
		return led, err
	}
	if err := json.Unmarshal(raw, &led); err != nil {
		return led, fmt.Errorf("%s: %w", LedgerPath(home), err)
	}
	return led, nil
}

func saveLedger(home string, led ledger) error {
	path := LedgerPath(home)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(led, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".shared-keys-*.json")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(raw, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// PiAnthropicKey returns Pi's Anthropic API key. ok is false when Pi has no
// Anthropic API key (no auth file, no entry, or an OAuth login). Errors never
// quote the file's contents.
func PiAnthropicKey(home string) (key string, ok bool, err error) {
	key, _, err = readPiAnthropic(home)
	if err != nil {
		return "", false, err
	}
	key = strings.TrimSpace(key)
	return key, key != "", nil
}
