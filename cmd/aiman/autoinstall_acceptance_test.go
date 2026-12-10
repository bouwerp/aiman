// Acceptance tests for the agent-install design (piece I2). Do not edit.

package main

import (
	"context"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/agentupdate"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// freehandHost fakes a host where freehand is missing until its uv tool
// install runs. uv is present, so the bootstrap is a no-op.
type freehandHost struct {
	mu        sync.Mutex
	installed bool
	fail      bool
	installs  int
}

func (h *freehandHost) Run(_ context.Context, c agentupdate.Command) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	j := strings.Join(c.Argv, " ")
	switch {
	case strings.Contains(j, "astral.sh"):
		if h.fail {
			return "curl: (6) could not resolve host\n", errors.New("exit status 6")
		}
		return "", nil
	case len(c.Argv) > 2 && c.Argv[0] == "uv" && c.Argv[1] == "tool" && c.Argv[2] == "install":
		h.installs++
		h.installed = true
		return "installed\n", nil
	case strings.Contains(j, "command -v freehand"):
		if h.installed {
			return "/home/u/.local/share/uv/tools/freehand-ai/bin/freehand\n", nil
		}
		return "", errors.New("exit status 1")
	case j == "freehand --version":
		if h.installed {
			return "0.1.1\n", nil
		}
	}
	return "", errors.New("exit status 127")
}

type noLatest struct{}

func (noLatest) Get(context.Context, string) ([]byte, error) { return nil, errors.New("offline") }

func freehandManager(t *testing.T, cfg config.AgentUpdateConfig, h *freehandHost) *agentupdate.Manager {
	t.Helper()
	m := newAgentUpdates(cfg, t.TempDir(), agentUpdateDeps{Exec: h, HTTP: noLatest{}, Logf: t.Logf, Home: "/home/u", Version: "v0.86.0"})
	freehand, ok := agentupdate.Lookup("freehand")
	if !ok {
		t.Fatal("freehand missing from the catalog")
	}
	m.Entries = []agentupdate.Entry{freehand}
	return m
}

func TestAutoInstallNewAgentUpdatesPolicy(t *testing.T) {
	cases := []struct {
		name     string
		install  []string
		want     []string
		explicit bool
	}{
		{"unset", nil, []string{"freehand"}, false},
		{"empty", []string{}, []string{}, true},
		{"list", []string{"freehand", "deepcode"}, []string{"freehand", "deepcode"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newAgentUpdates(config.AgentUpdateConfig{Install: tc.install}, t.TempDir(), agentUpdateDeps{Logf: t.Logf})
			if !slices.Equal(m.Policy.Install, tc.want) || len(m.Policy.Install) != len(tc.want) {
				t.Fatalf("Policy.Install = %#v, want %#v", m.Policy.Install, tc.want)
			}
			if m.Policy.InstallExplicit != tc.explicit {
				t.Fatalf("Policy.InstallExplicit = %v, want %v", m.Policy.InstallExplicit, tc.explicit)
			}
		})
	}
	// An invalid mode or window keeps the install list.
	bad := newAgentUpdates(config.AgentUpdateConfig{Mode: "sometimes", Window: "nope", Install: []string{"deepcode"}}, t.TempDir(), agentUpdateDeps{Logf: t.Logf})
	if !slices.Equal(bad.Policy.Install, []string{"deepcode"}) || !bad.Policy.InstallExplicit {
		t.Fatalf("fallback policy lost the install list: %+v", bad.Policy)
	}
}

func TestAutoInstallNewAgentUpdatesVersionAndPressure(t *testing.T) {
	open := false
	m := newAgentUpdates(config.AgentUpdateConfig{}, t.TempDir(), agentUpdateDeps{
		Logf:         t.Logf,
		Version:      "v0.86.0",
		PressureOpen: func() bool { return open },
	})
	if m.Version != "v0.86.0" {
		t.Fatalf("Version = %q", m.Version)
	}
	if m.PressureOpen == nil || m.PressureOpen() {
		t.Fatal("PressureOpen not wired from deps")
	}
	open = true
	if !m.PressureOpen() {
		t.Fatal("PressureOpen does not read the gate")
	}
}

func TestAutoInstallNotifyModeMissingText(t *testing.T) {
	h := &freehandHost{}
	m := freehandManager(t, config.AgentUpdateConfig{Mode: "notify", Install: []string{"freehand"}}, h)
	n := &fakeNotifier{}
	wireAgentUpdateNotify(context.Background(), m, n, "regent")
	if m.OnMissing == nil {
		t.Fatal("wireAgentUpdateNotify did not set OnMissing")
	}
	m.Sweep(context.Background())
	m.Sweep(context.Background())
	m.Wait()
	want := []string{"|freehand|agent_update|freehand is not installed on regent (press i on Agents)"}
	if !slices.Equal(n.sent, want) {
		t.Fatalf("sent %q, want %q", n.sent, want)
	}
	if h.installs != 0 {
		t.Fatal("notify mode installed")
	}
}

func TestAutoInstallNotifyModeDefaultListSilent(t *testing.T) {
	h := &freehandHost{}
	m := freehandManager(t, config.AgentUpdateConfig{Mode: "notify"}, h)
	n := &fakeNotifier{}
	wireAgentUpdateNotify(context.Background(), m, n, "regent")
	m.Sweep(context.Background())
	m.Wait()
	if len(n.sent) != 0 {
		t.Fatalf("default list notified: %q", n.sent)
	}
}

func TestAutoInstallNotifiesInstallTexts(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail bool
		want string
	}{
		{"ok", false, "|freehand|agent_update|installed freehand 0.1.1 on regent"},
		{"failed", true, "|freehand|agent_update|freehand install failed: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := &freehandHost{fail: tc.fail}
			m := freehandManager(t, config.AgentUpdateConfig{Mode: "auto"}, h)
			n := &fakeNotifier{}
			wireAgentUpdateNotify(context.Background(), m, n, "regent")
			m.InstallDue(context.Background())
			m.Wait()
			if len(n.sent) != 1 || !strings.HasPrefix(n.sent[0], tc.want) {
				t.Fatalf("sent %q, want one starting %q", n.sent, tc.want)
			}
		})
	}
}

func TestAutoInstallCountsAsLongCall(t *testing.T) {
	h := &freehandHost{}
	block := make(chan struct{})
	blocked := &blockingExec{base: h, block: block, started: make(chan struct{}, 4)}
	m := newAgentUpdates(config.AgentUpdateConfig{Mode: "auto"}, t.TempDir(), agentUpdateDeps{Exec: blocked, HTTP: noLatest{}, Logf: t.Logf, Home: "/home/u"})
	freehand, _ := agentupdate.Lookup("freehand")
	m.Entries = []agentupdate.Entry{freehand}

	inflight := 2
	long := hostLongCalls(func() int { return inflight }, m)
	if got := long(); got != 2 {
		close(block)
		t.Fatalf("idle long calls = %d, want 2", got)
	}
	m.InstallDue(context.Background())
	select {
	case <-blocked.started:
	case <-time.After(10 * time.Second):
		close(block)
		m.Wait()
		t.Fatal("InstallDue started no install")
	}
	if got := long(); got != 3 {
		close(block)
		m.Wait()
		t.Fatalf("long calls during an install = %d, want 3", got)
	}
	close(block)
	m.Wait()
	if got := long(); got != 2 {
		t.Fatalf("long calls after the install = %d, want 2", got)
	}
	if got := hostLongCalls(func() int { return 1 }, nil)(); got != 1 {
		t.Fatalf("nil manager long calls = %d, want 1", got)
	}
}

// blockingExec blocks install commands until block closes.
type blockingExec struct {
	base    agentupdate.Executor
	block   chan struct{}
	started chan struct{}
}

func (b *blockingExec) Run(ctx context.Context, c agentupdate.Command) (string, error) {
	j := strings.Join(c.Argv, " ")
	if strings.Contains(j, "astral.sh") || strings.HasPrefix(j, "uv tool install") {
		select {
		case b.started <- struct{}{}:
		default:
		}
		<-b.block
	}
	return b.base.Run(ctx, c)
}

// The host update gate honours only Busy[0] after MaxDefer, so the running
// install count must be part of it.
func TestAutoInstallServeBusyFirstIsLongCalls(t *testing.T) {
	src, err := os.ReadFile("serve.go")
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`Busy:\s*\[\]func\(\)\s*int\{\s*hostLongCalls\(\s*srv\.Inflight\s*,\s*agentUpdates\s*\)`)
	if !re.Match(src) {
		t.Fatal("serve.go: the host update Busy list must start with hostLongCalls(srv.Inflight, agentUpdates)")
	}
	if !regexp.MustCompile(`PressureOpen:\s*srv\.PressureOpen`).Match(src) {
		t.Fatal("serve.go: newAgentUpdates must get PressureOpen: srv.PressureOpen")
	}
	if !regexp.MustCompile(`Version:\s*version`).Match(src) {
		t.Fatal("serve.go: newAgentUpdates must get Version: version")
	}
}
