package ui

// Acceptance tests for the serve-revive design (piece P3). Do not edit.
//
// Contract assumed:
//
//	// reviveRPC calls a method on a remote's serve (usecase.ServeRPC). Tests replace it.
//	var reviveRPC func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error)
//	// laptopRevive is usecase.ReviveIfNeeded over ssh, kept for a serve
//	// without session.revive. Tests replace it.
//	var laptopRevive func(ctx context.Context, r config.Remote, s *domain.Session, opts usecase.ReviveOptions) (bool, error)
//
// The attach key ("a" / ctrl+s) calls session.revive {session: <id>} before it
// returns, then attaches. An error wrapping usecase.ErrRPCUnsupported falls back
// to laptopRevive; any other error shows on the error view and does not attach.
// After a serve revive the TUI calls nothing else (no handover.point).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/usecase"
)

type reviveCall struct {
	method string
	params map[string]any
}

type reviveFakes struct {
	mu      sync.Mutex
	rpc     []reviveCall
	laptop  int
	rpcErr  error
	revived bool
}

func (f *reviveFakes) methods() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, 0, len(f.rpc))
	for _, c := range f.rpc {
		out = append(out, c.method)
	}
	return out
}

func installReviveFakes(t *testing.T, f *reviveFakes) {
	t.Helper()
	prevRPC, prevLaptop := reviveRPC, laptopRevive
	reviveRPC = func(_ context.Context, _ config.Remote, method string, params any) (json.RawMessage, error) {
		raw, _ := json.Marshal(params)
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		f.mu.Lock()
		f.rpc = append(f.rpc, reviveCall{method: method, params: p})
		err := f.rpcErr
		f.mu.Unlock()
		if err != nil {
			return nil, err
		}
		return json.RawMessage(fmt.Sprintf(`{"type":"session","session":{"id":"rvui-1"},"revived":%v}`, f.revived)), nil
	}
	laptopRevive = func(context.Context, config.Remote, *domain.Session, usecase.ReviveOptions) (bool, error) {
		f.mu.Lock()
		f.laptop++
		f.mu.Unlock()
		return true, nil
	}
	t.Cleanup(func() { reviveRPC, laptopRevive = prevRPC, prevLaptop })
}

func reviveUIModel(t *testing.T) *Model {
	t.Helper()
	return newTestModelWithSession(t, domain.Session{
		ID: "rvui-1", RemoteHost: "devbox", TerminalName: "rv-term", Name: "rv",
		Backend: domain.BackendPTY, AgentName: "claude", AgentSessionID: "stored-1",
		Status: domain.SessionStatusActive, WorkingDirectory: "/w/rvui-1",
	})
}

func TestReviveViaServeAttachCallsSessionRevive(t *testing.T) {
	for _, revived := range []bool{true, false} {
		f := &reviveFakes{revived: revived}
		installReviveFakes(t, f)
		m := reviveUIModel(t)

		newModel, cmd, handled := m.handleSessionActionKey(pressKey("a"))
		if !handled {
			t.Fatal("attach key not handled")
		}
		got := f.methods()
		if len(got) != 1 || got[0] != "session.revive" {
			t.Fatalf("revived=%v: serve calls = %v, want exactly [session.revive]", revived, got)
		}
		if f.rpc[0].params["session"] != "rvui-1" {
			t.Fatalf("params = %v, want session rvui-1", f.rpc[0].params)
		}
		if f.laptop != 0 {
			t.Fatal("the laptop revive ran although serve answered")
		}
		if cmd == nil {
			t.Fatal("no attach command after the revive")
		}
		nm := newModel.(*Model)
		if nm.state != viewStateLoading || nm.loadingNext != viewStateMain {
			t.Fatalf("state = %v next %v, want the connecting screen", nm.state, nm.loadingNext)
		}
	}
}

func TestReviveViaServeOldServeFallsBackToLaptop(t *testing.T) {
	f := &reviveFakes{rpcErr: fmt.Errorf("serve: %w", usecase.ErrRPCUnsupported)}
	installReviveFakes(t, f)
	m := reviveUIModel(t)

	newModel, cmd, _ := m.handleSessionActionKey(pressKey("a"))
	if f.laptop != 1 {
		t.Fatalf("laptop revives = %d, want 1 for an old serve", f.laptop)
	}
	if cmd == nil {
		t.Fatal("no attach command after the laptop revive")
	}
	if nm := newModel.(*Model); nm.state != viewStateLoading {
		t.Fatalf("state = %v, want the connecting screen", nm.state)
	}
}

func TestReviveViaServeErrorDoesNotAttach(t *testing.T) {
	f := &reviveFakes{rpcErr: errors.New("revive_needs_restart: no agent session id; run aiman session restart")}
	installReviveFakes(t, f)
	m := reviveUIModel(t)

	newModel, _, _ := m.handleSessionActionKey(pressKey("a"))
	nm := newModel.(*Model)
	if nm.state != viewStateError || nm.lastError == "" {
		t.Fatalf("state = %v error %q, want the error view", nm.state, nm.lastError)
	}
	if f.laptop != 0 {
		t.Fatal("a serve refusal fell back to the laptop revive")
	}
}

// After serve revived the session the TUI queues no handover pointer of its
// own: serve decides that.
func TestReviveViaServeNoHandoverPoint(t *testing.T) {
	f := &reviveFakes{revived: true}
	installReviveFakes(t, f)
	m := reviveUIModel(t)
	m.handleSessionActionKey(pressKey("ctrl+s"))
	for _, method := range f.methods() {
		if method == "handover.point" || method == "handover.write" {
			t.Fatalf("the TUI called %s after a serve revive", method)
		}
	}
	if got := f.methods(); len(got) != 1 {
		t.Fatalf("serve calls = %v, want only session.revive", got)
	}
}

func TestReviveViaServeLegacyRowCallsNothing(t *testing.T) {
	f := &reviveFakes{}
	installReviveFakes(t, f)
	m := newTestModelWithSession(t, domain.Session{
		ID: "old-1", RemoteHost: "devbox", TerminalName: "old", Backend: domain.BackendLegacyTmux,
		Status: domain.SessionStatusInactive,
	})
	m.handleSessionActionKey(pressKey("a"))
	if len(f.methods()) != 0 || f.laptop != 0 {
		t.Fatalf("a legacy row reached revive: rpc %v laptop %d", f.methods(), f.laptop)
	}
}
