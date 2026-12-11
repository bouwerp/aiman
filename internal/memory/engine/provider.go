package engine

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// LLM providers the engine runs with (docs/specs/shared-memory.md 15.1).
const (
	ProviderAnthropic  = "anthropic"
	ProviderClaudeCode = "claude-code"
	ProviderCodex      = "openai-codex"
	ProviderXAI        = "xai-oauth"
	ProviderNone       = "none"

	SourcePi     = "pi"     // Pi's Anthropic API key
	SourceMirror = "mirror" // a copy of the host CLI's login (Mirror)
	SourceOwn    = "own"    // a login made by `aiman memory auth`

	ClaudeTokenFile = "claude-setup-token" // in Options.Dir, 0600: own claude-code token
	OwnCodexDir     = "codex-own"          // in Options.Dir, 0700: own Codex grant (auth.json)
	OwnXAIDir       = "xai-own"            // in Options.Dir, 0700: own xAI grant (XAIStoreFile)
	pickFile        = "llm-provider"       // in Options.Dir, 0600: the last auto pick, a name only
)

// settingAuto picks a provider from the logins on the host.
const settingAuto = "auto"

// loginProviders are the providers that run on a login, in auto pick order.
var loginProviders = []string{ProviderClaudeCode, ProviderCodex, ProviderXAI}

// Own lists the own logins `aiman memory auth` made.
type Own struct{ Claude, Codex, XAI bool }

// Has reports an own login for provider.
func (o Own) Has(provider string) bool {
	switch provider {
	case ProviderClaudeCode:
		return o.Claude
	case ProviderCodex:
		return o.Codex
	case ProviderXAI:
		return o.XAI
	}
	return false
}

// ReadOwnLogins reports Claude when ClaudeTokenFile holds a non-empty value,
// Codex when codex-own/auth.json exists and XAI when xai-own/xai_oauth.json
// exists. It reads only whether the token file is empty.
func ReadOwnLogins(dir string) Own {
	return Own{
		Claude: ReadClaudeToken(dir) != "",
		Codex:  isFile(filepath.Join(dir, OwnCodexDir, "auth.json")),
		XAI:    isFile(filepath.Join(dir, OwnXAIDir, XAIStoreFile)),
	}
}

// ReadClaudeToken is the own claude-code token, "" when there is none.
func ReadClaudeToken(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, ClaudeTokenFile)) //nolint:gosec // G304: a fixed name in the engine dir
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// Logins is what ResolveProvider chooses from.
type Logins struct {
	PiKey    bool         // sharedkeys.PiAnthropicKey found a key
	Own      Own          // own logins (ReadOwnLogins)
	Mirror   MirrorResult // the latest Mirror pass
	Previous string       // the stored auto pick, "" when none
}

// Resolved is the provider the engine runs with.
type Resolved struct {
	Provider string // one of the Provider constants
	Source   string // SourcePi, SourceOwn, SourceMirror, or "" for none
	Auto     bool   // the setting was unset or auto
	Warning  string // set when an explicit setting runs as none; never a token
}

// usable answers whether provider can run, and from which source. An own
// login wins over the mirror.
func (l Logins) usable(provider string) (string, bool) {
	if provider == ProviderAnthropic {
		return SourcePi, l.PiKey
	}
	if l.Own.Has(provider) {
		return SourceOwn, true
	}
	st := l.Mirror.For(provider)
	if st.Present && !st.Expired {
		return SourceMirror, true
	}
	return "", false
}

// present answers whether provider's login is on the host at all, expired
// or not, and from which source; it keeps a sticky auto pick.
func (l Logins) present(provider string) (string, bool) {
	if provider == ProviderAnthropic {
		return SourcePi, l.PiKey
	}
	if l.Own.Has(provider) {
		return SourceOwn, true
	}
	if l.Mirror.For(provider).Present {
		return SourceMirror, true
	}
	return "", false
}

// ResolveProvider picks the provider for the memory.llm.provider setting
// (15.1). Auto takes anthropic when Pi has a key, else the first usable
// login provider, else none, and keeps Previous while its login is present.
// An explicit provider without a usable login runs as none with a warning.
func ResolveProvider(setting string, l Logins) Resolved {
	switch setting {
	case "", settingAuto:
		return resolveAuto(l)
	case ProviderNone:
		return Resolved{Provider: ProviderNone}
	case ProviderAnthropic, ProviderClaudeCode, ProviderCodex, ProviderXAI:
		if src, ok := l.usable(setting); ok {
			return Resolved{Provider: setting, Source: src}
		}
		return Resolved{
			Provider: ProviderNone,
			Warning:  "memory.llm.provider " + setting + " has no usable login; the engine runs with provider none",
		}
	}
	return Resolved{
		Provider: ProviderNone,
		Warning:  "memory.llm.provider " + setting + " is not supported; the engine runs with provider none",
	}
}

func resolveAuto(l Logins) Resolved {
	if l.Previous != "" && l.Previous != ProviderNone {
		if src, ok := l.present(l.Previous); ok {
			return Resolved{Provider: l.Previous, Source: src, Auto: true}
		}
	}
	for _, p := range append([]string{ProviderAnthropic}, loginProviders...) {
		if src, ok := l.usable(p); ok {
			return Resolved{Provider: p, Source: src, Auto: true}
		}
	}
	return Resolved{Provider: ProviderNone, Auto: true}
}

// DefaultModel is the model a provider runs with when memory.llm.model is
// unset: Haiku for both Anthropic providers, Hindsight's own default for
// Codex and xAI.
func DefaultModel(provider string) string {
	switch provider {
	case ProviderCodex:
		return "gpt-5.6-luna"
	case ProviderXAI:
		return "grok-4.5"
	}
	return DefaultLLMModel
}

// isLoginProvider is true for the providers that run on a mounted login.
func isLoginProvider(provider string) bool {
	switch provider {
	case ProviderClaudeCode, ProviderCodex, ProviderXAI:
		return true
	}
	return false
}

// ReadPick is the stored auto pick, "" when none.
func ReadPick(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, pickFile)) //nolint:gosec // G304: a fixed name in the engine dir
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// WritePick stores the auto pick (a provider name) when it changed.
func WritePick(dir, provider string) error {
	if err := ensureDir(dir); err != nil {
		return err
	}
	if ReadPick(dir) == provider {
		return nil
	}
	if strings.ContainsAny(provider, "\r\n/") {
		return errors.New("memory engine: bad provider name")
	}
	if err := writeFile(dir, pickFile, []byte(provider)); err != nil {
		return fmt.Errorf("memory engine: store the provider pick: %w", err)
	}
	return nil
}
