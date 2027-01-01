package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/bouwerp/aiman/internal/server"
)

// rpcMethods is the one allowlist of agent API methods the laptop may call
// through `aiman rpc`. Methods that only the host's own agents may call (for
// example todo.mirror) must never be added.
var rpcMethods = map[string]bool{
	"session.register":        true,
	"repo.attach":             true,
	"repo.approve":            true,
	"repo.refuse":             true,
	"local_models.list":       true,
	"local_models.detect":     true,
	"local_models.add":        true,
	"local_models.set":        true,
	"local_models.remove":     true,
	"artifact.list":           true,
	"artifact.get":            true,
	"artifact.defaults":       true,
	"artifact.defaults_set":   true,
	"secret.set":              true,
	"secret.list":             true,
	"secret.delete":           true,
	"file.put_start":          true,
	"file.put_chunk":          true,
	"file.put_finish":         true,
	"file.list":               true,
	"file.get":                true,
	"file.delete":             true,
	"session.move":            true,
	"session.pin":             true,
	"session.rename":          true,
	"session.terminate":       true,
	"session.revive":          true,
	"session.get":             true,
	"session.children":        true,
	"session.log":             true,
	"session.transcript":      true,
	"session.transcript_item": true,
	"session.process_output":  true,
	"todo.get":                true,
	"todo.summary":            true,
	"todo.add":                true,
	"todo.update":             true,
	"todo.move":               true,
	"todo.remove":             true,
	"todo.ensure_done":        true,
	"todo.gate":               true,
	"todo.approve_design":     true,
	"todo.approve_review":     true,
	"steer.send":              true,
	"steer.claim":             true,
	"steer.ack":               true,
	"handover.write":          true,
	"handover.point":          true,
	"usage.get":               true,
	"limits.get":              true,
	"context.put":             true,
	"context.find":            true,
	"context.stats":           true,
	"context.forget":          true,
	"context.verify":          true,
	"ci.get":                  true,
	"ci.watch":                true,
	"verify.start":            true,
	"verify.status":           true,
	"resources.get":           true,
	"resources.settings":      true,
	"resources.settings_set":  true,
	"session.limits":          true,
	"agents.status":           true,
	"agents.update":           true,
	"agents.install":          true,
	"agents.move_prefix":      true,
	"agents.models":           true,
	"overview.get":            true,
	"overview.list":           true,
	"overview.run":            true,
	"feed.status":             true,
	"feed.batches":            true,
	"feed.events":             true,
	"feed.search":             true,
	"feed.event":              true,
	"feed.insights":           true,
	"feed.intel":              true,
	"feed.stats":              true,
	"feed.sources":            true,
	"feed.source_add":         true,
	"feed.source_set":         true,
	"feed.source_remove":      true,
	"feed.source_test":        true,
	"feed.source_backfill":    true,
	"feed.source_purge":       true,
	"feed.source_dryrun":      true,
	"harness.status":          true,
	"harness.verdict":         true,
	// The laptop's harness console calls these through the RPC stream.
	"harness.list":          true,
	"harness.logs":          true,
	"harness.capture":       true,
	"harness.aws_calls":     true,
	"session.events_since":  true,
	"harness.check":         true,
	"harness.up":            true,
	"harness.down":          true,
	"harness.debug":         true,
	"harness.files":         true,
	"harness.file":          true,
	"harness.evm_txs":       true,
	"harness.evm_trace":     true,
	"harness.db":            true,
	"harness.aws_plan":      true,
	"harness.aws":           true,
	"harness.aws_write":     true,
	"harness.share":         true,
	"harness.unshare":       true,
	"harness.share_get":     true,
	"gateway.announce":      true,
	"harness.image_status":  true,
	"harness.image_approve": true,
	// The TUI's AWS page starts serve's device sign-in. serve still refuses a
	// session caller for aws.login_start, so this widens no agent.
	"aws.status":              true,
	"aws.login_start":         true,
	"aws.login_status":        true,
	"aws.login_code":          true,
	"aws.logout":              true,
	"aws.console_refresh":     true,
	"aws.setup_script":        true,
	"aws.mint_spec":           true,
	"aws.session_policy_spec": true,
	"aws.grants_changed":      true,
	"aws.credentials_put":     true,

	// Google: serve refuses client_set, auth_start and logout from a session
	// caller.
	"google.status":          true,
	"google.client_set":      true,
	"google.auth_start":      true,
	"google.logout":          true,
	"google.meet_list":       true,
	"google.meet_transcript": true,
	"google.calendar_list":   true,
	"google.drive_search":    true,
	"google.drive_read":      true,
	"google.gmail_search":    true,
	"google.gmail_thread":    true,
}

// rpcParams validates the method and params. It passes the bytes through
// untouched: authorship ("as") is decided by the server, not here.
func rpcParams(method string, raw []byte) ([]byte, error) {
	if !rpcMethods[method] {
		return nil, fmt.Errorf("unknown method %q", method)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, errors.New("params must be a JSON object")
	}
	return raw, nil
}

// runRPC implements `aiman rpc METHOD --params-stdin`. It prints the whole
// server response as one compact JSON line and fails when the answer is an
// error. `aiman rpc --stream` carries many calls over one process instead.
func runRPC(args []string, stdin io.Reader, getenv func(string) string) error {
	_ = getenv
	if len(args) == 1 && args[0] == "--stream" {
		return runRPCStream(stdin, os.Stdout)
	}
	if len(args) != 2 || args[1] != "--params-stdin" {
		writeCLIError(server.CodeInvalidParams, "usage: aiman rpc METHOD --params-stdin")
		return errUsage
	}
	method := args[0]
	raw, err := io.ReadAll(stdin)
	if err != nil {
		writeCLIError(server.CodeInvalidParams, err.Error())
		return err
	}
	params, err := rpcParams(method, raw)
	if err != nil {
		writeCLIError(server.CodeInvalidParams, err.Error())
		return err
	}
	sock, err := socketPath()
	if err != nil {
		writeCLIError(server.CodeServerNotRunning, err.Error())
		return err
	}
	resp, err := server.CallRaw(sock, method, params)
	if err != nil {
		writeCLIError(server.CodeServerNotRunning, err.Error())
		return err
	}
	line, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	fmt.Printf("%s\n", line)
	if resp.Error != nil {
		return errors.New(resp.Error.Message)
	}
	return nil
}
