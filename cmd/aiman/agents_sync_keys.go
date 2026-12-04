package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/sharedkeys"
)

// syncKeysTimeout bounds one sync: the OpenCode and FreeHand launchers wait
// for it.
const syncKeysTimeout = 30 * time.Second

// runAgentsLocal runs the `aiman agents` subcommands that work on this host's
// files instead of asking serve. handled is false for the others.
func runAgentsLocal(args []string, out io.Writer) (handled bool, err error) {
	if len(args) == 0 {
		return false, nil
	}
	switch args[0] {
	case "sync-keys":
		return true, runAgentsSyncKeys(args[1:], out)
	case "opencode-config":
		return true, runAgentsOpenCodeConfig(args[1:], out)
	}
	return false, nil
}

// syncKeysTargets maps --agent to the sync that copies keys into it.
var syncKeysTargets = map[string]func(context.Context, string, sharedkeys.Runner) (sharedkeys.Summary, error){
	"opencode": sharedkeys.Sync,
	"freehand": sharedkeys.SyncFreehand,
}

// runAgentsSyncKeys is `aiman agents sync-keys --agent opencode|freehand
// [--json]`: Pi's Anthropic key into that agent's store. It prints only the
// counts.
func runAgentsSyncKeys(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("agents sync-keys", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	agentName := fs.String("agent", "", "agent to copy keys into (opencode or freehand)")
	asJSON := fs.Bool("json", false, "print JSON")
	if err := fs.Parse(args); err != nil {
		return errUsage
	}
	sync, ok := syncKeysTargets[*agentName]
	if !ok || fs.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "Usage: aiman agents sync-keys --agent opencode|freehand [--json]")
		return errUsage
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), syncKeysTimeout)
	defer cancel()
	sum, err := sync(ctx, home, execRunner{})
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(sum)
	}
	_, err = fmt.Fprintf(out, "imported %d, unchanged %d, skipped %d\n", sum.Imported, sum.Unchanged, sum.Skipped)
	return err
}

// runAgentsOpenCodeConfig is the hidden `aiman agents opencode-config
// [--model M]` the OpenCode launcher reads OPENCODE_CONFIG_CONTENT from.
func runAgentsOpenCodeConfig(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("agents opencode-config", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	model := fs.String("model", "", "provider/model")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return errUsage
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	cfg, err := agenthook.OpenCodeConfig(home, strings.TrimSpace(*model), os.Getenv("OPENCODE_CONFIG_CONTENT"), os.Getenv("AIMAN_OPENCODE_NO_UPDATE") == "1")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, cfg)
	return err
}

// execRunner runs a sharedkeys command on this host.
type execRunner struct{}

func (execRunner) Run(ctx context.Context, stdin string, argv ...string) (string, error) {
	if len(argv) == 0 {
		return "", errors.New("empty command")
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // G204: argv is one of sharedkeys' fixed opencode and freehand commands
	cmd.Stdin = strings.NewReader(stdin)
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.String(), err
}
