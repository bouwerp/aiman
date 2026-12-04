package ui

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/bouwerp/aiman/internal/infra/config"
)

type artifactDefaultsCall struct {
	method string
	params map[string]any
}

// stubArtifactDefaultsRPC records calls and answers with ans (or err).
func stubArtifactDefaultsRPC(t *testing.T, ans string, err error) *[]artifactDefaultsCall {
	t.Helper()
	var calls []artifactDefaultsCall
	old := artifactDefaultsRPC
	artifactDefaultsRPC = func(_ context.Context, _ config.Remote, method string, params any) (json.RawMessage, error) {
		p, _ := params.(map[string]any)
		calls = append(calls, artifactDefaultsCall{method: method, params: p})
		if err != nil {
			return nil, err
		}
		return json.RawMessage(ans), nil
	}
	t.Cleanup(func() { artifactDefaultsRPC = old })
	return &calls
}

const artifactDefaultsAnswer = `{"type":"artifact_defaults","share":{"emails":["a@x.com","b@x.com"],"domains":["x.com"]},"design_pages":true,"note":"Access admits only setup's viewers."}`

// artifactDefaultsModel opens the page for one remote and applies the first answer.
func artifactDefaultsModel(t *testing.T) *Model {
	t.Helper()
	stubArtifactDefaultsRPC(t, artifactDefaultsAnswer, nil)
	m := &Model{cfg: &config.Config{Remotes: []config.Remote{{Name: "box", Host: "h"}}}}
	cmd := m.enterArtifactDefaults()
	if cmd == nil || m.state != viewStateArtifactDefaults {
		t.Fatalf("enter: state %v cmd %v", m.state, cmd)
	}
	m.routeArtifactDefaultsMsg(cmd())
	return m
}

func artifactDefaultsKey(t *testing.T, m *Model, k tea.KeyPressMsg) tea.Cmd {
	t.Helper()
	_, cmd := m.handleArtifactDefaultsUpdate(k)
	return cmd
}

func TestArtifactDefaultsRendersRows(t *testing.T) {
	m := artifactDefaultsModel(t)
	out := m.renderArtifactDefaultsView()
	for _, want := range []string{
		"Artifact sharing on box", "a@x.com", "b@x.com", "x.com",
		"Design pages and review briefs: ", "shared",
		"Access admits only setup's viewers.", artifactDefaultsApplyNote,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("render lacks %q:\n%s", want, out)
		}
	}
	if n := len(m.artifactDefaults.rows()); n != 4 {
		t.Fatalf("rows = %d, want 4", n)
	}
}

func TestArtifactDefaultsAddEmailAndDomain(t *testing.T) {
	cases := []struct {
		typed string
		kind  string
		want  []string
	}{
		{"C@X.com", "emails", []string{"a@x.com", "b@x.com", "c@x.com"}},
		{"Example.ORG", "domains", []string{"x.com", "example.org"}},
	}
	for _, c := range cases {
		m := artifactDefaultsModel(t)
		calls := stubArtifactDefaultsRPC(t, artifactDefaultsAnswer, nil)
		artifactDefaultsKey(t, m, pressRune('a'))
		if !m.artifactDefaults.adding {
			t.Fatal("a did not open the input")
		}
		for _, r := range c.typed {
			artifactDefaultsKey(t, m, pressRune(r))
		}
		cmd := artifactDefaultsKey(t, m, pressKey("enter"))
		if cmd == nil {
			t.Fatalf("%s: enter sent nothing", c.typed)
		}
		cmd()
		if len(*calls) != 1 || (*calls)[0].method != "artifact.defaults_set" {
			t.Fatalf("%s: calls %+v", c.typed, *calls)
		}
		p := (*calls)[0].params
		if len(p) != 1 || !reflect.DeepEqual(p[c.kind], c.want) {
			t.Fatalf("%s: params %+v, want %s=%v", c.typed, p, c.kind, c.want)
		}
	}
}

func TestArtifactDefaultsDeleteSelected(t *testing.T) {
	m := artifactDefaultsModel(t)
	calls := stubArtifactDefaultsRPC(t, artifactDefaultsAnswer, nil)
	artifactDefaultsKey(t, m, pressKey("down")) // b@x.com
	cmd := artifactDefaultsKey(t, m, pressRune('d'))
	if cmd == nil {
		t.Fatal("d sent nothing")
	}
	cmd()
	p := (*calls)[0].params
	if len(p) != 1 || !reflect.DeepEqual(p["emails"], []string{"a@x.com"}) {
		t.Fatalf("params %+v", p)
	}

	// The last domain goes as an empty list, which clears the kind.
	m = artifactDefaultsModel(t)
	calls = stubArtifactDefaultsRPC(t, artifactDefaultsAnswer, nil)
	m.artifactDefaults.cursor = 2
	artifactDefaultsKey(t, m, pressRune('d'))()
	p = (*calls)[0].params
	if got, ok := p["domains"].([]string); !ok || got == nil || len(got) != 0 || len(p) != 1 {
		t.Fatalf("params %+v", p)
	}
}

func TestArtifactDefaultsToggleDesignPages(t *testing.T) {
	m := artifactDefaultsModel(t)
	calls := stubArtifactDefaultsRPC(t, artifactDefaultsAnswer, nil)
	// d on the design pages row does nothing.
	m.artifactDefaults.cursor = 3
	if cmd := artifactDefaultsKey(t, m, pressRune('d')); cmd != nil {
		t.Fatal("d on the design pages row sent a call")
	}
	cmd := artifactDefaultsKey(t, m, pressKey("space"))
	if cmd == nil {
		t.Fatal("space sent nothing")
	}
	// One call in flight at a time.
	if again := artifactDefaultsKey(t, m, pressKey("enter")); again != nil {
		t.Fatal("a second call went while one was in flight")
	}
	m.routeArtifactDefaultsMsg(cmd())
	p := (*calls)[0].params
	if len(p) != 1 || p["design_pages"] != false {
		t.Fatalf("params %+v", p)
	}
	if m.artifactDefaults.busy || m.artifactDefaults.notice != "Saved." {
		t.Fatalf("after answer: %+v", m.artifactDefaults)
	}
}

func TestArtifactDefaultsEscReturnsToMenu(t *testing.T) {
	m := artifactDefaultsModel(t)
	artifactDefaultsKey(t, m, pressKey("esc"))
	if m.state != viewStateMenu {
		t.Fatalf("state %v, want menu", m.state)
	}

	// With two remotes the page starts on the remote list and esc goes back to it.
	stubArtifactDefaultsRPC(t, artifactDefaultsAnswer, nil)
	m = &Model{cfg: &config.Config{Remotes: []config.Remote{{Name: "a", Host: "h1"}, {Name: "b", Host: "h2"}}}}
	if cmd := m.enterArtifactDefaults(); cmd != nil || !m.artifactDefaults.picking {
		t.Fatalf("two remotes: picking %v", m.artifactDefaults.picking)
	}
	artifactDefaultsKey(t, m, pressKey("down"))
	cmd := artifactDefaultsKey(t, m, pressKey("enter"))
	if cmd == nil || m.artifactDefaults.remote.Host != "h2" {
		t.Fatalf("pick: remote %+v", m.artifactDefaults.remote)
	}
	m.routeArtifactDefaultsMsg(cmd())
	artifactDefaultsKey(t, m, pressKey("esc"))
	if !m.artifactDefaults.picking || m.state != viewStateArtifactDefaults {
		t.Fatalf("esc from page: picking %v state %v", m.artifactDefaults.picking, m.state)
	}
	artifactDefaultsKey(t, m, pressKey("esc"))
	if m.state != viewStateMenu {
		t.Fatalf("esc from list: state %v", m.state)
	}
}

func TestArtifactDefaultsOldServe(t *testing.T) {
	stubArtifactDefaultsRPC(t, "", errors.New("unknown method artifact.defaults"))
	m := &Model{cfg: &config.Config{Remotes: []config.Remote{{Name: "box", Host: "h"}}}}
	m.routeArtifactDefaultsMsg(m.enterArtifactDefaults()())
	v := m.artifactDefaults
	if !v.old || !strings.Contains(v.err, "serve on box is too old") {
		t.Fatalf("old serve: %+v", v)
	}
	if !strings.Contains(m.renderArtifactDefaultsView(), "serve on box is too old") {
		t.Fatal("render lacks the too-old line")
	}
}
