package main

// Acceptance tests for A4. Do not edit.
//
// Contract: docs/specs/shared-memory.md section 15.5 (`aiman memory auth`).
// Every token is a fake string; no test runs codex, docker or a real login.

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/memory/engine"
)

const maFakeToken = "sk-ant-oat01-fake-setup-token-ZZZZ"

type maRun struct {
	calls []memoryAuthCommand
	// effect runs inside the fake command, e.g. to write the login file.
	effect func(c memoryAuthCommand) error
}

func maSetup(t *testing.T) (dir string, r *maRun) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	r = &maRun{}
	old := memoryAuthRun
	memoryAuthRun = func(_ context.Context, c memoryAuthCommand) error {
		r.calls = append(r.calls, c)
		if r.effect != nil {
			return r.effect(c)
		}
		return nil
	}
	t.Cleanup(func() { memoryAuthRun = old })
	return engine.DefaultDir(home), r
}

func maAuth(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	var out, errb bytes.Buffer
	err := runMemoryAuth(args, strings.NewReader(stdin), &out, &errb)
	return out.String() + errb.String(), err
}

func maMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if fi.Mode().Perm() != want {
		t.Errorf("%s mode %o, want %o", path, fi.Mode().Perm(), want)
	}
}

func TestMemoryAuthClaudeReadsTokenFromStdin(t *testing.T) {
	dir, r := maSetup(t)
	out, err := maAuth(t, maFakeToken+"\n", "claude")
	if err != nil {
		t.Fatalf("auth claude: %v\n%s", err, out)
	}
	path := filepath.Join(dir, engine.ClaudeTokenFile)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("token file: %v", err)
	}
	if string(raw) != maFakeToken {
		t.Errorf("token file holds %d bytes, want the trimmed token", len(raw))
	}
	maMode(t, path, 0o600)
	maMode(t, dir, 0o700)
	if strings.Contains(out, "ZZZZ") {
		t.Error("output holds the token")
	}
	if len(r.calls) != 0 {
		t.Errorf("auth claude ran %v", r.calls)
	}
}

func TestMemoryAuthRefusesTokenOnArgv(t *testing.T) {
	for _, args := range [][]string{
		{"claude", maFakeToken},
		{"claude", "--token", maFakeToken},
		{"claude", "--token=" + maFakeToken},
		{"codex", maFakeToken},
		{"grok", maFakeToken},
	} {
		dir, r := maSetup(t)
		out, err := maAuth(t, maFakeToken+"\n", args...)
		if !errors.Is(err, errUsage) {
			t.Errorf("%v: err %v, want errUsage", args[0], err)
		}
		if strings.Contains(out, "ZZZZ") || (err != nil && strings.Contains(err.Error(), "ZZZZ")) {
			t.Errorf("%v: the refusal echoes the token", args[0])
		}
		if _, serr := os.Stat(filepath.Join(dir, engine.ClaudeTokenFile)); !os.IsNotExist(serr) {
			t.Errorf("%v: token file written on a refused call", args[0])
		}
		if len(r.calls) != 0 {
			t.Errorf("%v: ran %v on a refused call", args[0], r.calls)
		}
	}
}

func TestMemoryAuthClaudeRefusesBadStdin(t *testing.T) {
	for _, in := range []string{"", "\n", "   \n", "sk-ant-oat01 fake two words\n", "fake-a\nfake-b\n"} {
		dir, _ := maSetup(t)
		if _, err := maAuth(t, in, "claude"); err == nil {
			t.Errorf("stdin %q accepted", in)
		}
		if _, err := os.Stat(filepath.Join(dir, engine.ClaudeTokenFile)); !os.IsNotExist(err) {
			t.Errorf("stdin %q wrote a token file", in)
		}
	}
}

func TestMemoryAuthClaudeRemove(t *testing.T) {
	dir, _ := maSetup(t)
	if _, err := maAuth(t, maFakeToken+"\n", "claude"); err != nil {
		t.Fatal(err)
	}
	if out, err := maAuth(t, "", "claude", "--remove"); err != nil {
		t.Fatalf("auth claude --remove: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(dir, engine.ClaudeTokenFile)); !os.IsNotExist(err) {
		t.Error("token file kept after --remove")
	}
}

func TestMemoryAuthCodexRunsDeviceLoginInOwnHome(t *testing.T) {
	dir, r := maSetup(t)
	own := filepath.Join(dir, engine.OwnCodexDir)
	r.effect = func(c memoryAuthCommand) error {
		// codex writes its own auth.json, possibly with a looser mode.
		return os.WriteFile(filepath.Join(own, "auth.json"), []byte(`{"auth_mode":"chatgpt","tokens":{"access_token":"fake-ZZZZ"}}`), 0o644)
	}
	out, err := maAuth(t, "", "codex")
	if err != nil {
		t.Fatalf("auth codex: %v\n%s", err, out)
	}
	if len(r.calls) != 1 {
		t.Fatalf("calls %v, want one", r.calls)
	}
	c := r.calls[0]
	if c.Name != "codex" || !slices.Equal(c.Args, []string{"login", "--device-auth"}) {
		t.Errorf("ran %s %v, want codex login --device-auth", c.Name, c.Args)
	}
	if !slices.Contains(c.Env, "CODEX_HOME="+own) {
		t.Errorf("env %v lacks CODEX_HOME=%s", c.Env, own)
	}
	if c.Stdout == nil || c.Stderr == nil {
		t.Error("the device code is not shown: stdout or stderr not passed")
	}
	maMode(t, own, 0o700)
	maMode(t, filepath.Join(own, "auth.json"), 0o600)
	if strings.Contains(out, "ZZZZ") {
		t.Error("output holds the token")
	}
}

func TestMemoryAuthCodexFailsWithoutLoginFile(t *testing.T) {
	_, r := maSetup(t)
	if _, err := maAuth(t, "", "codex"); err == nil {
		t.Error("auth codex succeeded with no auth.json written")
	}
	r.effect = func(memoryAuthCommand) error { return errors.New("fake codex exit 1") }
	if _, err := maAuth(t, "", "codex"); err == nil {
		t.Error("auth codex succeeded when codex failed")
	}
}

func TestMemoryAuthGrokRunsLoginInEngineImage(t *testing.T) {
	dir, r := maSetup(t)
	own := filepath.Join(dir, engine.OwnXAIDir)
	r.effect = func(memoryAuthCommand) error {
		return os.WriteFile(filepath.Join(own, engine.XAIStoreFile), []byte(`{"tokens":{"access_token":"fake-ZZZZ"}}`), 0o644)
	}
	out, err := maAuth(t, "", "grok")
	if err != nil {
		t.Fatalf("auth grok: %v\n%s", err, out)
	}
	if len(r.calls) != 1 {
		t.Fatalf("calls %v, want one", r.calls)
	}
	c := r.calls[0]
	argv := strings.Join(c.Args, " ")
	if c.Name != "docker" || c.Args[0] != "run" {
		t.Errorf("ran %s %s, want docker run", c.Name, argv)
	}
	for _, want := range []string{
		engine.HindsightImage,
		own + ":/creds/xai",
		"HINDSIGHT_API_XAI_OAUTH_TOKEN_PATH=/creds/xai/" + engine.XAIStoreFile,
		"python3 -m hindsight_api.engine.providers.xai_oauth_auth login",
		"--user",
		"--rm",
	} {
		if !strings.Contains(argv, want) {
			t.Errorf("docker argv lacks %q: %s", want, argv)
		}
	}
	if strings.Contains(argv, filepath.Join(dir, engine.MirrorXAIDir)+":") {
		t.Error("grok login mounts the mirror store")
	}
	maMode(t, own, 0o700)
	maMode(t, filepath.Join(own, engine.XAIStoreFile), 0o600)
	if strings.Contains(out, "ZZZZ") {
		t.Error("output holds the token")
	}
}

func TestMemoryAuthUnknownProviderIsUsage(t *testing.T) {
	_, r := maSetup(t)
	for _, args := range [][]string{{}, {"gemini"}} {
		if _, err := maAuth(t, "", args...); !errors.Is(err, errUsage) {
			t.Errorf("%v: err %v, want errUsage", args, err)
		}
	}
	if len(r.calls) != 0 {
		t.Errorf("ran %v", r.calls)
	}
}
