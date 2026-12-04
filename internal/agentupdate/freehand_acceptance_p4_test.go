// Acceptance tests for the FreeHand design (piece P4). Do not edit.

package agentupdate

import (
	"context"
	"reflect"
	"testing"
)

const freehandPyPIURL = "https://pypi.org/pypi/freehand-ai/json"

func TestFreehandCatalogEntry(t *testing.T) {
	e, ok := Lookup("freehand")
	if !ok {
		t.Fatal("freehand missing from the catalog")
	}
	if e.Package != "freehand-ai" {
		t.Errorf("Package = %q, want freehand-ai", e.Package)
	}
	if e.Latest.Kind != LatestHTTPJSON || e.Latest.URL != freehandPyPIURL {
		t.Errorf("Latest = %+v", e.Latest)
	}
	if !reflect.DeepEqual(e.Latest.Fields, []string{"info.version"}) {
		t.Errorf("Latest.Fields = %v, want [info.version]", e.Latest.Fields)
	}
	if got := e.Update.String(); got != "freehand update" {
		t.Errorf("Update = %q, want freehand update", got)
	}
	if len(e.GuardEnv) != 0 {
		t.Errorf("GuardEnv = %v, want empty", e.GuardEnv)
	}
}

func freehandInstalled() *fakeExec {
	return &fakeExec{answers: map[string]string{
		"command -v freehand": "/home/u/.local/bin/freehand\n",
		"freehand --version":  "freehand 0.4.1\n",
	}}
}

func TestFreehandLatestReadsDottedField(t *testing.T) {
	h := &fakeHTTP{bodies: map[string]string{freehandPyPIURL: `{"info":{"version":"0.4.2"},"version":"x"}`}}
	p := &Prober{Exec: freehandInstalled(), HTTP: h}
	e, ok := Lookup("freehand")
	if !ok {
		t.Fatal("freehand missing from the catalog")
	}
	s, installed := p.Probe(context.Background(), e)
	if !installed {
		t.Fatal("freehand not installed")
	}
	if s.Latest != "0.4.2" || s.Installed != "0.4.1" {
		t.Fatalf("installed %q latest %q err %q", s.Installed, s.Latest, s.Error)
	}
	if len(h.urls) != 1 || h.urls[0] != freehandPyPIURL {
		t.Fatalf("fetched %v", h.urls)
	}
}

func TestFreehandLatestTopLevelFieldUnchanged(t *testing.T) {
	const u = "https://example.invalid/latest"
	h := &fakeHTTP{bodies: map[string]string{u: `{"tag_name":"v1.2.3","info":{"version":"9.9.9"}}`}}
	p := &Prober{Exec: freehandInstalled(), HTTP: h}
	e := Entry{Agent: "freehand", Latest: LatestSource{Kind: LatestHTTPJSON, URL: u, Fields: []string{"tag_name"}}}
	s, installed := p.Probe(context.Background(), e)
	if !installed {
		t.Fatal("freehand not installed")
	}
	if s.Latest != "1.2.3" {
		t.Fatalf("latest %q err %q", s.Latest, s.Error)
	}
}
