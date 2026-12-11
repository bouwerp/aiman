package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/server"
)

// memoryHookBudget bounds a whole aiman memory hook run: a hook must never
// hold the agent up.
const memoryHookBudget = 3 * time.Second

// memoryHookQueryRunes is the longest recall query, in runes.
const memoryHookQueryRunes = 2000

// memoryPackPrefix is how serve's pack text starts; anything else is never
// handed to the model.
const memoryPackPrefix = "[aiman] memory:"

const memoryUsage = `usage: aiman memory <subcommand>
  hook --vendor V --event E
  eval --split T [flags]
Notes are aiman context: put, find, get, pack, stats.`

// runMemory routes aiman memory: only hook and eval remain; notes live
// under aiman context.
func runMemory(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, memoryUsage)
		return errUsage
	}
	switch args[0] {
	case "hook":
		return runMemoryHook(args[1:], stdout)
	case "eval":
		return runMemoryEval(args[1:], stdout)
	case "-h", "--help", "help":
		_, _ = fmt.Fprintln(stdout, memoryUsage)
		return nil
	}
	fmt.Fprintln(os.Stderr, memoryUsage)
	return errUsage
}

// runMemoryHook is aiman memory hook --vendor V --event E: the Go half of
// memory-hook.sh and the plugins. At SessionStart it asks serve for one notes
// pack; any other event makes no call. Every failure is silent and returns
// nil: a hook never fails the agent.
func runMemoryHook(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("memory hook", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	vendor := fs.String("vendor", "", "")
	event := fs.String("event", "", "")
	if fs.Parse(args) != nil {
		return nil
	}
	deadline := time.Now().Add(memoryHookBudget)
	// Read the payload whatever the event, so the agent's write never meets a
	// closed pipe.
	payload, _ := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	id := strings.TrimSpace(os.Getenv("AIMAN_ID"))
	if id == "" || !memoryHookVendor(*vendor) {
		return nil
	}
	if *event != "SessionStart" {
		return nil
	}
	// The task is the prompt, else the head of the task file. Serve reads the
	// session from the connection, so none is sent.
	params := map[string]any{}
	if task := memoryHookQuery(payload); task != "" {
		params["task"] = task
	}
	raw, err := memoryHookCall(deadline, "context.pack", params)
	if err != nil {
		return nil
	}
	var res struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &res) != nil || !strings.HasPrefix(res.Text, memoryPackPrefix) {
		return nil
	}
	out, err := agenthook.MemoryHookOutput(*vendor, "SessionStart", res.Text)
	if err != nil || len(out) == 0 {
		return nil
	}
	_, _ = stdout.Write(out)
	return nil
}

func memoryHookVendor(v string) bool {
	switch v {
	case agenthook.MemoryVendorClaude, agenthook.MemoryVendorCodex, agenthook.MemoryVendorGrok,
		agenthook.MemoryVendorQwen, agenthook.MemoryVendorText:
		return true
	}
	return false
}

// memoryHookQuery is the task: the payload's prompt when not blank, else the head of
// .aiman_task.md in the payload's cwd (else the working directory).
func memoryHookQuery(payload []byte) string {
	var p struct {
		Prompt string `json:"prompt"`
		Cwd    string `json:"cwd"`
	}
	_ = json.Unmarshal(payload, &p)
	if q := strings.TrimSpace(p.Prompt); q != "" {
		return cutRunes(q, memoryHookQueryRunes)
	}
	dir := p.Cwd
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return ""
		}
		dir = wd
	}
	f, err := os.Open(filepath.Join(dir, ".aiman_task.md")) //nolint:gosec // G304: the agent's own task file
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	head, err := io.ReadAll(io.LimitReader(f, memoryHookQueryRunes*utf8.UTFMax))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(cutRunes(string(head), memoryHookQueryRunes))
}

// cutRunes keeps at most n whole runes of s; a rune cut short at the end of
// s (a read that stopped mid-rune) is dropped.
func cutRunes(s string, n int) string {
	i, count := 0, 0
	for i < len(s) && count < n {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size <= 1 && !utf8.FullRuneInString(s[i:]) {
			break
		}
		i += size
		count++
	}
	return s[:i]
}

// memoryHookCall makes one serve call that ends by deadline. A refusal, an
// unreachable serve or a late answer is an error and prints nothing.
func memoryHookCall(deadline time.Time, method string, params map[string]any) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	sock, err := socketPath()
	if err != nil {
		return nil, err
	}
	wait := time.Until(deadline)
	if wait <= 0 {
		return nil, errMemoryHookTimeout
	}
	type answer struct {
		raw json.RawMessage
		err error
	}
	done := make(chan answer, 1)
	go func() {
		resp, err := server.CallRawWait(sock, method, raw, wait)
		switch {
		case err != nil:
			done <- answer{err: err}
		case resp.Error != nil:
			done <- answer{err: errMemoryHookRefused}
		default:
			b, merr := json.Marshal(resp.Result)
			done <- answer{raw: b, err: merr}
		}
	}()
	// The client retries once on server_busy, which could outlast the budget.
	select {
	case a := <-done:
		return a.raw, a.err
	case <-time.After(wait):
		return nil, errMemoryHookTimeout
	}
}

var (
	errMemoryHookTimeout = errors.New("memory hook: out of time")
	errMemoryHookRefused = errors.New("memory hook: refused")
)
