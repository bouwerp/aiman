//go:build lmux_q1

package localmodels

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/config"
)

// Acceptance tests for docs/specs/local-models-ux.md §2 (piece Q1). Do not edit.

type fakeNet struct {
	mu   sync.Mutex
	up   map[string][]config.LocalModelEntry // base URL -> models
	kind map[string]string
}

func (f *fakeNet) probe(_ context.Context, base, _ string) (string, []config.LocalModelEntry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	m, ok := f.up[base]
	if !ok {
		return "", nil, errors.New("connection refused")
	}
	return f.kind[base], m, nil
}

type applyLog struct {
	mu    sync.Mutex
	calls [][]config.LocalModel
	fail  error
}

func (a *applyLog) apply(_ context.Context, blocks []config.LocalModel) (Result, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, append([]config.LocalModel(nil), blocks...))
	if a.fail != nil {
		return Result{}, a.fail
	}
	var r Result
	for _, b := range blocks {
		r.Pi = append(r.Pi, b.ProviderKey())
	}
	return r, nil
}

func (a *applyLog) last() []config.LocalModel {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.calls) == 0 {
		return nil
	}
	return a.calls[len(a.calls)-1]
}

const p4 = "http://127.0.0.1:8080/v1"

func newTestReconciler(t *testing.T) (*Reconciler, *fakeNet, *applyLog, *[]config.HostEndpoint, string) {
	t.Helper()
	home := t.TempDir()
	net := &fakeNet{
		up:   map[string][]config.LocalModelEntry{p4: {{ID: "Qwen3.6", Context: 114688}}},
		kind: map[string]string{p4: "llamacpp"},
	}
	ap := &applyLog{}
	var found []config.HostEndpoint
	r := NewReconciler(ReconcilerOptions{
		Home: home, Probe: net.probe, Apply: ap.apply,
		Ports:   []int{8080, 11434},
		OnFound: func(e config.HostEndpoint) { found = append(found, e) },
	})
	return r, net, ap, &found, home
}

func endpoint(t *testing.T, s State, id string) EndpointState {
	t.Helper()
	for _, e := range s.Endpoints {
		if e.ID == id {
			return e
		}
	}
	t.Fatalf("no endpoint %q in %+v", id, s.Endpoints)
	return EndpointState{}
}

func TestLMUXDetectAddsCandidateDisabled(t *testing.T) {
	r, _, ap, found, home := newTestReconciler(t)
	s, err := r.Detect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Endpoints) != 1 {
		t.Fatalf("endpoints = %+v", s.Endpoints)
	}
	e := endpoint(t, s, "llamacpp")
	if e.BaseURL != p4 || e.Kind != "llamacpp" || e.Source != "detected" || e.Enabled || !e.Lean || !e.Reachable || e.Provider != "aiman-llamacpp" {
		t.Fatalf("candidate = %+v", e)
	}
	if len(*found) != 1 {
		t.Fatalf("OnFound calls = %d", len(*found))
	}
	for _, b := range ap.last() {
		if b.BaseURL == p4 {
			t.Fatal("a candidate must not reach the agents")
		}
	}
	h, _ := config.LoadHostLocalModels(home)
	if len(h.Endpoints) != 1 || h.Endpoints[0].Enabled {
		t.Fatalf("file = %+v", h)
	}
	// A second detect finds nothing new.
	if _, err := r.Detect(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(*found) != 1 {
		t.Fatal("OnFound must run once per candidate")
	}
}

func TestLMUXEnableApplies(t *testing.T) {
	r, _, ap, _, _ := newTestReconciler(t)
	if _, err := r.Detect(context.Background()); err != nil {
		t.Fatal(err)
	}
	on := true
	e, err := r.Set(context.Background(), SetRequest{ID: "llamacpp", Enabled: &on})
	if err != nil {
		t.Fatal(err)
	}
	if !e.Enabled || !e.Applied.OK {
		t.Fatalf("enabled = %+v", e)
	}
	last := ap.last()
	if len(last) != 1 || last[0].ProviderKey() != "aiman-llamacpp" || last[0].BaseURL != p4 || len(last[0].Models) != 1 {
		t.Fatalf("applied = %+v", last)
	}
}

func TestLMUXProbeNeverChangesSettingsOrDeletes(t *testing.T) {
	r, net, _, _, _ := newTestReconciler(t)
	r.Detect(context.Background())
	on, off := true, false
	name := "My P4s"
	r.Set(context.Background(), SetRequest{ID: "llamacpp", Enabled: &on, Lean: &off, Name: &name})
	net.mu.Lock()
	delete(net.up, p4)
	net.mu.Unlock()
	s, _ := r.Detect(context.Background())
	e := endpoint(t, s, "llamacpp")
	if !e.Enabled || e.Lean || e.Name != name || e.Reachable {
		t.Fatalf("after outage = %+v", e)
	}
	if len(e.Observed) != 1 {
		t.Fatalf("observed must be kept during an outage: %+v", e.Observed)
	}
	net.mu.Lock()
	net.up[p4] = nil // answers with no models
	net.mu.Unlock()
	s, _ = r.Detect(context.Background())
	if e := endpoint(t, s, "llamacpp"); len(e.Observed) != 1 || !e.Reachable {
		t.Fatalf("an empty list must keep observed: %+v", e)
	}
}

func TestLMUXRemoveSuppressesDetected(t *testing.T) {
	r, _, _, found, home := newTestReconciler(t)
	r.Detect(context.Background())
	if err := r.Remove(context.Background(), "llamacpp"); err != nil {
		t.Fatal(err)
	}
	s, _ := r.Detect(context.Background())
	if len(s.Endpoints) != 0 || len(*found) != 1 {
		t.Fatalf("a removed detected URL must stay gone: %+v", s.Endpoints)
	}
	h, _ := config.LoadHostLocalModels(home)
	if len(h.Suppressed) != 1 || h.Suppressed[0] != p4 {
		t.Fatalf("suppressed = %v", h.Suppressed)
	}
	// An explicit add clears the suppression.
	e, err := r.Add(context.Background(), AddRequest{BaseURL: p4 + "/"})
	if err != nil {
		t.Fatal(err)
	}
	if !e.Enabled || e.Source != "manual" || e.BaseURL != p4 {
		t.Fatalf("add = %+v", e)
	}
	h, _ = config.LoadHostLocalModels(home)
	if len(h.Suppressed) != 0 {
		t.Fatalf("suppressed after add = %v", h.Suppressed)
	}
	if err := r.Remove(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id: %v", err)
	}
}

func TestLMUXAddRules(t *testing.T) {
	r, net, _, _, _ := newTestReconciler(t)
	ctx := context.Background()
	if _, err := r.Add(ctx, AddRequest{BaseURL: "http://u:p@gpu/v1"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("userinfo: %v", err)
	}
	if _, err := r.Add(ctx, AddRequest{BaseURL: "http://gpu.lan:9000/v1", KeyRef: "bad-ref"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad key ref: %v", err)
	}
	if _, err := r.Add(ctx, AddRequest{BaseURL: "http://gpu.lan:9000/v1", KeyRef: "GPU_KEY"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a credentialed non-loopback URL must be https: %v", err)
	}
	if _, err := r.Add(ctx, AddRequest{BaseURL: "https://gpu.lan:9000/v1"}); !errors.Is(err, ErrUnreachable) {
		t.Errorf("unreachable: %v", err)
	}
	net.mu.Lock()
	net.up["https://gpu.lan:9000/v1"] = []config.LocalModelEntry{{ID: "m"}}
	net.kind["https://gpu.lan:9000/v1"] = "vllm"
	net.mu.Unlock()
	e, err := r.Add(ctx, AddRequest{BaseURL: "https://gpu.lan:9000/v1", KeyRef: "GPU_KEY", Name: "LAN box"})
	if err != nil {
		t.Fatal(err)
	}
	if e.Name != "LAN box" || e.KeyRef != "GPU_KEY" || !e.Enabled || e.ID == "" || strings.ContainsAny(e.ID, " .:/") {
		t.Fatalf("add = %+v", e)
	}
	if _, err := r.Add(ctx, AddRequest{BaseURL: "https://gpu.lan:9000/v1/"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a duplicate URL must be refused: %v", err)
	}
}

func TestLMUXRenameKeepsProviderKey(t *testing.T) {
	r, _, ap, _, _ := newTestReconciler(t)
	r.Detect(context.Background())
	on := true
	r.Set(context.Background(), SetRequest{ID: "llamacpp", Enabled: &on})
	name := "renamed"
	e, err := r.Set(context.Background(), SetRequest{ID: "llamacpp", Name: &name})
	if err != nil || e.Provider != "aiman-llamacpp" || e.Name != "renamed" {
		t.Fatalf("rename = %+v %v", e, err)
	}
	if last := ap.last(); len(last) != 1 || last[0].ProviderKey() != "aiman-llamacpp" {
		t.Fatalf("applied after rename = %+v", last)
	}
	if _, err := r.Set(context.Background(), SetRequest{ID: "nope", Name: &name}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestLMUXApplyFailureIsReported(t *testing.T) {
	r, _, ap, _, _ := newTestReconciler(t)
	r.Detect(context.Background())
	ap.mu.Lock()
	ap.fail = errors.New("pi models.json: permission denied")
	ap.mu.Unlock()
	on := true
	e, err := r.Set(context.Background(), SetRequest{ID: "llamacpp", Enabled: &on})
	if err != nil {
		t.Fatalf("a provider failure is state, not an RPC error: %v", err)
	}
	if e.Applied.OK || !strings.Contains(e.Applied.Error, "permission denied") || !e.Enabled {
		t.Fatalf("applied = %+v", e)
	}
	ap.mu.Lock()
	ap.fail = nil
	ap.mu.Unlock()
	s, _ := r.Detect(context.Background())
	if e := endpoint(t, s, "llamacpp"); !e.Applied.OK {
		t.Fatalf("the next pass must retry and recover: %+v", e.Applied)
	}
}

func TestLMUXImportOnce(t *testing.T) {
	r, _, _, _, home := newTestReconciler(t)
	off := false
	blocks := []config.LocalModel{{Name: "p4", BaseURL: "http://127.0.0.1:8080/v1/", Lean: &off, APIKeyEnv: "K",
		Models: []config.LocalModelEntry{{ID: "pinned"}}}}
	if err := r.Import(context.Background(), blocks); err != nil {
		t.Fatal(err)
	}
	e := endpoint(t, r.List(), "p4")
	if e.Source != "imported" || !e.Enabled || e.Lean || e.KeyRef != "K" || len(e.Models) != 1 || e.BaseURL != p4 {
		t.Fatalf("imported = %+v", e)
	}
	if err := r.Remove(context.Background(), "p4"); err != nil {
		t.Fatal(err)
	}
	if err := r.Import(context.Background(), blocks); err != nil {
		t.Fatal(err)
	}
	for _, e := range r.List().Endpoints {
		if e.BaseURL == p4 && e.Source == "imported" {
			t.Fatal("an imported URL must not come back after a remove")
		}
	}
	h, _ := config.LoadHostLocalModels(home)
	if len(h.Imported) != 1 || h.Imported[0] != p4 {
		t.Fatalf("imported = %v", h.Imported)
	}
}

func TestLMUXConcurrentChangesKeepEveryChange(t *testing.T) {
	r, _, _, _, home := newTestReconciler(t)
	r.Detect(context.Background())
	var wg sync.WaitGroup
	on := true
	wg.Add(3)
	go func() { defer wg.Done(); r.Set(context.Background(), SetRequest{ID: "llamacpp", Enabled: &on}) }()
	go func() { defer wg.Done(); n := "x"; r.Set(context.Background(), SetRequest{ID: "llamacpp", Name: &n}) }()
	go func() { defer wg.Done(); r.Detect(context.Background()) }()
	wg.Wait()
	h, _ := config.LoadHostLocalModels(home)
	if len(h.Endpoints) != 1 || !h.Endpoints[0].Enabled || h.Endpoints[0].Name != "x" {
		t.Fatalf("a change was lost: %+v", h.Endpoints)
	}
}
