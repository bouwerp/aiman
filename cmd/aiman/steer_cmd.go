package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/bouwerp/aiman/internal/agenthook"
	"github.com/bouwerp/aiman/internal/server"
)

func steerUsage() error {
	fmt.Fprintf(os.Stderr, "Usage: aiman steer claim --hook claude|codex|copilot|grok|agy|text   (hook payload on stdin)\n")
	fmt.Fprintf(os.Stderr, "       aiman steer ack <lease>\n")
	return errUsage
}

// runSteer is aiman steer: the hook half of steering-note injection. claim
// never fails the agent's tool call, so every error prints nothing and exits 0.
func runSteer(args []string, getenv func(string) string) error {
	if len(args) == 0 {
		return steerUsage()
	}
	switch args[0] {
	case "claim":
		if len(args) != 3 || args[1] != "--hook" {
			return steerUsage()
		}
		steerClaimHook(os.Stdin, os.Stdout, getenv, args[2], callSteerMethod)
		return nil
	case "ack":
		if len(args) != 2 || strings.TrimSpace(args[1]) == "" {
			return steerUsage()
		}
		_, err := callSteerMethod("steer.ack", map[string]any{"lease": args[1]})
		return err
	}
	return steerUsage()
}

// steerClaimHook claims the session's queued notes for a hook and prints the
// vendor's output. It acks the lease only after the whole output was written,
// so a failed write leaves the lease to expire and the notes to be redelivered.
// With vendor text it prints {"lease","text"} and leaves the ack to the plugin.
// It always returns 0 (the signature is the hook's exit code).
//
//nolint:unparam // a hook never fails the agent's tool call
func steerClaimHook(stdin io.Reader, stdout io.Writer, getenv func(string) string, vendor string, call ciCaller) int {
	id := strings.TrimSpace(getenv("AIMAN_ID"))
	if id == "" {
		return 0
	}
	event := ""
	if vendor != agenthook.SteerVendorText {
		// An unknown vendor can never print; do not claim for it.
		if _, err := agenthook.SteerHookOutput(vendor, "", "x"); err != nil {
			return 0
		}
		if payload, err := io.ReadAll(io.LimitReader(stdin, 1<<20)); err == nil {
			var p struct {
				Event string `json:"hook_event_name"`
			}
			_ = json.Unmarshal(payload, &p)
			event = p.Event
		}
	}
	raw, err := call("steer.claim", map[string]any{"session": id, "vendor": vendor, "event": event})
	if err != nil {
		return 0
	}
	var res struct {
		Lease string `json:"lease"`
		Text  string `json:"text"`
	}
	if json.Unmarshal(raw, &res) != nil || res.Lease == "" || res.Text == "" {
		return 0
	}
	if vendor == agenthook.SteerVendorText {
		out, err := json.Marshal(map[string]string{"lease": res.Lease, "text": res.Text})
		if err == nil {
			_, _ = stdout.Write(append(out, '\n'))
		}
		return 0
	}
	out, err := agenthook.SteerHookOutput(vendor, event, res.Text)
	if err != nil || len(out) == 0 {
		return 0
	}
	if n, err := stdout.Write(out); err != nil || n != len(out) {
		return 0
	}
	_, _ = call("steer.ack", map[string]any{"lease": res.Lease})
	return 0
}

// callSteerMethod is callCIMethod without the CLI error line on stderr: a
// hook that cannot reach serve stays silent.
func callSteerMethod(method string, params map[string]any) (json.RawMessage, error) {
	raw, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	sock, err := socketPath()
	if err != nil {
		return nil, err
	}
	resp, err := server.CallRaw(sock, method, raw)
	if err != nil {
		return nil, err
	}
	if resp.Error != nil {
		return nil, errors.New(resp.Error.Message)
	}
	return json.Marshal(resp.Result)
}
