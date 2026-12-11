package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/remotesvc"
	"github.com/bouwerp/aiman/internal/memory/engine"
	"github.com/bouwerp/aiman/internal/server"
	"github.com/bouwerp/aiman/internal/sharedkeys"
)

const memoryUsage = "usage: aiman memory engine run|up|down [--volumes]|health|install"

// runMemory is `aiman memory`: the engine subcommands run locally, the
// operator ones call serve.
func runMemory(args []string, stdout io.Writer) error {
	if len(args) > 0 && args[0] == "hook" {
		return runMemoryHook(args[1:], stdout)
	}
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, memoryOperatorUsage)
		return errUsage
	}
	switch args[0] {
	case "engine":
		return runMemoryEngine(args[1:], stdout)
	case "import":
		return runMemoryImport(args[1:])
	case "auth":
		return runMemoryAuth(args[1:], os.Stdin, stdout, os.Stderr)
	case "eval":
		return runMemoryEval(args[1:], stdout)
	case "-h", "--help", "help":
		_, _ = fmt.Fprintln(stdout, memoryOperatorUsage)
		return nil
	}
	if ok, err := runMemoryOperator(args[0], args[1:], stdout); ok {
		return err
	}
	fmt.Fprintln(os.Stderr, memoryOperatorUsage)
	return errUsage
}

func runMemoryEngine(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, memoryUsage)
		return errUsage
	}
	switch args[0] {
	case "run":
		return memoryEngineRun(args[1:])
	case "up":
		return memoryEngineUp(args[1:])
	case "down":
		return memoryEngineDown(args[1:])
	case "health":
		return memoryEngineHealth(args[1:], stdout)
	case "install":
		return memoryEngineInstall(args[1:], stdout)
	case "-h", "--help", "help":
		_, _ = fmt.Fprintln(stdout, memoryUsage)
		return nil
	}
	fmt.Fprintln(os.Stderr, memoryUsage)
	return errUsage
}

// memoryEngineSetup is what every engine subcommand reads: the host's
// config and the engine options from it.
type memoryEngineSetup struct {
	home string
	cfg  config.Config
	opts engine.Options
}

func loadMemoryEngineSetup() (memoryEngineSetup, error) {
	dir, err := config.GetDir()
	if err != nil {
		return memoryEngineSetup{}, err
	}
	cfg, err := readFeedCollectConfig(filepath.Join(dir, config.ConfigName))
	if err != nil {
		return memoryEngineSetup{}, err
	}
	home := filepath.Dir(dir)
	m := cfg.Memory
	return memoryEngineSetup{
		home: home,
		cfg:  cfg,
		opts: engine.Options{
			Dir:      engine.DefaultDir(home),
			Port:     m.PortOrDefault(),
			LLMModel: m.LLM.Model,
		},
	}, nil
}

// memoryLLMKey resolves the engine's LLM provider, refreshes the login
// copies, and logs any warning. It switches opts to the resolved provider.
func memoryLLMKey(s *memoryEngineSetup) string {
	for _, w := range s.cfg.Memory.MemoryWarnings() {
		log.Printf("memory: %s", w)
	}
	key, opts, res := memoryEngineKey(s.home, s.cfg.Memory.LLMProviderSetting(), s.opts, time.Now())
	if res.why != "" {
		log.Printf("memory: %s", res.why)
	}
	s.opts = opts
	return key
}

// memoryResolution is one provider resolution with the logins it read.
type memoryResolution struct {
	setting  string
	resolved engine.Resolved
	logins   engine.Logins
	why      string // a warning or why retain is held; never a token
}

// memoryEngineKey resolves the provider for setting (docs/specs/
// shared-memory.md 15.1 and 15.4): it reads Pi's key, the own logins and the
// host logins, runs one Mirror pass that keeps only the resolved provider's
// copy, stores an auto pick, and returns the LLM key and the options the
// engine runs with. serve's reconciler calls it on every step. The key is
// Pi's for anthropic, the own setup token for claude-code own, else "".
func memoryEngineKey(home, setting string, base engine.Options, now time.Time) (string, engine.Options, memoryResolution) {
	dir := base.Dir
	res := memoryResolution{setting: setting}
	piKey, ok, err := sharedkeys.PiAnthropicKey(home)
	if err != nil {
		res.why = "reading Pi's auth: " + err.Error()
	}
	res.logins = engine.Logins{
		PiKey:    ok,
		Own:      engine.ReadOwnLogins(dir),
		Mirror:   engine.ReadHostLogins(home, now),
		Previous: engine.ReadPick(dir),
	}
	res.resolved = engine.ResolveProvider(setting, res.logins)
	r := res.resolved
	var write []string
	if r.Source == engine.SourceMirror {
		write = []string{r.Provider}
	}
	if m, err := engine.Mirror(home, dir, now, write...); err != nil {
		res.why = joinWhy(res.why, "login mirror: "+err.Error())
	} else {
		res.logins.Mirror = m
	}
	if r.Auto {
		if err := engine.WritePick(dir, r.Provider); err != nil {
			res.why = joinWhy(res.why, err.Error())
		}
	}
	switch {
	case r.Warning != "":
		res.why = joinWhy(res.why, r.Warning)
	case r.Provider == engine.ProviderNone && r.Auto:
		res.why = joinWhy(res.why, "no LLM login on this host (Pi's Anthropic key, or a claude, codex or grok login); retain is held until one exists")
	}
	opts := base
	opts.LLMProvider = r.Provider
	opts.LLMSource = r.Source
	var key string
	switch {
	case r.Provider == engine.ProviderAnthropic:
		key = piKey
	case r.Provider == engine.ProviderClaudeCode && r.Source == engine.SourceOwn:
		key = engine.ReadClaudeToken(dir)
	}
	return key, opts, res
}

func joinWhy(a, b string) string {
	if a == "" {
		return b
	}
	return a + "; " + b
}

// llmState is the broker's and memory.status's LLM state for res: "ok"
// when the provider can run, "expired" when its only login is a lapsed
// host login, "missing_key" for anthropic without a key, "none" for none.
func (res memoryResolution) llmState() string {
	r := res.resolved
	switch r.Provider {
	case engine.ProviderNone:
		// An explicit login provider whose host login lapsed runs as none.
		if st := res.logins.Mirror.For(res.setting); st.Present && st.Expired && !res.logins.Own.Has(res.setting) {
			return "expired"
		}
		return "none"
	case engine.ProviderAnthropic:
		if !res.logins.PiKey {
			return "missing_key"
		}
		return "ok"
	}
	if r.Source == engine.SourceMirror {
		if st := res.logins.Mirror.For(r.Provider); st.Present && st.Expired {
			return "expired"
		}
	}
	return "ok"
}

// llmInfo is res as memory.status shows it: sources and expiry, no token.
func (res memoryResolution) llmInfo() server.MemoryLLMInfo {
	info := server.MemoryLLMInfo{
		Provider: res.resolved.Provider,
		Source:   res.resolved.Source,
		Logins:   map[string]server.MemoryLLMLogin{},
	}
	for _, p := range []string{engine.ProviderClaudeCode, engine.ProviderCodex, engine.ProviderXAI} {
		st := res.logins.Mirror.For(p)
		l := server.MemoryLLMLogin{Error: st.Error}
		switch {
		case res.logins.Own.Has(p):
			l.Source, l.Present = engine.SourceOwn, true
		case st.Present:
			l.Source, l.Present = engine.SourceMirror, true
			l.ExpiresAt, l.Expired = st.ExpiresAt, st.Expired
		}
		info.Logins[p] = l
	}
	return info
}

func noMemoryArgs(cmd string, args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("aiman memory engine %s takes no arguments", cmd)
	}
	return nil
}

// memoryEngineRun is the unit's command: compose in the foreground until
// SIGINT or SIGTERM. It exits 0 at once when memory.enabled is false, and
// otherwise with compose's status.
func memoryEngineRun(args []string) error {
	if err := noMemoryArgs("run", args); err != nil {
		return err
	}
	s, err := loadMemoryEngineSetup()
	if err != nil {
		return err
	}
	if !s.cfg.Memory.EnabledOrDefault() {
		log.Printf("memory: memory.enabled is false; the engine does not run")
		return nil
	}
	key := memoryLLMKey(&s)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return composeExit(engine.Run(ctx, s.opts, key))
}

// composeExit turns compose's exit status into aiman's.
func composeExit(err error) error {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if ws, ok := exit.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return cliExit{code: 128 + int(ws.Signal())}
		}
		return cliExit{code: exit.ExitCode()}
	}
	return err
}

func memoryEngineUp(args []string) error {
	if err := noMemoryArgs("up", args); err != nil {
		return err
	}
	s, err := loadMemoryEngineSetup()
	if err != nil {
		return err
	}
	key := memoryLLMKey(&s)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return engine.Up(ctx, s.opts, key)
}

// memoryEngineDown stops the engine. --volumes also deletes the database,
// which is every memory; it asks nothing.
func memoryEngineDown(args []string) error {
	fs := flag.NewFlagSet("memory engine down", flag.ContinueOnError)
	volumes := fs.Bool("volumes", false, "also delete the database volume (every memory)")
	if err := fs.Parse(args); err != nil {
		return errUsage
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("aiman memory engine down takes no arguments")
	}
	s, err := loadMemoryEngineSetup()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	return engine.Down(ctx, s.opts, *volumes)
}

// memoryEngineHealth prints ok or the error. The key never leaves this
// process except in the request header.
func memoryEngineHealth(args []string, stdout io.Writer) error {
	if err := noMemoryArgs("health", args); err != nil {
		return err
	}
	s, err := loadMemoryEngineSetup()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(filepath.Join(s.opts.Dir, engine.KeyFile))
	if err != nil {
		return fmt.Errorf("memory engine health: no key file (has the engine run?): %w", err)
	}
	if err := engine.Health(context.Background(), engine.BaseURL(s.opts.Port), string(raw)); err != nil {
		return err
	}
	_, _ = fmt.Fprintln(stdout, "ok")
	return nil
}

// memoryEngineInstall writes and starts the aiman-memory unit on this host
// once `docker compose version` answers. serve's reconciler does this by
// itself on a host with user systemd; this is the manual path for the rest.
func memoryEngineInstall(args []string, stdout io.Writer) error {
	if err := noMemoryArgs("install", args); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), remotesvc.OpTimeout)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "docker", "compose", "version").CombinedOutput(); err != nil {
		return fmt.Errorf("docker compose is not available: %w: %s", err, out)
	}
	cmd := exec.CommandContext(ctx, "bash", "-c", remotesvc.StartScript(remotesvc.KindMemory)) //nolint:gosec // G204: the script is built from constants
	cmd.Stdout, cmd.Stderr = stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("start %s: %w", remotesvc.KindMemory.Unit(), err)
	}
	_, _ = fmt.Fprintf(stdout, "started %s.service\n", remotesvc.KindMemory.Unit())
	return nil
}
