package ui

// The Notes page (Admin Menu → Notes) over context.stats, context.find and
// context.forget; docs/specs/memory-notes.md section 20.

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

const notesStatsAnswer = `{"type":"context_stats","enabled":true,
 "stats":{"notes":17,"bytes":4096},
 "banks":{"repo:acme__web":{"hot":1,"warm":0,"cold":2,"archive":0},"repo:acme__app":{"hot":2,"warm":3,"cold":4,"archive":1},"host":{"hot":0,"warm":1,"cold":0,"archive":0}},
 "stale":2,"tainted":1}`

const notesFindAnswer = `{"type":"context_find","hits":[
 {"id":"abcdef0123456789","type":"procedure","title":"Tests run with make ci","abstract":"","age":"2d","tier":"hot","status":"active"},
 {"id":"fedcba9876543210","type":"fact","title":"Migrations live in db/migrations","abstract":"","age":"5d","tier":"warm","status":"active"}]}`

type notesCall struct {
	host   string
	method string
	params map[string]any
}

type notesFake struct {
	calls []notesCall
	errs  map[string]error
}

func installNotesFake(t *testing.T) *notesFake {
	t.Helper()
	f := &notesFake{errs: map[string]error{}}
	prev := memoryRPC
	memoryRPC = func(_ context.Context, r config.Remote, method string, params any) (json.RawMessage, error) {
		raw, _ := json.Marshal(params)
		var p map[string]any
		_ = json.Unmarshal(raw, &p)
		f.calls = append(f.calls, notesCall{host: r.Host, method: method, params: p})
		if err, ok := f.errs[method]; ok {
			delete(f.errs, method)
			return nil, err
		}
		switch method {
		case "context.stats":
			return json.RawMessage(notesStatsAnswer), nil
		case "context.find":
			return json.RawMessage(notesFindAnswer), nil
		case "context.forget":
			return json.RawMessage(`{"type":"context_forgotten","ids":["fedcba9876543210"]}`), nil
		}
		return nil, &usecase.RPCError{Code: server.CodeInvalidParams, Message: "unknown method " + method}
	}
	t.Cleanup(func() { memoryRPC = prev })
	return f
}

func (f *notesFake) count(method string) int {
	n := 0
	for _, c := range f.calls {
		if c.method == method {
			n++
		}
	}
	return n
}

func (f *notesFake) last(method string) (notesCall, bool) {
	for i := len(f.calls) - 1; i >= 0; i-- {
		if f.calls[i].method == method {
			return f.calls[i], true
		}
	}
	return notesCall{}, false
}

func notesDrain(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			notesDrain(m, c)
		}
		return
	}
	if msg == nil {
		return
	}
	if _, next := m.routeRemoteServiceMsg(msg); next != nil {
		notesDrain(m, next)
	}
}

func openNotesFromMenu(t *testing.T, m *Model) tea.Cmd {
	t.Helper()
	m.SetSize(120, 40)
	m.state = viewStateMenu
	found := false
	for i, item := range m.menu.Items() {
		if mi, ok := item.(menuItem); ok && mi.title == "Notes" {
			m.menu.Select(i)
			found = true
			break
		}
	}
	if !found {
		t.Fatal(`Admin Menu has no "Notes" entry`)
	}
	_, cmd := m.handleMenuUpdate(pressKey("enter"))
	if m.state != viewStateMemory {
		t.Fatalf("enter on Notes: state %v", m.state)
	}
	return cmd
}

func notesPage(t *testing.T) (*Model, *notesFake) {
	t.Helper()
	f := installNotesFake(t)
	m := NewModel(oneRemoteCfg(), nil, nil, &mockSessionRepo{}, nil, nil, nil)
	notesDrain(m, openNotesFromMenu(t, m))
	return m, f
}

func notesPress(m *Model, keys ...string) {
	for _, k := range keys {
		_, cmd := m.handleMemoryPageUpdate(pressKey(k))
		notesDrain(m, cmd)
	}
}

func notesSearch(m *Model, query string, tabs int) {
	notesPress(m, "/")
	for _, r := range query {
		_, cmd := m.handleMemoryPageUpdate(pressRune(r))
		notesDrain(m, cmd)
	}
	for range tabs {
		notesPress(m, "tab")
	}
	notesPress(m, "enter")
}

func TestNotesPageShowsStats(t *testing.T) {
	m, f := notesPage(t)
	if f.count("context.stats") != 1 {
		t.Fatalf("calls %+v, want one context.stats", f.calls)
	}
	out := m.renderMemoryPageView()
	for _, want := range []string{
		"Notes on dev-box", "notes 17", "injection on", "stale 2", "tainted 1",
		"repo:acme__app  hot 2  warm 3  cold 4  archive 1", "host  hot 0  warm 1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Index(out, "repo:acme__app") > strings.Index(out, "repo:acme__web") {
		t.Errorf("banks not in name order:\n%s", out)
	}
}

func TestNotesPageSearchSendsFind(t *testing.T) {
	m, f := notesPage(t)
	notesSearch(m, "how are tests run", 0)
	c, ok := f.last("context.find")
	if !ok || c.params["text"] != "how are tests run" || c.params["repo"] != "acme/app" {
		t.Fatalf("find %+v, want text and repo acme/app", c.params)
	}
	out := m.renderMemoryPageView()
	for _, want := range []string{"[abcdef01] procedure · Tests run with make ci", "Migrations live in db/migrations"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	notesSearch(m, "deploy", 1)
	if c, _ = f.last("context.find"); c.params["repo"] != "acme/web" {
		t.Fatalf("tab did not pick acme/web: %+v", c.params)
	}
	notesSearch(m, "conventions", 2)
	if c, _ = f.last("context.find"); c.params["repo"] != nil {
		t.Fatalf("the all pick sent repo %v", c.params["repo"])
	}
}

func TestNotesPageForgetAsksFirst(t *testing.T) {
	m, f := notesPage(t)
	notesSearch(m, "tests", 0)
	notesPress(m, "j", "d")
	if f.count("context.forget") != 0 {
		t.Fatal("d forgot before a confirm")
	}
	notesPress(m, "n", "d", "y")
	c, ok := f.last("context.forget")
	if !ok || f.count("context.forget") != 1 || c.params["id"] != "fedcba9876543210" {
		t.Fatalf("forget calls %+v", f.calls)
	}
	if out := m.renderMemoryPageView(); strings.Contains(out, "Migrations live") || !strings.Contains(out, "forgot fedcba98") {
		t.Fatalf("forgotten note still shown:\n%s", out)
	}
}

func TestNotesPageShowsErrors(t *testing.T) {
	f := installNotesFake(t)
	f.errs["context.stats"] = &usecase.RPCError{Code: server.CodeInvalidParams, Message: "context store unavailable"}
	m := NewModel(oneRemoteCfg(), nil, nil, &mockSessionRepo{}, nil, nil, nil)
	notesDrain(m, openNotesFromMenu(t, m))
	if out := m.renderMemoryPageView(); !strings.Contains(out, "context store unavailable (invalid_params)") {
		t.Fatalf("error not shown:\n%s", out)
	}
	notesPress(m, "esc")
	if m.state != viewStateMenu {
		t.Fatalf("esc: state %v", m.state)
	}
}
