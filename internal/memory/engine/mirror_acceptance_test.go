package engine

// Acceptance tests for A4. Do not edit.
//
// Contract: docs/specs/shared-memory.md section 15 (host login mirror).
// Every credential here is a fake string in a t.TempDir home; no test reads
// a real login file.

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var mvNow = time.Date(2026, 12, 11, 8, 0, 0, 0, time.UTC)

const (
	mvClaudeAccess  = "fake-claude-access-AAAA"
	mvClaudeRefresh = "fake-claude-refresh-BBBB"
	mvMCPToken      = "fake-mcp-token-CCCC"
	mvCodexRefresh  = "fake-codex-refresh-DDDD"
	mvCodexAPIKey   = "fake-openai-key-EEEE"
	mvGrokAccess    = "fake-grok-access-FFFF"
	mvGrokRefresh   = "fake-grok-refresh-GGGG"
	mvGrokEmail     = "fake-grok-user@example.invalid"
)

var mvSecrets = []string{mvClaudeRefresh, mvMCPToken, mvCodexRefresh, mvCodexAPIKey, mvGrokRefresh, mvGrokEmail}

// mvJWT is an unsigned fake JWT whose payload carries exp.
func mvJWT(exp time.Time) string {
	enc := base64.RawURLEncoding.EncodeToString
	payload, _ := json.Marshal(map[string]any{"exp": exp.Unix(), "sub": "fake-codex-subject"})
	return enc([]byte(`{"alg":"none"}`)) + "." + enc(payload) + ".fake-signature"
}

func mvWrite(t *testing.T, path string, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return raw
}

type mvHost struct {
	home, dir         string
	claude, codex, xa string // host source paths
	codexAccess       string
}

func mvClaudeSrc(exp time.Time) map[string]any {
	return map[string]any{
		"claudeAiOauth": map[string]any{
			"accessToken":           mvClaudeAccess,
			"refreshToken":          mvClaudeRefresh,
			"expiresAt":             exp.UnixMilli(),
			"refreshTokenExpiresAt": exp.Add(30 * 24 * time.Hour).UnixMilli(),
			"scopes":                []string{"user:inference", "user:profile"},
			"subscriptionType":      "max",
		},
		"mcpOAuth": map[string]any{"plugin:x|1": map[string]any{"accessToken": mvMCPToken}},
	}
}

func mvCodexSrc(access string) map[string]any {
	return map[string]any{
		"auth_mode":      "chatgpt",
		"OPENAI_API_KEY": mvCodexAPIKey,
		"tokens": map[string]any{
			"id_token":      "fake-codex-id-token",
			"access_token":  access,
			"refresh_token": mvCodexRefresh,
			"account_id":    "fake-account-1",
		},
		"last_refresh": "2026-12-10T08:00:00Z",
	}
}

func mvGrokSrc(exp time.Time) map[string]any {
	return map[string]any{
		"https://auth.x.ai::fake-client-1": map[string]any{
			"key":            mvGrokAccess,
			"auth_mode":      "oidc",
			"refresh_token":  mvGrokRefresh,
			"expires_at":     exp.Format(time.RFC3339Nano),
			"email":          mvGrokEmail,
			"oidc_issuer":    "https://auth.x.ai",
			"oidc_client_id": "fake-client-1",
		},
	}
}

// mvSetup writes all three host logins, each valid for another hour.
func mvSetup(t *testing.T) mvHost {
	t.Helper()
	home := t.TempDir()
	h := mvHost{
		home:        home,
		dir:         DefaultDir(home),
		claude:      filepath.Join(home, ".claude", ".credentials.json"),
		codex:       filepath.Join(home, ".codex", "auth.json"),
		xa:          filepath.Join(home, ".grok", "auth.json"),
		codexAccess: mvJWT(mvNow.Add(time.Hour)),
	}
	mvWrite(t, h.claude, mvClaudeSrc(mvNow.Add(time.Hour)))
	mvWrite(t, h.codex, mvCodexSrc(h.codexAccess))
	mvWrite(t, h.xa, mvGrokSrc(mvNow.Add(time.Hour)))
	return h
}

func (h mvHost) claudeCopy() string {
	return filepath.Join(h.dir, MirrorClaudeDir, ".credentials.json")
}
func (h mvHost) codexCopy() string { return filepath.Join(h.dir, MirrorCodexDir, "auth.json") }
func (h mvHost) xaiCopy() string   { return filepath.Join(h.dir, MirrorXAIDir, XAIStoreFile) }

var mvAll = []string{ProviderClaudeCode, ProviderCodex, ProviderXAI}

func mvMirror(t *testing.T, h mvHost, now time.Time, write ...string) MirrorResult {
	t.Helper()
	res, err := Mirror(h.home, h.dir, now, write...)
	if err != nil {
		t.Fatalf("Mirror: %v", err)
	}
	return res
}

func mvRead(t *testing.T, path string) (map[string]any, []byte) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%s is not JSON: %v", path, err)
	}
	return m, raw
}

func mvMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := fi.Mode().Perm(); got != want {
		t.Errorf("%s mode %o, want %o", path, got, want)
	}
}

func mvNoSecrets(t *testing.T, what string, raw []byte) {
	t.Helper()
	for _, s := range mvSecrets {
		if bytes.Contains(raw, []byte(s)) {
			t.Errorf("%s holds %q", what, s)
		}
	}
}

func mvAbsent(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("%s exists (err %v), want absent", path, err)
	}
}

func TestMirrorClaudeCopyHasOnlyAccessToken(t *testing.T) {
	h := mvSetup(t)
	res := mvMirror(t, h, mvNow, mvAll...)
	st := res.For(ProviderClaudeCode)
	if !st.Present || st.Expired || !st.Written {
		t.Fatalf("claude state %+v, want present, unexpired, written", st)
	}
	if !st.ExpiresAt.Equal(mvNow.Add(time.Hour).Truncate(time.Millisecond)) {
		t.Errorf("claude expires_at %v, want %v", st.ExpiresAt, mvNow.Add(time.Hour))
	}
	m, raw := mvRead(t, h.claudeCopy())
	mvMode(t, h.claudeCopy(), 0o600)
	mvMode(t, filepath.Dir(h.claudeCopy()), 0o700)
	mvNoSecrets(t, "claude copy", raw)
	if len(m) != 1 {
		t.Errorf("claude copy keys %v, want only claudeAiOauth", m)
	}
	o, _ := m["claudeAiOauth"].(map[string]any)
	if o["accessToken"] != mvClaudeAccess {
		t.Errorf("claude copy accessToken = %v", o["accessToken"])
	}
	for _, k := range []string{"refreshToken", "refreshTokenExpiresAt"} {
		if _, ok := o[k]; ok {
			t.Errorf("claude copy keeps %s", k)
		}
	}
	if _, ok := o["expiresAt"]; !ok {
		t.Error("claude copy lost expiresAt")
	}
}

func TestMirrorCodexCopyDropsRefreshAndAPIKey(t *testing.T) {
	h := mvSetup(t)
	res := mvMirror(t, h, mvNow, mvAll...)
	st := res.For(ProviderCodex)
	if !st.Present || st.Expired || !st.Written {
		t.Fatalf("codex state %+v, want present, unexpired, written", st)
	}
	if !st.ExpiresAt.Equal(mvNow.Add(time.Hour)) {
		t.Errorf("codex expires_at %v, want the JWT exp %v", st.ExpiresAt, mvNow.Add(time.Hour))
	}
	m, raw := mvRead(t, h.codexCopy())
	mvMode(t, h.codexCopy(), 0o600)
	mvMode(t, filepath.Dir(h.codexCopy()), 0o700)
	mvNoSecrets(t, "codex copy", raw)
	if m["auth_mode"] != "chatgpt" {
		t.Errorf("codex copy auth_mode = %v", m["auth_mode"])
	}
	if _, ok := m["OPENAI_API_KEY"]; ok {
		t.Error("codex copy keeps OPENAI_API_KEY")
	}
	tok, _ := m["tokens"].(map[string]any)
	if tok["access_token"] != h.codexAccess || tok["account_id"] != "fake-account-1" {
		t.Errorf("codex copy tokens = %v", tok)
	}
	if _, ok := tok["refresh_token"]; ok {
		t.Error("codex copy keeps tokens.refresh_token")
	}
}

func TestMirrorCodexAPIKeyModeIsNotALogin(t *testing.T) {
	h := mvSetup(t)
	mvWrite(t, h.codex, map[string]any{"auth_mode": "apikey", "OPENAI_API_KEY": mvCodexAPIKey})
	res := mvMirror(t, h, mvNow, mvAll...)
	if st := res.For(ProviderCodex); st.Present || st.Written {
		t.Errorf("codex state %+v for an api-key auth.json, want absent", st)
	}
	mvAbsent(t, h.codexCopy())
}

func TestMirrorXAICopyIsHindsightStoreWithPlaceholder(t *testing.T) {
	h := mvSetup(t)
	res := mvMirror(t, h, mvNow, mvAll...)
	st := res.For(ProviderXAI)
	if !st.Present || st.Expired || !st.Written {
		t.Fatalf("xai state %+v, want present, unexpired, written", st)
	}
	m, raw := mvRead(t, h.xaiCopy())
	mvMode(t, h.xaiCopy(), 0o600)
	mvMode(t, filepath.Dir(h.xaiCopy()), 0o700)
	mvNoSecrets(t, "xai copy", raw)
	if m["auth_mode"] != "xai-oauth-device-code" {
		t.Errorf("xai copy auth_mode = %v", m["auth_mode"])
	}
	tok, _ := m["tokens"].(map[string]any)
	if tok["access_token"] != mvGrokAccess {
		t.Errorf("xai copy access_token = %v", tok["access_token"])
	}
	if tok["refresh_token"] != XAIPlaceholderRefresh || XAIPlaceholderRefresh == "" {
		t.Errorf("xai copy refresh_token = %v, want the placeholder %q", tok["refresh_token"], XAIPlaceholderRefresh)
	}
	exp, ok := m["expires_at"].(float64)
	if !ok || int64(exp) != mvNow.Add(time.Hour).Unix() {
		t.Errorf("xai copy expires_at = %v, want unix %d", m["expires_at"], mvNow.Add(time.Hour).Unix())
	}
}

func TestMirrorXAIPicksLatestEntry(t *testing.T) {
	h := mvSetup(t)
	src := mvGrokSrc(mvNow.Add(2 * time.Hour))
	src["https://auth.x.ai::fake-client-0"] = map[string]any{
		"key": "fake-grok-older-access", "refresh_token": mvGrokRefresh,
		"expires_at": mvNow.Add(10 * time.Minute).Format(time.RFC3339Nano),
	}
	src["https://elsewhere.example::x"] = map[string]any{"key": "fake-other-access", "expires_at": mvNow.Add(5 * time.Hour).Format(time.RFC3339Nano)}
	mvWrite(t, h.xa, src)
	mvMirror(t, h, mvNow, mvAll...)
	m, _ := mvRead(t, h.xaiCopy())
	if tok, _ := m["tokens"].(map[string]any); tok["access_token"] != mvGrokAccess {
		t.Errorf("xai copy access_token = %v, want the auth.x.ai entry with the latest expiry", tok["access_token"])
	}
}

func TestMirrorNeverChangesHostFiles(t *testing.T) {
	h := mvSetup(t)
	type snap struct {
		raw  []byte
		mode os.FileMode
		mt   time.Time
	}
	take := func() map[string]snap {
		out := map[string]snap{}
		for _, p := range []string{h.claude, h.codex, h.xa} {
			raw, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			fi, _ := os.Stat(p)
			out[p] = snap{raw, fi.Mode(), fi.ModTime()}
		}
		return out
	}
	before := take()
	mvMirror(t, h, mvNow, mvAll...)
	mvMirror(t, h, mvNow.Add(5*time.Minute), mvAll...)
	after := take()
	for p, b := range before {
		a := after[p]
		if !bytes.Equal(a.raw, b.raw) || a.mode != b.mode || !a.mt.Equal(b.mt) {
			t.Errorf("host file %s changed", p)
		}
	}
	entries, _ := os.ReadDir(filepath.Join(h.home, ".claude"))
	if len(entries) != 1 {
		t.Errorf("~/.claude holds %d entries after Mirror, want 1", len(entries))
	}
}

func TestMirrorUnchangedContentIsNotRewritten(t *testing.T) {
	h := mvSetup(t)
	mvMirror(t, h, mvNow, mvAll...)
	old := mvNow.Add(-24 * time.Hour)
	copies := []string{h.claudeCopy(), h.codexCopy(), h.xaiCopy()}
	for _, p := range copies {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	res := mvMirror(t, h, mvNow.Add(5*time.Minute), mvAll...)
	for _, p := range mvAll {
		if st := res.For(p); st.Written || !st.Present {
			t.Errorf("%s state %+v on unchanged content, want present and not written", p, st)
		}
	}
	for _, p := range copies {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if !fi.ModTime().Equal(old) {
			t.Errorf("%s rewritten with unchanged content", p)
		}
	}

	// A new access token on the host is written on the next pass.
	mvWrite(t, h.claude, func() map[string]any {
		s := mvClaudeSrc(mvNow.Add(3 * time.Hour))
		s["claudeAiOauth"].(map[string]any)["accessToken"] = "fake-claude-access-NEW"
		return s
	}())
	res = mvMirror(t, h, mvNow.Add(10*time.Minute), mvAll...)
	if !res.For(ProviderClaudeCode).Written {
		t.Error("claude copy not written after the host token changed")
	}
	m, _ := mvRead(t, h.claudeCopy())
	if o, _ := m["claudeAiOauth"].(map[string]any); o["accessToken"] != "fake-claude-access-NEW" {
		t.Errorf("claude copy accessToken = %v after a host change", o["accessToken"])
	}
}

func TestMirrorRewritesACopyTheEngineChanged(t *testing.T) {
	h := mvSetup(t)
	mvMirror(t, h, mvNow, mvAll...)
	// Hindsight quarantines a store whose refresh was rejected.
	if err := os.WriteFile(h.xaiCopy(), []byte(`{"tokens":{},"expires_at":null}`), 0o600); err != nil {
		t.Fatal(err)
	}
	res := mvMirror(t, h, mvNow.Add(time.Minute), mvAll...)
	if !res.For(ProviderXAI).Written {
		t.Error("a quarantined xai copy was not rewritten")
	}
	m, _ := mvRead(t, h.xaiCopy())
	if tok, _ := m["tokens"].(map[string]any); tok["access_token"] != mvGrokAccess {
		t.Errorf("xai copy access_token = %v after rewrite", tok["access_token"])
	}
}

func TestMirrorReportsExpiredAndDoesNotWrite(t *testing.T) {
	h := mvSetup(t)
	mvWrite(t, h.claude, mvClaudeSrc(mvNow.Add(-time.Minute)))
	mvWrite(t, h.codex, mvCodexSrc(mvJWT(mvNow.Add(-time.Minute))))
	mvWrite(t, h.xa, mvGrokSrc(mvNow.Add(-time.Minute)))
	res := mvMirror(t, h, mvNow, mvAll...)
	for _, p := range mvAll {
		st := res.For(p)
		if !st.Present || !st.Expired || st.Written {
			t.Errorf("%s state %+v, want present, expired, not written", p, st)
		}
		if st.ExpiresAt.IsZero() || !st.ExpiresAt.Before(mvNow) {
			t.Errorf("%s expires_at %v, want before %v", p, st.ExpiresAt, mvNow)
		}
	}
	mvAbsent(t, h.claudeCopy())
	mvAbsent(t, h.codexCopy())
	mvAbsent(t, h.xaiCopy())
}

func TestMirrorMissingSourceIsAbsent(t *testing.T) {
	home := t.TempDir()
	dir := DefaultDir(home)
	res, err := Mirror(home, dir, mvNow, mvAll...)
	if err != nil {
		t.Fatalf("Mirror with no logins: %v", err)
	}
	for _, p := range mvAll {
		if st := res.For(p); st.Present || st.Written || st.Expired || st.Error != "" {
			t.Errorf("%s state %+v with no host login, want zero", p, st)
		}
	}
	h := mvHost{home: home, dir: dir}
	mvAbsent(t, h.claudeCopy())
	mvAbsent(t, h.codexCopy())
	mvAbsent(t, h.xaiCopy())
}

func TestMirrorRemovesCopyWhenHostLoginGoes(t *testing.T) {
	h := mvSetup(t)
	mvMirror(t, h, mvNow, mvAll...)
	if err := os.Remove(h.claude); err != nil {
		t.Fatal(err)
	}
	res := mvMirror(t, h, mvNow.Add(time.Minute), mvAll...)
	if res.For(ProviderClaudeCode).Present {
		t.Error("claude still present after the host file went")
	}
	mvAbsent(t, h.claudeCopy())
}

func TestMirrorWritesOnlyNamedProviders(t *testing.T) {
	h := mvSetup(t)
	mvMirror(t, h, mvNow, mvAll...)
	res := mvMirror(t, h, mvNow.Add(time.Minute), ProviderClaudeCode)
	for _, p := range mvAll {
		if !res.For(p).Present {
			t.Errorf("%s not reported present when not named", p)
		}
	}
	if _, err := os.Stat(h.claudeCopy()); err != nil {
		t.Errorf("named claude copy missing: %v", err)
	}
	mvAbsent(t, h.codexCopy())
	mvAbsent(t, h.xaiCopy())

	res = mvMirror(t, h, mvNow.Add(2*time.Minute))
	if !res.For(ProviderCodex).Present {
		t.Error("codex not reported present with nothing named")
	}
	mvAbsent(t, h.claudeCopy())
}

func TestMirrorMalformedSourceNeverQuoted(t *testing.T) {
	h := mvSetup(t)
	garbage := `{"claudeAiOauth": "fake-claude-garbage-secret-HHHH"`
	if err := os.WriteFile(h.claude, []byte(garbage), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Mirror(h.home, h.dir, mvNow, mvAll...)
	if err != nil && strings.Contains(err.Error(), "HHHH") {
		t.Errorf("Mirror error quotes the file: %v", err)
	}
	st := res.For(ProviderClaudeCode)
	if st.Present || st.Written || st.Error == "" {
		t.Errorf("claude state %+v for a malformed file, want absent with an error", st)
	}
	if strings.Contains(st.Error, "HHHH") {
		t.Errorf("claude error quotes the file: %q", st.Error)
	}
	if !res.For(ProviderCodex).Written {
		t.Error("a malformed claude file stopped the codex copy")
	}
}

func TestMirrorRejectsRelativeDir(t *testing.T) {
	if _, err := Mirror(t.TempDir(), "relative/dir", mvNow, mvAll...); err == nil {
		t.Error("Mirror accepted a relative engine dir")
	}
}
