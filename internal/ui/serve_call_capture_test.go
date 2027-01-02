package ui

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/bouwerp/aiman/internal/infra/config"
)

// A command reads overviewRPC and feedRPC when it is built, not when it runs.
// runThroughUpdate leaves a slow command running after its wait, and the next
// test then replaces the variable: a command that read the variable in its
// own goroutine raced with that write (TestOverviewBannerStatesFromTheStartupRead
// failed under -race in CI). These tests build a command with fake A, replace
// the variable with fake B, then run the command: it must call A.

// swapCall sets *v to a fake that counts its calls and restores *v at cleanup.
func swapCall(t *testing.T, v *serveCall) *atomic.Int32 {
	t.Helper()
	prev := *v
	t.Cleanup(func() { *v = prev })
	var n atomic.Int32
	*v = func(context.Context, config.Remote, string, any) (json.RawMessage, error) {
		n.Add(1)
		return json.RawMessage(`{}`), errors.New("fake")
	}
	return &n
}

func TestServeCallCapturedWhenBuilt(t *testing.T) {
	host := "10.0.1.5"
	cases := []struct {
		name  string
		v     *serveCall
		build func(m *Model) tea.Cmd
	}{
		{"overview status", &overviewRPC, func(m *Model) tea.Cmd { return m.overviewStatusCmd(host) }},
		{"overview get", &overviewRPC, func(m *Model) tea.Cmd { return m.overviewGetCmd(twoRemoteCfg().Remotes[0]) }},
		{"overview run", &overviewRPC, func(*Model) tea.Cmd { return overviewRunCmd(twoRemoteCfg().Remotes[0]) }},
		{"feed read background", &feedRPC, func(m *Model) tea.Cmd { return m.feedReadCmd(host, false) }},
		{"feed read foreground", &feedRPC, func(m *Model) tea.Cmd { return m.feedReadCmd(host, true) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := swapCall(t, tc.v)
			m := NewModel(twoRemoteCfg(), nil, nil, &mockSessionRepo{}, nil, nil, nil)
			cmd := tc.build(m)
			if cmd == nil {
				t.Fatal("no command built")
			}
			b := swapCall(t, tc.v)
			cmd()
			if a.Load() != 1 || b.Load() != 0 {
				t.Fatalf("calls: built-with fake %d, replaced-with fake %d; want 1 and 0", a.Load(), b.Load())
			}
		})
	}
}
