// Acceptance tests for M6. Do not edit.
package ui

// TUI Memory page, docs/specs/shared-memory.md section 9.
//
// Contract assumed:
//
//	// memoryRPC calls one method on a remote's agent API. Tests replace it.
//	var memoryRPC func(ctx context.Context, r config.Remote, method string, params any) (json.RawMessage, error)
//
//	viewStateMemory                                  the page's view state
//	menuItem{title: "Memory", action: viewStateMemory} an Admin Menu entry,
//	                                                 opened by enter in handleMenuUpdate
//	(*Model).handleMemoryPageUpdate(tea.Msg) (tea.Model, tea.Cmd)
//	(*Model).renderMemoryPageView() string
//
// Helpers reused from other tests: oneRemoteCfg (agent_api_test.go),
// twoRemoteCfg, mockSessionRepo, pressKey, pressRune.
//
// Opening: with one remote the page opens on it and calls memory.status;
// with several it starts on a remote list (j/k or up/down, enter picks) and
// the title reads "Memory on <remote name>". esc on the page goes back to the
// remote list when there are several remotes, else to the Admin Menu
// (viewStateMenu); esc on the remote list goes to the Admin Menu.
//
// Status (memory.status) renders: the engine version and health, the llm
// value as sent ("ok", "missing_key", "none"), each queue count as
// "<label> <n>" (queued, held, sent, failed), today's spend as
// "<tokens>/<cap>" in plain integers, every bank id with its documents and
// facts, and "recall failures 24h <n>". r rereads memory.status.
//
// Search: "/" focuses the search line; typed runes go into it; tab cycles the
// repo picker; enter sends memory.recall {query, repo} and leaves the line.
// The picker lists the repo banks of memory.status in order as owner/name
// (repo:acme__app is acme/app), then "host", which sends no repo (or an empty
// one). It starts on the first repo bank. The params never carry a session or
// caller key: the laptop calls as the operator. Results render each item's
// text and bank; j/k move between results.
//
// Forget: d on a result asks for a confirm and sends nothing; y then sends
// memory.forget {bank, id} of that result; n or esc cancels with no call.
//
// Every RPC result is a message the page's commands return, routed through
// routeRemoteServiceMsg in any view state (a model with no page open
// included) without changing m.state. An RPC error (usecase.RPCError or any
// error) is rendered on the page: its message, and its code when it has one.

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

const memoryStatusAnswer = `{"type":"memory_status","enabled":true,
 "engine":{"healthy":true,"version":"1.3.2","image_digest":"sha256:abc","digest_ok":true},
 "llm":"missing_key",
 "queue":{"queued":3,"held":1,"sent":7,"failed":2},
 "today":{"tokens":12000,"cap":50000},
 "banks":[{"id":"repo:acme__app","documents":11,"facts":42},{"id":"repo:acme__web","documents":5,"facts":9},{"id":"host","documents":2,"facts":6}],
 "recall_failed_24h":4}`

const memoryRecallAnswer = `{"type":"memory_recall","banks":["repo:acme__app"],
 "items":[
  {"id":"mem-1","bank":"repo:acme__app","type":"world","text":"Tests run with make ci","score":0.9,"at":"2026-12-01T10:00:00Z"},
  {"id":"mem-2","bank":"repo:acme__app","type":"observation","text":"Migrations live in db/migrations","score":0.7}
 ],
 "text":"[aiman] memory:\n- Tests run with make ci\n- Migrations live in db/migrations","truncated":false}`

type memCall struct {
	host   string
	method string
	params map[string]any
}

type memFake struct {
	calls []memCall
	errs  map[string]error // method -> error to answer once
}

func installMemoryFake(t *testing.T) *memFake {
	t.Helper()
	f := &memFake{errs: map[string]error{}}
	prev := memoryRPC
	memoryRPC = func(_ context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
		raw, _ := json.Marshal(params)
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		f.calls = append(f.calls, memCall{host: r.Host, method: method, params: p})
		if err, ok := f.errs[method]; ok {
			delete(f.errs, method)
			return nil, err
		}
		switch method {
		case "memory.status":
			return json.RawMessage(memoryStatusAnswer), nil
		case "memory.recall":
			return json.RawMessage(memoryRecallAnswer), nil
		case "memory.forget":
			return json.RawMessage(`{"type":"memory_forgotten","bank":"repo:acme__app","id":"mem-2"}`), nil
		}
		return nil, &usecase.RPCError{Code: server.CodeInvalidParams, Message: "unknown method " + method}
	}
	t.Cleanup(func() { memoryRPC = prev })
	return f
}

func (f *memFake) count(method string) int {
	n := 0
	for _, c := range f.calls {
		if c.method == method {
			n++
		}
	}
	return n
}

func (f *memFake) last(method string) (memCall, bool) {
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].method == method {
			return f.calls[i], true
		}
	}
	return memCall{}, false
}

// memDrain runs a command and routes every message it yields, batches
// included, through routeRemoteServiceMsg.
func memDrain(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			memDrain(m, c)
		}
		return
	}
	if msg == nil {
		return
	}
	if _, next := m.routeRemoteServiceMsg(msg); next != nil {
		memDrain(m, next)
	}
}

// openMemoryFromMenu selects the Admin Menu's "Memory" entry and presses
// enter, returning the command it gave.
func openMemoryFromMenu(t *testing.T, m *Model) tea.Cmd {
	t.Helper()
	m.SetSize(120, 40)
	m.state = viewStateMenu
	found := false
	for i, item := range m.menu.Items() {
		if mi, ok := item.(menuItem); ok && mi.title == "Memory" {
			if mi.action != viewStateMemory {
				t.Fatalf("Memory menu entry action %v, want viewStateMemory", mi.action)
			}
			m.menu.Select(i)
			found = true
			break
		}
	}
	if !found {
		t.Fatal(`Admin Menu has no "Memory" entry`)
	}
	_, cmd := m.handleMenuUpdate(pressKey("enter"))
	if m.state != viewStateMemory {
		t.Fatalf("enter on Memory: state %v", m.state)
	}
	return cmd
}

func memoryPage(t *testing.T) (*Model, *memFake) {
	t.Helper()
	f := installMemoryFake(t)
	m := NewModel(oneRemoteCfg(), nil, nil, &mockSessionRepo{}, nil, nil, nil)
	memDrain(m, openMemoryFromMenu(t, m))
	return m, f
}

func memPress(m *Model, keys ...string) {
	for _, k := range keys {
		_, cmd := m.handleMemoryPageUpdate(pressKey(k))
		memDrain(m, cmd)
	}
}

func memType(m *Model, s string) {
	for _, r := range s {
		_, cmd := m.handleMemoryPageUpdate(pressRune(r))
		memDrain(m, cmd)
	}
}

func memSearch(m *Model, query string, tabs int) {
	memPress(m, "/")
	memType(m, query)
	for range tabs {
		memPress(m, "tab")
	}
	memPress(m, "enter")
}

func TestMemoryPageOpensFromAdminMenuAndShowsStatus(t *testing.T) {
	m, f := memoryPage(t)
	if f.count("memory.status") == 0 {
		t.Fatalf("no memory.status call: %+v", f.calls)
	}
	out := m.renderMemoryPageView()
	for _, want := range []string{
		"Memory on dev-box",
		"1.3.2",
		"missing_key",
		"queued 3", "held 1", "sent 7", "failed 2",
		"12000/50000",
		"repo:acme__app", "42",
		"repo:acme__web",
		"recall failures 24h 4",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
}

func TestMemoryPagePicksARemoteWhenThereAreSeveral(t *testing.T) {
	f := installMemoryFake(t)
	m := NewModel(twoRemoteCfg(), nil, nil, &mockSessionRepo{}, nil, nil, nil)
	memDrain(m, openMemoryFromMenu(t, m))
	if f.count("memory.status") != 0 {
		t.Fatalf("status read before a remote was picked: %+v", f.calls)
	}
	memPress(m, "down", "enter")
	c, ok := f.last("memory.status")
	if !ok || c.host != "10.0.1.9" {
		t.Fatalf("status not read on the picked remote: %+v", f.calls)
	}
	if out := m.renderMemoryPageView(); !strings.Contains(out, "Memory on build-2") {
		t.Fatalf("title missing:\n%s", out)
	}
	memPress(m, "esc")
	if m.state != viewStateMemory {
		t.Fatalf("esc from the page with two remotes left the page: %v", m.state)
	}
	memPress(m, "esc")
	if m.state != viewStateMenu {
		t.Fatalf("esc from the remote list: state %v, want menu", m.state)
	}
}

func TestMemoryPageSearchSendsRecallWithPickedRepo(t *testing.T) {
	m, f := memoryPage(t)

	memSearch(m, "how are tests run", 0)
	c, ok := f.last("memory.recall")
	if !ok {
		t.Fatalf("no memory.recall: %+v", f.calls)
	}
	if c.params["query"] != "how are tests run" || c.params["repo"] != "acme/app" {
		t.Fatalf("recall params %+v, want query and repo acme/app", c.params)
	}
	for _, k := range []string{"session", "caller", "id"} {
		if _, has := c.params[k]; has {
			t.Fatalf("recall carries %q: %+v", k, c.params)
		}
	}
	out := m.renderMemoryPageView()
	for _, want := range []string{"Tests run with make ci", "Migrations live in db/migrations", "repo:acme__app"} {
		if !strings.Contains(out, want) {
			t.Errorf("result %q not rendered:\n%s", want, out)
		}
	}

	memSearch(m, "deploy", 1)
	c, _ = f.last("memory.recall")
	if c.params["query"] != "deploy" || c.params["repo"] != "acme/web" {
		t.Fatalf("tab did not pick acme/web: %+v", c.params)
	}

	// Third entry is host: no repo.
	memSearch(m, "conventions", 2)
	c, _ = f.last("memory.recall")
	if r, has := c.params["repo"]; has && r != "" {
		t.Fatalf("host pick sent repo %v", r)
	}
	if n := f.count("memory.recall"); n != 3 {
		t.Fatalf("recall calls = %d, want 3", n)
	}
}

func TestMemoryPageForgetAsksConfirmFirst(t *testing.T) {
	m, f := memoryPage(t)
	memSearch(m, "tests", 0)

	memPress(m, "j", "d")
	if f.count("memory.forget") != 0 {
		t.Fatalf("d sent memory.forget before a confirm: %+v", f.calls)
	}
	if out := strings.ToLower(m.renderMemoryPageView()); !strings.Contains(out, "forget") {
		t.Fatalf("no confirm shown:\n%s", out)
	}
	memPress(m, "n")
	if f.count("memory.forget") != 0 {
		t.Fatalf("n sent memory.forget: %+v", f.calls)
	}

	memPress(m, "d", "y")
	c, ok := f.last("memory.forget")
	if !ok || f.count("memory.forget") != 1 {
		t.Fatalf("y did not send one memory.forget: %+v", f.calls)
	}
	if c.params["id"] != "mem-2" || c.params["bank"] != "repo:acme__app" {
		t.Fatalf("forget params %+v, want id mem-2 bank repo:acme__app", c.params)
	}
}

func TestMemoryPageEscGoesBackToMenu(t *testing.T) {
	m, _ := memoryPage(t)
	memPress(m, "esc")
	if m.state != viewStateMenu {
		t.Fatalf("esc: state %v, want menu", m.state)
	}
}

func TestMemoryPageResultsRouteWhenPageNotShown(t *testing.T) {
	f := installMemoryFake(t)
	m := NewModel(oneRemoteCfg(), nil, nil, &mockSessionRepo{}, nil, nil, nil)
	cmd := openMemoryFromMenu(t, m)
	if cmd == nil {
		t.Fatal("opening the page gave no command")
	}
	// The user left before the answer came.
	m.state = viewStateMain
	msg := cmd()
	var msgs []tea.Msg
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			if c != nil {
				msgs = append(msgs, c())
			}
		}
	} else {
		msgs = append(msgs, msg)
	}
	for _, mm := range msgs {
		m.routeRemoteServiceMsg(mm)
	}
	if m.state != viewStateMain {
		t.Fatalf("routing changed the state to %v", m.state)
	}
	if f.count("memory.status") == 0 {
		t.Fatalf("no memory.status call: %+v", f.calls)
	}
	m.state = viewStateMemory
	if out := m.renderMemoryPageView(); !strings.Contains(out, "1.3.2") {
		t.Fatalf("answer routed off-page was lost:\n%s", out)
	}

	// A model that never opened the page takes the same messages.
	other := NewModel(oneRemoteCfg(), nil, nil, &mockSessionRepo{}, nil, nil, nil)
	other.state = viewStateMain
	for _, mm := range msgs {
		other.routeRemoteServiceMsg(mm)
	}
	if other.state != viewStateMain {
		t.Fatalf("routing on a fresh model changed the state to %v", other.state)
	}
}

func TestMemoryPageShowsRPCErrors(t *testing.T) {
	f := installMemoryFake(t)
	f.errs["memory.status"] = &usecase.RPCError{Code: server.CodeUnavailable, Message: "memory engine is not healthy",
		Data: json.RawMessage(`{"reason":"down"}`)}
	m := NewModel(oneRemoteCfg(), nil, nil, &mockSessionRepo{}, nil, nil, nil)
	memDrain(m, openMemoryFromMenu(t, m))
	if out := m.renderMemoryPageView(); !strings.Contains(out, "memory engine is not healthy") {
		t.Fatalf("status error not shown:\n%s", out)
	}

	f.errs["memory.recall"] = &usecase.RPCError{Code: server.CodeUnavailable, Message: "recall refused: engine down"}
	memPress(m, "r") // reread status, so the page has banks
	memSearch(m, "anything", 0)
	if f.count("memory.recall") == 0 {
		t.Fatalf("no memory.recall: %+v", f.calls)
	}
	if out := m.renderMemoryPageView(); !strings.Contains(out, "recall refused: engine down") {
		t.Fatalf("recall error not shown:\n%s", out)
	}

	memPress(m, "esc")
	memDrain(m, openMemoryFromMenu(t, m))
	memSearch(m, "tests", 0)
	f.errs["memory.forget"] = &usecase.RPCError{Code: server.CodeNotFound, Message: "no memory mem-1"}
	memPress(m, "d", "y")
	if out := m.renderMemoryPageView(); !strings.Contains(out, "no memory mem-1") {
		t.Fatalf("forget error not shown:\n%s", out)
	}
}
