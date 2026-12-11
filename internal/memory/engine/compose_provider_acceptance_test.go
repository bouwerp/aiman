package engine

// Acceptance tests for A4. Do not edit.
//
// Contract: docs/specs/shared-memory.md section 15 (provider env, mounts,
// limits and the auto pick). No Docker, no network, no real login file.

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

type pvDoc struct {
	Services map[string]pvService `yaml:"services"`
}

type pvService struct {
	User        string            `yaml:"user"`
	Environment map[string]string `yaml:"environment"`
	Volumes     []string          `yaml:"volumes"`
	MemLimit    string            `yaml:"mem_limit"`
}

func pvCompose(t *testing.T, o Options) (pvDoc, string) {
	t.Helper()
	if o.Dir == "" {
		o.Dir = filepath.Join(t.TempDir(), "memory")
	}
	out, err := Compose(o)
	if err != nil {
		t.Fatalf("Compose(%+v): %v", o, err)
	}
	var doc pvDoc
	if err := yaml.Unmarshal(out, &doc); err != nil {
		t.Fatalf("compose is not YAML (environment must be a map): %v\n%s", err, out)
	}
	return doc, string(out)
}

var pvHindsight = []string{"api", "worker"}

func TestComposeProviderAnthropicUnchanged(t *testing.T) {
	for _, p := range []string{"", ProviderAnthropic, ProviderNone} {
		doc, _ := pvCompose(t, Options{LLMProvider: p})
		for _, n := range pvHindsight {
			s := doc.Services[n]
			if s.User != "" || len(s.Volumes) != 0 {
				t.Errorf("provider %q: %s has user %q volumes %v, want none", p, n, s.User, s.Volumes)
			}
			for _, k := range []string{"HOME", "HINDSIGHT_API_LLM_CODEX_HOME", "HINDSIGHT_API_XAI_OAUTH_TOKEN_PATH"} {
				if _, ok := s.Environment[k]; ok {
					t.Errorf("provider %q: %s sets %s", p, n, k)
				}
			}
		}
		if got := doc.Services["api"].MemLimit; got != "1200m" {
			t.Errorf("provider %q: api mem_limit %s, want 1200m", p, got)
		}
		if got := doc.Services["worker"].MemLimit; got != "1300m" {
			t.Errorf("provider %q: worker mem_limit %s, want 1300m", p, got)
		}
	}
	doc, _ := pvCompose(t, Options{})
	if got := doc.Services["api"].Environment["HINDSIGHT_API_LLM_MODEL"]; got != "claude-haiku-5-5" {
		t.Errorf("anthropic model %q", got)
	}
}

func TestComposeProviderDefaultModels(t *testing.T) {
	want := map[string]string{
		ProviderAnthropic:  "claude-haiku-5-5",
		ProviderClaudeCode: "claude-haiku-5-5",
		ProviderCodex:      "gpt-5.6-luna",
		ProviderXAI:        "grok-4.5",
	}
	for p, m := range want {
		if got := DefaultModel(p); got != m {
			t.Errorf("DefaultModel(%s) = %q, want %q", p, got, m)
		}
		doc, _ := pvCompose(t, Options{LLMProvider: p, UID: 1004, GID: 1005})
		for _, n := range pvHindsight {
			env := doc.Services[n].Environment
			if env["HINDSIGHT_API_LLM_PROVIDER"] != p || env["HINDSIGHT_API_LLM_MODEL"] != m {
				t.Errorf("%s %s: provider %q model %q", p, n, env["HINDSIGHT_API_LLM_PROVIDER"], env["HINDSIGHT_API_LLM_MODEL"])
			}
		}
		doc, _ = pvCompose(t, Options{LLMProvider: p, LLMModel: "fake-model-x", UID: 1004, GID: 1005})
		if got := doc.Services["worker"].Environment["HINDSIGHT_API_LLM_MODEL"]; got != "fake-model-x" {
			t.Errorf("%s: an explicit model gives %q", p, got)
		}
	}
}

func pvHas(t *testing.T, what string, list []string, want string) {
	t.Helper()
	if !slices.Contains(list, want) {
		t.Errorf("%s: %v lacks %q", what, list, want)
	}
}

func pvLoginService(t *testing.T, o Options, n string) pvService {
	t.Helper()
	doc, _ := pvCompose(t, o)
	s := doc.Services[n]
	if s.User != "1004:1005" {
		t.Errorf("%s %s user %q, want 1004:1005", o.LLMProvider, n, s.User)
	}
	if s.Environment["HOME"] != "/home/hindsight" {
		t.Errorf("%s %s HOME %q, want /home/hindsight", o.LLMProvider, n, s.Environment["HOME"])
	}
	if db := doc.Services["db"]; db.User != "" {
		t.Errorf("db user %q, want none", db.User)
	}
	return s
}

func TestComposeProviderClaudeCodeMirror(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "memory")
	o := Options{Dir: dir, LLMProvider: ProviderClaudeCode, UID: 1004, GID: 1005}
	for _, n := range pvHindsight {
		s := pvLoginService(t, o, n)
		pvHas(t, "claude-code "+n, s.Volumes, filepath.Join(dir, MirrorClaudeDir)+":/home/hindsight/.claude:ro")
	}
	doc, _ := pvCompose(t, o)
	if got := doc.Services["api"].MemLimit; got != "1600m" {
		t.Errorf("claude-code api mem_limit %s, want 1600m", got)
	}
	if got := doc.Services["worker"].MemLimit; got != "1700m" {
		t.Errorf("claude-code worker mem_limit %s, want 1700m", got)
	}
}

func TestComposeProviderClaudeCodeOwnToken(t *testing.T) {
	doc, _ := pvCompose(t, Options{LLMProvider: ProviderClaudeCode, LLMSource: SourceOwn, UID: 1004, GID: 1005})
	for _, n := range pvHindsight {
		for _, v := range doc.Services[n].Volumes {
			if strings.Contains(v, "/home/hindsight/.claude") {
				t.Errorf("own claude token still mounts the mirror: %s", v)
			}
		}
	}
	if got := doc.Services["api"].MemLimit; got != "1600m" {
		t.Errorf("claude-code (own) api mem_limit %s, want 1600m", got)
	}
}

func TestComposeProviderCodex(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "memory")
	for _, tc := range []struct{ source, mount string }{
		{"", filepath.Join(dir, MirrorCodexDir) + ":/creds/codex:ro"},
		{SourceMirror, filepath.Join(dir, MirrorCodexDir) + ":/creds/codex:ro"},
		{SourceOwn, filepath.Join(dir, OwnCodexDir) + ":/creds/codex"},
	} {
		o := Options{Dir: dir, LLMProvider: ProviderCodex, LLMSource: tc.source, UID: 1004, GID: 1005}
		for _, n := range pvHindsight {
			s := pvLoginService(t, o, n)
			if s.Environment["HINDSIGHT_API_LLM_CODEX_HOME"] != "/creds/codex" {
				t.Errorf("codex %s CODEX_HOME %q", n, s.Environment["HINDSIGHT_API_LLM_CODEX_HOME"])
			}
			pvHas(t, "codex "+tc.source+" "+n, s.Volumes, tc.mount)
			if len(s.Volumes) != 1 {
				t.Errorf("codex %s %s volumes %v, want exactly the one store", tc.source, n, s.Volumes)
			}
		}
		doc, _ := pvCompose(t, o)
		if doc.Services["api"].MemLimit != "1200m" || doc.Services["worker"].MemLimit != "1300m" {
			t.Errorf("codex limits %s/%s, want 1200m/1300m", doc.Services["api"].MemLimit, doc.Services["worker"].MemLimit)
		}
	}
}

func TestComposeProviderXAI(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "memory")
	for _, tc := range []struct{ source, mount string }{
		{SourceMirror, filepath.Join(dir, MirrorXAIDir) + ":/creds/xai"},
		{SourceOwn, filepath.Join(dir, OwnXAIDir) + ":/creds/xai"},
	} {
		o := Options{Dir: dir, LLMProvider: ProviderXAI, LLMSource: tc.source, UID: 1004, GID: 1005}
		for _, n := range pvHindsight {
			s := pvLoginService(t, o, n)
			if s.Environment["HINDSIGHT_API_XAI_OAUTH_TOKEN_PATH"] != "/creds/xai/"+XAIStoreFile {
				t.Errorf("xai %s token path %q", n, s.Environment["HINDSIGHT_API_XAI_OAUTH_TOKEN_PATH"])
			}
			// Hindsight writes its lock file and a quarantined store there.
			pvHas(t, "xai "+tc.source+" "+n, s.Volumes, tc.mount)
		}
	}
}

func TestComposeProviderUIDDefaultsToProcess(t *testing.T) {
	doc, _ := pvCompose(t, Options{LLMProvider: ProviderCodex})
	want := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	for _, n := range pvHindsight {
		if u := doc.Services[n].User; u != want {
			t.Errorf("codex %s user %q with UID unset, want this process's %s", n, u, want)
		}
	}
}

func TestComposeProviderNeverHoldsAToken(t *testing.T) {
	for _, p := range []string{ProviderClaudeCode, ProviderCodex, ProviderXAI} {
		_, out := pvCompose(t, Options{LLMProvider: p, UID: 1004, GID: 1005})
		for _, bad := range []string{"refresh", "access_token", "OPENAI_API_KEY", "LLM_API_KEY="} {
			if strings.Contains(out, bad) {
				t.Errorf("%s compose holds %q", p, bad)
			}
		}
	}
}

func pvLogins(pi bool, own Own, present map[string]bool, expired map[string]bool) Logins {
	var m MirrorResult
	for _, p := range []string{ProviderClaudeCode, ProviderCodex, ProviderXAI} {
		m.Providers = append(m.Providers, MirrorState{
			Provider:  p,
			Present:   present[p] || expired[p],
			Expired:   expired[p],
			ExpiresAt: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC),
		})
	}
	return Logins{PiKey: pi, Own: own, Mirror: m}
}

func TestComposeProviderAutoPickOrder(t *testing.T) {
	all := map[string]bool{ProviderClaudeCode: true, ProviderCodex: true, ProviderXAI: true}
	cases := []struct {
		name    string
		setting string
		l       Logins
		want    string
		source  string
	}{
		{"pi key first", "", pvLogins(true, Own{}, all, nil), ProviderAnthropic, SourcePi},
		{"auto word", "auto", pvLogins(true, Own{}, all, nil), ProviderAnthropic, SourcePi},
		{"claude mirror", "", pvLogins(false, Own{}, all, nil), ProviderClaudeCode, SourceMirror},
		{"claude expired", "", pvLogins(false, Own{}, map[string]bool{ProviderCodex: true, ProviderXAI: true}, map[string]bool{ProviderClaudeCode: true}), ProviderCodex, SourceMirror},
		{"grok only", "", pvLogins(false, Own{}, map[string]bool{ProviderXAI: true}, nil), ProviderXAI, SourceMirror},
		{"own beats mirror order", "", pvLogins(false, Own{Codex: true}, map[string]bool{ProviderXAI: true}, nil), ProviderCodex, SourceOwn},
		{"own claude token", "", pvLogins(false, Own{Claude: true}, all, nil), ProviderClaudeCode, SourceOwn},
		{"nothing", "", pvLogins(false, Own{}, nil, map[string]bool{ProviderClaudeCode: true}), ProviderNone, ""},
		{"explicit codex", ProviderCodex, pvLogins(true, Own{}, all, nil), ProviderCodex, SourceMirror},
		{"explicit none", ProviderNone, pvLogins(true, Own{}, all, nil), ProviderNone, ""},
		{"explicit without login", ProviderXAI, pvLogins(true, Own{}, nil, nil), ProviderNone, ""},
		{"explicit anthropic without key", ProviderAnthropic, pvLogins(false, Own{}, all, nil), ProviderNone, ""},
		{"unknown value", "fake-provider", pvLogins(true, Own{}, all, nil), ProviderNone, ""},
	}
	for _, tc := range cases {
		got := ResolveProvider(tc.setting, tc.l)
		if got.Provider != tc.want || got.Source != tc.source {
			t.Errorf("%s: ResolveProvider = %+v, want %s from %q", tc.name, got, tc.want, tc.source)
		}
		explicit := tc.setting != "" && tc.setting != "auto" && tc.setting != ProviderNone
		if explicit && got.Provider == ProviderNone && got.Warning == "" {
			t.Errorf("%s: no warning when %q runs as none", tc.name, tc.setting)
		}
		if got.Auto != (tc.setting == "" || tc.setting == "auto") {
			t.Errorf("%s: Auto = %v", tc.name, got.Auto)
		}
	}
}

func TestComposeProviderAutoPickIsSticky(t *testing.T) {
	all := map[string]bool{ProviderClaudeCode: true, ProviderCodex: true, ProviderXAI: true}
	l := pvLogins(false, Own{}, all, nil)
	l.Previous = ProviderXAI
	if got := ResolveProvider("", l); got.Provider != ProviderXAI {
		t.Errorf("sticky pick: got %s, want the previous xai-oauth while its login is present", got.Provider)
	}
	// Expired but present still keeps the pick; the mirror refreshes it.
	l = pvLogins(false, Own{}, map[string]bool{ProviderClaudeCode: true}, map[string]bool{ProviderXAI: true})
	l.Previous = ProviderXAI
	if got := ResolveProvider("", l); got.Provider != ProviderXAI {
		t.Errorf("sticky pick with an expired login: got %s, want xai-oauth", got.Provider)
	}
	// A gone login drops the pick.
	l = pvLogins(false, Own{}, map[string]bool{ProviderClaudeCode: true}, nil)
	l.Previous = ProviderXAI
	if got := ResolveProvider("", l); got.Provider != ProviderClaudeCode {
		t.Errorf("gone previous login: got %s, want claude-code", got.Provider)
	}
	// An explicit setting ignores Previous.
	l = pvLogins(false, Own{}, all, nil)
	l.Previous = ProviderXAI
	if got := ResolveProvider(ProviderCodex, l); got.Provider != ProviderCodex {
		t.Errorf("explicit setting with a previous pick: got %s", got.Provider)
	}
}

func TestComposeProviderOwnLoginsOnDisk(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "memory")
	if got := ReadOwnLogins(dir); got != (Own{}) {
		t.Errorf("ReadOwnLogins on a missing dir = %+v", got)
	}
	mvWrite(t, filepath.Join(dir, ClaudeTokenFile+".json"), map[string]any{}) // a stray name is not the token
	mvWrite(t, filepath.Join(dir, OwnCodexDir, "auth.json"), map[string]any{"auth_mode": "chatgpt"})
	mvWrite(t, filepath.Join(dir, OwnXAIDir, XAIStoreFile), map[string]any{"tokens": map[string]any{}})
	got := ReadOwnLogins(dir)
	if got.Claude || !got.Codex || !got.XAI {
		t.Errorf("ReadOwnLogins = %+v, want codex and xai", got)
	}
}
