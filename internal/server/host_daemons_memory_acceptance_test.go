package server

// Acceptance tests for the shared-memory design (piece M1). Do not edit.
//
// host.logs and host.restart accept the memory engine (spec 3.6).

import (
	"strings"
	"testing"
)

func TestHostLogsAndRestartAcceptMemory(t *testing.T) {
	f := &fakeDaemons{lines: []string{"memory: api healthy"}, outcome: RestartOutcome{Accepted: true}}
	srv := daemonServer(t, f)

	var logs hostLogsResult
	rpcOK(t, srv, "", "host.logs", map[string]any{"daemon": "memory", "lines": 20}, &logs)
	if logs.Daemon != "memory" || len(f.logKinds) != 1 || f.logKinds[0] != "memory" {
		t.Fatalf("logs = %+v, control saw %v", logs, f.logKinds)
	}

	var res hostRestartResult
	rpcOK(t, srv, "", "host.restart", map[string]any{"daemon": "memory"}, &res)
	if !res.Accepted || res.Daemon != "memory" || len(f.restarts) != 1 || f.restarts[0] != "memory" {
		t.Fatalf("restart = %+v, control saw %v", res, f.restarts)
	}

	for _, m := range []string{"host.logs", "host.restart"} {
		wantCode(t, rpc(t, srv, hostUpdateCaller, m, map[string]any{"daemon": "memory"}), CodeNeedsOperator)
		resp := rpc(t, srv, "", m, map[string]any{"daemon": "sshd"})
		wantCode(t, resp, CodeInvalidParams)
		if !strings.Contains(resp.Error.Message, "memory") {
			t.Errorf("%s refusal %q does not list memory", m, resp.Error.Message)
		}
	}
}
