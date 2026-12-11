package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"unicode"

	"github.com/bouwerp/aiman/internal/memory/engine"
)

const memoryAuthUsage = "usage: aiman memory auth claude|codex|grok [--remove]"

// memoryAuthMaxToken bounds what `aiman memory auth claude` reads from stdin.
const memoryAuthMaxToken = 4 << 10

// memoryAuthCommand is one external login command `aiman memory auth` runs.
type memoryAuthCommand struct {
	Name   string
	Args   []string
	Env    []string // added to os.Environ()
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// memoryAuthRun runs a login command with the streams passed through; tests
// replace it.
var memoryAuthRun = func(ctx context.Context, c memoryAuthCommand) error {
	cmd := exec.CommandContext(ctx, c.Name, c.Args...) //nolint:gosec // G204: runMemoryAuth passes a fixed command and argument list
	cmd.Env = append(os.Environ(), c.Env...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = c.Stdin, c.Stdout, c.Stderr
	return cmd.Run()
}

// runMemoryAuth is `aiman memory auth claude|codex|grok [--remove]`: it stores
// or removes the engine's own login for one provider in the engine dir. It
// never takes a token from argv and never prints one.
func runMemoryAuth(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	provider, remove, ok := parseMemoryAuthArgs(args)
	if !ok {
		fmt.Fprintln(stderr, memoryAuthUsage)
		return errUsage
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return fmt.Errorf("memory auth: home: %w", err)
	}
	dir := engine.DefaultDir(home)
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	if remove {
		return removeMemoryAuth(dir, provider, stdout)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch provider {
	case "claude":
		return storeClaudeSetupToken(dir, stdin, stdout)
	case "codex":
		return loginMemoryCodex(ctx, dir, stdin, stdout, stderr)
	default:
		return loginMemoryGrok(ctx, dir, stdin, stdout, stderr)
	}
}

// parseMemoryAuthArgs accepts exactly one provider word and an optional
// --remove, in either order.
func parseMemoryAuthArgs(args []string) (provider string, remove, ok bool) {
	for _, a := range args {
		switch a {
		case "claude", "codex", "grok":
			if provider != "" {
				return "", false, false
			}
			provider = a
		case "--remove":
			if remove {
				return "", false, false
			}
			remove = true
		default:
			return "", false, false
		}
	}
	return provider, remove, provider != ""
}

// ensurePrivateDir creates dir with mode 0700 and tightens an existing one.
func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("memory auth: create %s: %w", dir, err)
	}
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // G302: a directory needs its search bit; 0700 is owner only
		return fmt.Errorf("memory auth: chmod %s: %w", dir, err)
	}
	return nil
}

// storeClaudeSetupToken reads one token line from stdin and writes it to the
// engine's Claude token file. Errors never hold the token.
func storeClaudeSetupToken(dir string, stdin io.Reader, stdout io.Writer) error {
	raw, err := io.ReadAll(io.LimitReader(stdin, memoryAuthMaxToken+1))
	if err != nil {
		return errors.New("memory auth claude: reading stdin failed")
	}
	if len(raw) > memoryAuthMaxToken {
		return fmt.Errorf("memory auth claude: stdin is over %d bytes", memoryAuthMaxToken)
	}
	tok := bytes.TrimSpace(raw)
	if len(tok) == 0 {
		return errors.New("memory auth claude: no token on stdin (pipe the output of claude setup-token)")
	}
	for _, r := range string(tok) {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return errors.New("memory auth claude: stdin must be one token on one line")
		}
	}
	path := filepath.Join(dir, engine.ClaudeTokenFile)
	if err := writePrivateFile(path, tok); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "stored a Claude setup token (%d bytes); the engine uses it at its next start\n", len(tok))
	return nil
}

// writePrivateFile writes data to path with mode 0600 through a temp file and
// a rename.
func writePrivateFile(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("memory auth: write %s: %w", path, err)
	}
	tmp := f.Name()
	defer os.Remove(tmp) //nolint:errcheck // gone after a successful rename
	if err := f.Chmod(0o600); err != nil {
		f.Close() //nolint:errcheck,gosec // already failing
		return fmt.Errorf("memory auth: write %s: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close() //nolint:errcheck,gosec // already failing
		return fmt.Errorf("memory auth: write %s: %w", path, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("memory auth: write %s: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("memory auth: write %s: %w", path, err)
	}
	return nil
}

// loginMemoryCodex runs Codex's device login with CODEX_HOME set to the
// engine's own Codex directory, never ~/.codex.
func loginMemoryCodex(ctx context.Context, dir string, stdin io.Reader, stdout, stderr io.Writer) error {
	own := filepath.Join(dir, engine.OwnCodexDir)
	if err := ensurePrivateDir(own); err != nil {
		return err
	}
	err := memoryAuthRun(ctx, memoryAuthCommand{
		Name:   "codex",
		Args:   []string{"login", "--device-auth"},
		Env:    []string{"CODEX_HOME=" + own},
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
	})
	if err != nil {
		return fmt.Errorf("memory auth codex: codex login: %w", err)
	}
	return finishMemoryLogin(filepath.Join(own, "auth.json"), "Codex", stdout)
}

// loginMemoryGrok runs Hindsight's own xAI device login in the engine image,
// writing to the engine's own xAI directory, never the mirror store.
func loginMemoryGrok(ctx context.Context, dir string, stdin io.Reader, stdout, stderr io.Writer) error {
	own := filepath.Join(dir, engine.OwnXAIDir)
	if err := ensurePrivateDir(own); err != nil {
		return err
	}
	err := memoryAuthRun(ctx, memoryAuthCommand{
		Name: "docker",
		Args: []string{
			"run", "--rm", "-i",
			"--user", strconv.Itoa(os.Getuid()) + ":" + strconv.Itoa(os.Getgid()),
			"-e", "HOME=/home/hindsight",
			"-e", "HINDSIGHT_API_XAI_OAUTH_TOKEN_PATH=/creds/xai/" + engine.XAIStoreFile,
			"-v", own + ":/creds/xai",
			"--entrypoint", "/usr/bin/env",
			engine.HindsightImage,
			"python3", "-m", "hindsight_api.engine.providers.xai_oauth_auth", "login",
		},
		Stdin:  stdin,
		Stdout: stdout,
		Stderr: stderr,
	})
	if err != nil {
		return fmt.Errorf("memory auth grok: device login: %w", err)
	}
	return finishMemoryLogin(filepath.Join(own, engine.XAIStoreFile), "xAI", stdout)
}

// finishMemoryLogin checks that a login wrote its file and sets it to 0600.
func finishMemoryLogin(path, label string, stdout io.Writer) error {
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("memory auth: the login wrote no %s", path)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return fmt.Errorf("memory auth: chmod %s: %w", path, err)
	}
	fmt.Fprintf(stdout, "stored the engine's own %s login in %s; the engine uses it at its next start\n", label, filepath.Dir(path))
	return nil
}

// removeMemoryAuth deletes one provider's own login and says what it removed.
func removeMemoryAuth(dir, provider string, stdout io.Writer) error {
	var path string
	switch provider {
	case "claude":
		path = filepath.Join(dir, engine.ClaudeTokenFile)
	case "codex":
		path = filepath.Join(dir, engine.OwnCodexDir)
	default:
		path = filepath.Join(dir, engine.OwnXAIDir)
	}
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stdout, "nothing to remove: %s does not exist\n", path)
		return nil
	}
	if err := os.RemoveAll(path); err != nil {
		return fmt.Errorf("memory auth: remove %s: %w", path, err)
	}
	fmt.Fprintf(stdout, "removed %s; the engine stops using it at its next start\n", path)
	return nil
}
