//go:build lmux_q1

package server

import (
	"context"
	"testing"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/localmodels"
)

// Acceptance tests for docs/specs/local-models-ux.md §3 (piece Q1). Do not edit.

func lmuxServer(t *testing.T) *Server {
	t.Helper()
	repo := testRepo(t)
	if err := repo.Save(context.Background(), &domain.Session{ID: "id-1", Name: "alpha", Status: domain.SessionStatusActive}); err != nil {
		t.Fatal(err)
	}
	srv := New(nil, repo, nil, nil, nil, nil, "t")
	probe := func(_ context.Context, base, _ string) (string, []config.LocalModelEntry, error) {
		return "llamacpp", []config.LocalModelEntry{{ID: "q"}}, nil
	}
	apply := func(context.Context, []config.LocalModel) (localmodels.Result, error) {
		return localmodels.Result{}, nil
	}
	srv.SetLocalModels(localmodels.NewReconciler(localmodels.ReconcilerOptions{
		Home: t.TempDir(), Probe: probe, Apply: apply, Ports: []int{8080},
	}))
	return srv
}

func TestLMUXRPCUnavailableWithoutReconciler(t *testing.T) {
	srv := New(nil, testRepo(t), nil, nil, nil, nil, "t")
	resp := rpc(t, srv, "", "local_models.list", map[string]any{})
	if resp.Error == nil || resp.Error.Code != CodeUnavailable {
		t.Fatalf("got %+v", resp.Error)
	}
}

func TestLMUXRPCSessionCallerRefused(t *testing.T) {
	srv := lmuxServer(t)
	for _, m := range []string{"local_models.detect", "local_models.add", "local_models.set", "local_models.remove"} {
		resp := rpc(t, srv, "id-1", m, map[string]any{"base_url": "http://127.0.0.1:8080/v1", "id": "llamacpp", "enabled": true})
		if resp.Error == nil || resp.Error.Code != CodeNeedsOperator {
			t.Errorf("%s from a session: %+v", m, resp.Error)
		}
	}
	resp := rpc(t, srv, "id-1", "local_models.list", map[string]any{})
	if resp.Error != nil {
		t.Fatalf("list is a read: %+v", resp.Error)
	}
}

func TestLMUXRPCFlow(t *testing.T) {
	srv := lmuxServer(t)
	var list struct {
		Type      string                      `json:"type"`
		Endpoints []localmodels.EndpointState `json:"endpoints"`
	}
	rpcOK(t, srv, "", "local_models.detect", map[string]any{}, &list)
	if list.Type != "local_models" || len(list.Endpoints) != 1 || list.Endpoints[0].Enabled {
		t.Fatalf("detect = %+v", list)
	}
	var one struct {
		Type     string                    `json:"type"`
		Endpoint localmodels.EndpointState `json:"endpoint"`
	}
	rpcOK(t, srv, "", "local_models.set", map[string]any{"id": list.Endpoints[0].ID, "enabled": true}, &one)
	if one.Type != "local_model" || !one.Endpoint.Enabled {
		t.Fatalf("set = %+v", one)
	}
	resp := rpc(t, srv, "", "local_models.set", map[string]any{"id": "nope", "enabled": true})
	if resp.Error == nil || resp.Error.Code != CodeNotFound {
		t.Fatalf("unknown id: %+v", resp.Error)
	}
	resp = rpc(t, srv, "", "local_models.add", map[string]any{"base_url": "http://u:p@x/v1"})
	if resp.Error == nil || resp.Error.Code != CodeInvalidParams {
		t.Fatalf("bad url: %+v", resp.Error)
	}
	var removed struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	rpcOK(t, srv, "", "local_models.remove", map[string]any{"id": list.Endpoints[0].ID}, &removed)
	if removed.Type != "local_models_removed" {
		t.Fatalf("remove = %+v", removed)
	}
}
