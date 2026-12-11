package engine

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Host login mirror (docs/specs/shared-memory.md 15.2): the engine gets a
// copy of each host CLI's current access token, never a refresh token, so
// the host CLI stays the only refresher of its own login.
const (
	MirrorClaudeDir       = "claude" // copy: claude/.credentials.json
	MirrorCodexDir        = "codex"  // copy: codex/auth.json
	MirrorXAIDir          = "xai"    // copy: xai/XAIStoreFile
	XAIStoreFile          = "xai_oauth.json"
	XAIPlaceholderRefresh = "aiman-mirror-no-refresh"

	claudeCredFile = ".credentials.json"
	codexAuthFile  = "auth.json"
	xaiEntryPrefix = "https://auth.x.ai::"
	maxLoginFile   = 1 << 20
)

// MirrorState is one provider's host login as the last pass saw it.
type MirrorState struct {
	Provider  string    // ProviderClaudeCode, ProviderCodex or ProviderXAI
	Present   bool      // the host file holds a usable login shape
	ExpiresAt time.Time // zero when the token carries no expiry
	Expired   bool      // !ExpiresAt.IsZero() && !ExpiresAt.After(now)
	Written   bool      // this pass wrote the copy
	Error     string    // a parse or write failure; never file content
}

// MirrorResult holds the states for claude-code, openai-codex and xai-oauth.
type MirrorResult struct{ Providers []MirrorState }

// For is provider's state, a zero state with Provider set when absent.
func (r MirrorResult) For(provider string) MirrorState {
	for _, s := range r.Providers {
		if s.Provider == provider {
			return s
		}
	}
	return MirrorState{Provider: provider}
}

// mirrorSource is one host login: where it lives and how to read it.
type mirrorSource struct {
	provider string
	src      string // relative to home
	dir      string // the copy's directory in the engine dir
	file     string // the copy's name
	parse    func(raw []byte) (copyDoc any, exp time.Time, ok bool, err error)
}

var mirrorSources = []mirrorSource{
	{ProviderClaudeCode, filepath.Join(".claude", claudeCredFile), MirrorClaudeDir, claudeCredFile, parseClaudeLogin},
	{ProviderCodex, filepath.Join(".codex", codexAuthFile), MirrorCodexDir, codexAuthFile, parseCodexLogin},
	{ProviderXAI, filepath.Join(".grok", "auth.json"), MirrorXAIDir, XAIStoreFile, parseXAILogin},
}

// Mirror reads the three host logins under home, read-only, and keeps a
// copy in dir for each provider named in write. It errors only for a
// relative dir or a dir it cannot create; per-provider failures go in Error.
func Mirror(home, dir string, now time.Time, write ...string) (MirrorResult, error) {
	if err := ensureDir(dir); err != nil {
		return MirrorResult{}, err
	}
	var res MirrorResult
	for _, s := range mirrorSources {
		res.Providers = append(res.Providers, mirrorOne(home, dir, now, s, slices.Contains(write, s.provider)))
	}
	return res, nil
}

// ReadHostLogins reports the three host logins as Mirror would, without
// touching the engine dir.
func ReadHostLogins(home string, now time.Time) MirrorResult {
	var res MirrorResult
	for _, s := range mirrorSources {
		st := MirrorState{Provider: s.provider}
		readLogin(home, s, now, &st)
		res.Providers = append(res.Providers, st)
	}
	return res
}

func mirrorOne(home, dir string, now time.Time, s mirrorSource, write bool) MirrorState {
	st := MirrorState{Provider: s.provider}
	copyDoc, ok := readLogin(home, s, now, &st)
	copyDir := filepath.Join(dir, s.dir)
	if !write || !ok || st.Expired {
		if err := removeCopy(copyDir, s.file); err != nil && st.Error == "" {
			st.Error = err.Error()
		}
		return st
	}
	data, err := json.Marshal(copyDoc) // map keys marshal sorted
	if err != nil {
		st.Error = "encode the " + s.provider + " copy"
		return st
	}
	written, err := writeIfChanged(copyDir, s.file, data)
	if err != nil {
		st.Error = err.Error()
		return st
	}
	st.Written = written
	return st
}

// readLogin parses the host file into the copy's document and fills st.
func readLogin(home string, s mirrorSource, now time.Time, st *MirrorState) (any, bool) {
	shown := filepath.Join("~", s.src)
	f, err := os.Open(filepath.Join(home, s.src)) //nolint:gosec // G304: a fixed login path under the host's home, opened read-only
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			st.Error = "read " + shown + ": " + errReason(err)
		}
		return nil, false
	}
	defer func() { _ = f.Close() }()
	raw, err := io.ReadAll(io.LimitReader(f, maxLoginFile+1))
	if err != nil {
		st.Error = "read " + shown + ": " + errReason(err)
		return nil, false
	}
	if len(raw) > maxLoginFile {
		st.Error = "read " + shown + ": file too large"
		return nil, false
	}
	doc, exp, ok, err := s.parse(raw)
	if err != nil {
		st.Error = "parse " + shown + ": " + err.Error()
		return nil, false
	}
	if !ok {
		return nil, false
	}
	st.Present = true
	st.ExpiresAt = exp
	st.Expired = !exp.IsZero() && !exp.After(now)
	return doc, true
}

// errReason names an I/O failure without the path the caller already shows.
func errReason(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return "failed"
}

// jsonError names a decode failure by position only, never by content.
func jsonError(err error) error {
	var se *json.SyntaxError
	if errors.As(err, &se) {
		return fmt.Errorf("offset %d", se.Offset)
	}
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		return fmt.Errorf("offset %d", te.Offset)
	}
	if strings.Contains(err.Error(), "unexpected end") {
		return errors.New("unexpected end of input")
	}
	return errors.New("not JSON")
}

func decodeObject(raw []byte) (map[string]json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, jsonError(err)
	}
	return m, nil
}

// parseClaudeLogin keeps claudeAiOauth without its refresh token.
func parseClaudeLogin(raw []byte) (any, time.Time, bool, error) {
	top, err := decodeObject(raw)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	var o map[string]any
	if r, ok := top["claudeAiOauth"]; !ok || json.Unmarshal(r, &o) != nil || o == nil {
		return nil, time.Time{}, false, nil
	}
	if tok, _ := o["accessToken"].(string); tok == "" {
		return nil, time.Time{}, false, nil
	}
	delete(o, "refreshToken")
	delete(o, "refreshTokenExpiresAt")
	var exp time.Time
	if ms, ok := o["expiresAt"].(float64); ok && ms > 0 {
		exp = time.UnixMilli(int64(ms)).UTC()
	}
	return map[string]any{"claudeAiOauth": o}, exp, true, nil
}

type codexAuth struct {
	AuthMode string `json:"auth_mode"`
	Tokens   struct {
		AccessToken string `json:"access_token"`
		AccountID   string `json:"account_id"`
	} `json:"tokens"`
	LastRefresh json.RawMessage `json:"last_refresh"`
}

// parseCodexLogin keeps a chatgpt login's access token and account id.
func parseCodexLogin(raw []byte) (any, time.Time, bool, error) {
	if _, err := decodeObject(raw); err != nil {
		return nil, time.Time{}, false, err
	}
	var a codexAuth
	if json.Unmarshal(raw, &a) != nil || a.AuthMode != "chatgpt" || a.Tokens.AccessToken == "" {
		return nil, time.Time{}, false, nil
	}
	tokens := map[string]any{"access_token": a.Tokens.AccessToken}
	if a.Tokens.AccountID != "" {
		tokens["account_id"] = a.Tokens.AccountID
	}
	doc := map[string]any{"auth_mode": "chatgpt", "tokens": tokens}
	if len(a.LastRefresh) > 0 {
		doc["last_refresh"] = a.LastRefresh
	}
	return doc, jwtExpiry(a.Tokens.AccessToken), true, nil
}

// jwtExpiry is the exp claim of an unverified JWT, zero when it does not parse.
func jwtExpiry(tok string) time.Time {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return time.Time{}
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return time.Time{}
	}
	var claims struct {
		Exp float64 `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Exp <= 0 {
		return time.Time{}
	}
	return time.Unix(int64(claims.Exp), 0).UTC()
}

type grokEntry struct {
	Key       string `json:"key"`
	ExpiresAt string `json:"expires_at"`
}

// parseXAILogin takes the auth.x.ai entry with the latest expiry and writes
// it as Hindsight's xAI store with a placeholder refresh token.
func parseXAILogin(raw []byte) (any, time.Time, bool, error) {
	top, err := decodeObject(raw)
	if err != nil {
		return nil, time.Time{}, false, err
	}
	var (
		best    string
		bestExp time.Time
		found   bool
	)
	keys := make([]string, 0, len(top))
	for k := range top {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if !strings.HasPrefix(k, xaiEntryPrefix) {
			continue
		}
		var e grokEntry
		if json.Unmarshal(top[k], &e) != nil || e.Key == "" {
			continue
		}
		exp, _ := time.Parse(time.RFC3339Nano, e.ExpiresAt)
		if !found || exp.After(bestExp) {
			best, bestExp, found = e.Key, exp, true
		}
	}
	if !found {
		return nil, time.Time{}, false, nil
	}
	var expAt any // null when the entry has no expiry
	if !bestExp.IsZero() {
		expAt = float64(bestExp.UnixNano()) / 1e9
	}
	doc := map[string]any{
		"auth_mode":      "xai-oauth-device-code",
		"tokens":         map[string]any{"access_token": best, "refresh_token": XAIPlaceholderRefresh},
		"expires_at":     expAt,
		"obtained_at":    0,
		"scope":          "",
		"token_endpoint": "",
	}
	return doc, bestExp.UTC(), true, nil
}

// writeIfChanged writes dir/name (0600, dir 0700) when its bytes differ
// from the file on disk, and reports whether it wrote.
func writeIfChanged(dir, name string, data []byte) (bool, error) {
	if err := ensureDir(dir); err != nil {
		return false, err
	}
	p := filepath.Join(dir, name)
	if old, err := os.ReadFile(p); err == nil && bytes.Equal(old, data) { //nolint:gosec // G304: the copy aiman keeps in the engine dir
		if fi, err := os.Stat(p); err == nil && fi.Mode().Perm() != 0o600 {
			if err := os.Chmod(p, 0o600); err != nil {
				return false, fmt.Errorf("memory engine: set %s mode: %w", name, err)
			}
		}
		return false, nil
	}
	if err := writeFile(dir, name, data); err != nil {
		return false, err
	}
	return true, nil
}

// removeCopy deletes a copy so no stale token stays in the engine dir.
func removeCopy(dir, name string) error {
	err := os.Remove(filepath.Join(dir, name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("memory engine: remove the %s copy: %w", name, err)
	}
	return nil
}
