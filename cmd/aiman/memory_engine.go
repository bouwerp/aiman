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
			Dir:         engine.DefaultDir(home),
			Port:        m.PortOrDefault(),
			LLMProvider: m.LLMProviderEffective(),
			LLMModel:    m.LLMModelOrDefault(),
		},
	}, nil
}

// memoryLLMKey reads Pi's Anthropic key when the engine runs with
// anthropic. With no key it switches opts to provider none and says so once.
func memoryLLMKey(s *memoryEngineSetup) string {
	for _, w := range s.cfg.Memory.MemoryWarnings() {
		log.Printf("memory: %s", w)
	}
	key, opts, why := memoryEngineKey(s.home, s.opts)
	if why != "" {
		log.Printf("memory: %s", why)
	}
	s.opts = opts
	return key
}

// memoryEngineKey is memoryLLMKey without the logging: the key and options
// the engine runs with, and why the provider fell back to none ("" when it
// did not). serve's reconciler calls it on every step.
func memoryEngineKey(home string, opts engine.Options) (string, engine.Options, string) {
	if opts.LLMProvider != config.MemoryLLMAnthropic {
		return "", opts, ""
	}
	key, ok, err := sharedkeys.PiAnthropicKey(home)
	if err != nil {
		return "", withNoLLM(opts), "reading Pi's auth: " + err.Error()
	}
	if !ok {
		return "", withNoLLM(opts), "no Anthropic API key in Pi's auth; retain is held until one exists"
	}
	return key, opts, ""
}

func withNoLLM(o engine.Options) engine.Options {
	o.LLMProvider = config.MemoryLLMNone
	return o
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
