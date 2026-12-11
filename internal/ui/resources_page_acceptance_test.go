package ui

// Acceptance tests for the host-resources design (piece P2). Do not edit.
//
// Contract assumed:
//
//	// resourcesRPC calls a method on a remote's agent API. Tests replace it.
//	var resourcesRPC func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error)
//
//	viewStateResources, (*Model).handleResourcesUpdate(tea.Msg) (tea.Model, tea.Cmd),
//	(*Model).renderResourcesView() string.
//
// R on the Agent API page opens "Resources on <host>" for the selected
// remote and reads resources.settings and resources.get. Rows, top to
// bottom: session memory_high, session memory_max, session memory_swap_max,
// sessions slice memory_high, then one row per running session. e on a field
// row edits it (type, enter keeps it); s saves every edited field with one
// resources.settings_set, sending memory_high and memory_max together. A
// refusal with data.over_max names those sessions, and f resends with force.
// On a session row x sends session.limits {session, clear:true}. esc goes
// back to the Agent API page. Results are routed through routeRemoteServiceMsg.
//
// usecase.RPCError gains `Data json.RawMessage` (serve's Error.Data, kept by
// rpcAnswerResult), so the page can read over_max.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/server"
	"github.com/bouwerp/aiman/internal/usecase"
)

const resourcesSettingsAnswer = `{"type":"resources_settings","source":"operator","supported":true,
 "session":{"memory_high":12884901888,"memory_max":21474836480,"memory_swap_max":1073741824},
 "configured":{"memory_high":"12G","memory_max":"20G"},
 "sessions_slice":{"memory_high":93415538688,"derived":true},
 "user_slice":{"memory_high":111669149696,"memory_max":137438953472},"warnings":[]}`

const resourcesGetAnswer = `{"type":"resources","resources":{"supported":true,
 "sessions":[{"id":"s-1","name":"build-bot","memory_current":5368709120,"memory_high":12884901888,"memory_max":21474836480}],
 "limits":{"memory_high":12884901888,"memory_max":21474836480}}}`

type resCall struct {
	method string
	params map[string]any
}

type resFake struct {
	calls  []resCall
	setErr error
}

func installResourcesFake(t *testing.T) *resFake {
	t.Helper()
	f := &resFake{}
	prev := resourcesRPC
	resourcesRPC = func(_ context.Context, _ config.Remote, method string, params any) (json.RawMessage, error) {
		raw, _ := json.Marshal(params)
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		f.calls = append(f.calls, resCall{method: method, params: p})
		switch method {
		case "resources.settings":
			return json.RawMessage(resourcesSettingsAnswer), nil
		case "resources.get":
			return json.RawMessage(resourcesGetAnswer), nil
		case "resources.settings_set":
			if f.setErr != nil {
				err := f.setErr
				f.setErr = nil
				return nil, err
			}
			return json.RawMessage(strings.Replace(resourcesSettingsAnswer, `"warnings":[]`, `"applied":["s-1"],"warnings":[]`, 1)), nil
		default:
			return json.RawMessage(`{"type":"session_limits","session":"s-1","override":false}`), nil
		}
	}
	t.Cleanup(func() { resourcesRPC = prev })
	return f
}

func (f *resFake) last(method string) (map[string]any, bool) {
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].method == method {
			return f.calls[i].params, true
		}
	}
	return nil, false
}

// drain runs a command and routes every message it yields, batches included.
func resDrain(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			resDrain(m, c)
		}
		return
	}
	if msg == nil {
		return
	}
	if _, next := m.routeRemoteServiceMsg(msg); next != nil {
		resDrain(m, next)
	}
}

func resourcesPage(t *testing.T) (*Model, *resFake) {
	t.Helper()
	f := installResourcesFake(t)
	m := NewModel(twoRemoteCfg(), nil, nil, &mockSessionRepo{}, nil, nil, nil)
	m.state = viewStateAgentAPI
	_, cmd := m.handleAgentAPIUpdate(pressKey("R"))
	if m.state != viewStateResources || cmd == nil {
		t.Fatalf("R: state %v cmd %v", m.state, cmd)
	}
	resDrain(m, cmd)
	return m, f
}

func resPress(m *Model, keys ...string) {
	for _, k := range keys {
		_, cmd := m.handleResourcesUpdate(pressKey(k))
		resDrain(m, cmd)
	}
}

func resType(m *Model, s string) {
	for _, r := range s {
		_, cmd := m.handleResourcesUpdate(pressRune(r))
		resDrain(m, cmd)
	}
}

func TestResourcesPageOpensAndShowsLimits(t *testing.T) {
	m, f := resourcesPage(t)
	if _, ok := f.last("resources.settings"); !ok {
		t.Fatalf("no resources.settings call: %+v", f.calls)
	}
	if _, ok := f.last("resources.get"); !ok {
		t.Fatalf("no resources.get call: %+v", f.calls)
	}
	out := m.renderResourcesView()
	for _, want := range []string{"Resources on", "12G", "20G", "build-bot", "operator"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	resPress(m, "esc")
	if m.state != viewStateAgentAPI {
		t.Fatalf("esc: state %v", m.state)
	}
}

func TestResourcesPageSavesHighAndMaxTogether(t *testing.T) {
	m, f := resourcesPage(t)
	resPress(m, "e")
	for range 3 {
		resPress(m, "backspace")
	}
	resType(m, "16G")
	resPress(m, "enter", "s")
	p, ok := f.last("resources.settings_set")
	if !ok {
		t.Fatalf("no save: %+v", f.calls)
	}
	sess, _ := p["session"].(map[string]any)
	if sess["memory_high"] != "16G" || sess["memory_max"] == nil || sess["memory_max"] == "" {
		t.Fatalf("save params: %+v", p)
	}
	if p["force"] == true {
		t.Fatalf("first save forced: %+v", p)
	}
}

func TestResourcesPageNamesOverMaxAndForces(t *testing.T) {
	m, f := resourcesPage(t)
	f.setErr = &usecase.RPCError{Code: server.CodeInvalidParams, Message: "memory_max below held memory",
		Data: json.RawMessage(`{"over_max":[{"id":"s-1","name":"build-bot","held":5368709120}]}`)}
	resPress(m, "j", "e")
	for range 3 {
		resPress(m, "backspace")
	}
	resType(m, "4G")
	resPress(m, "enter", "s")
	if out := m.renderResourcesView(); !strings.Contains(out, "build-bot") || !strings.Contains(strings.ToLower(out), "force") {
		t.Fatalf("refusal not shown:\n%s", out)
	}
	resPress(m, "f")
	p, _ := f.last("resources.settings_set")
	if p["force"] != true {
		t.Fatalf("f did not force: %+v", p)
	}
}

func TestResourcesPageClearsASessionOverride(t *testing.T) {
	m, f := resourcesPage(t)
	resPress(m, "j", "j", "j", "j", "x")
	p, ok := f.last("session.limits")
	if !ok || p["session"] != "s-1" || p["clear"] != true {
		t.Fatalf("clear: %+v", f.calls)
	}
}
