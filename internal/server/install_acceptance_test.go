// Acceptance tests for the agent-install design (piece I1). Do not edit.

package server

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bouwerp/aiman/internal/agentupdate"
)

// installHost fakes a host with npm and no deepcode. Install commands are
// recorded and fail, so nothing lands.
type installHost struct {
	mu  sync.Mutex
	ran []string
}

func (h *installHost) Run(_ context.Context, c agentupdate.Command) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	j := strings.Join(c.Argv, " ")
	switch {
	case strings.Contains(j, "command -v npm"):
		return "/usr/bin/npm\n", nil
	case j == "npm --version":
		return "10.9.0\n", nil
	case strings.Contains(j, "config get prefix"), strings.Contains(j, "prefix -g"):
		return "/usr\n", nil
	case strings.Contains(j, "config get ignore-scripts"):
		return "false\n", nil
	case strings.HasPrefix(j, "npm install"):
		h.ran = append(h.ran, j)
		return "npm ERR! offline\n", errors.New("exit status 1")
	}
	return "", errors.New("exit status 127")
}

func (h *installHost) installs() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.ran...)
}

func installServer(t *testing.T) (*Server, *agentupdate.Manager, *installHost) {
	t.Helper()
	srv := New(nil, testRepo(t), nil, nil, nil, nil, "test")
	host := &installHost{}
	deepcode, _ := agentupdate.Lookup("deepcode")
	pol, err := agentupdate.NewPolicy("notify", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	m := &agentupdate.Manager{
		Prober:    &agentupdate.Prober{Exec: host, HTTP: agentHTTP{}},
		Runner:    agentupdate.NewRunner(host, filepath.Join(dir, "agent-updates.log")),
		Entries:   []agentupdate.Entry{deepcode},
		StatePath: filepath.Join(dir, "agent-versions.json"),
		Policy:    pol,
		Home:      "/home/u",
		RootOwned: func(p string) bool { return strings.HasPrefix(p, "/usr") },
		Sessions:  srv.LiveAgentSessions,
		Logf:      t.Logf,
	}
	srv.SetAgentUpdates(m, "regent")
	return srv, m, host
}

func TestAgentsInstallNeedsOperator(t *testing.T) {
	srv, m, host := installServer(t)
	resp := rpc(t, srv, "s1", "agents.install", map[string]any{"agent": "deepcode"})
	m.Wait()
	if resp.Error == nil || resp.Error.Code != CodeNeedsOperator {
		t.Fatalf("session install: %+v / %+v", resp.Error, resp.Result)
	}
	if got := host.installs(); len(got) != 0 {
		t.Fatalf("session install ran %q", got)
	}
}

func TestAgentsInstallUnavailableWithoutManager(t *testing.T) {
	srv := New(nil, testRepo(t), nil, nil, nil, nil, "test")
	resp := rpc(t, srv, "", "agents.install", map[string]any{"agent": "freehand"})
	if resp.Error == nil || resp.Error.Code != CodeUnavailable {
		t.Fatalf("no manager: %+v", resp)
	}
}

func TestAgentsInstallParams(t *testing.T) {
	srv, m, host := installServer(t)
	for _, p := range []map[string]any{{}, {"agent": ""}, {"agent": "nosuch"}} {
		if resp := rpc(t, srv, "", "agents.install", p); resp.Error == nil || resp.Error.Code != CodeInvalidParams {
			t.Fatalf("%v: %+v", p, resp)
		}
	}
	m.Wait()
	if got := host.installs(); len(got) != 0 {
		t.Fatalf("ran %q", got)
	}
}

func TestAgentsInstallRoundTrip(t *testing.T) {
	srv, m, host := installServer(t)
	var res struct {
		Type    string                `json:"type"`
		Host    string                `json:"host"`
		Results []agentupdate.Outcome `json:"results"`
	}
	rpcOK(t, srv, "", "agents.install", map[string]any{"agent": "deepcode"}, &res)
	m.Wait()
	if res.Type != "agents_install" || res.Host != "regent" || len(res.Results) != 1 || res.Results[0].Agent != "deepcode" || !res.Results[0].Accepted {
		t.Fatalf("install %+v", res)
	}
	if got := host.installs(); len(got) != 1 || !strings.Contains(got[0], "@vegamo/deepcode-cli@latest") {
		t.Fatalf("ran %q", got)
	}
}
