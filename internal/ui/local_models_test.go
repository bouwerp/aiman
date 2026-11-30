package ui

import (
	"errors"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/usecase"
)

func TestLocalModelsOldServe(t *testing.T) {
	m := &Model{localModels: &localModelsView{remote: config.Remote{Host: "h"}, loading: true}}
	m.routeLocalModelsMsg(localModelsMsg{host: "h", err: usecase.ErrRPCUnsupported})
	if !m.localModels.old || m.localModels.err != "update the host" {
		t.Fatalf("old serve: %+v", m.localModels)
	}
	m.routeLocalModelsMsg(localModelsMsg{host: "h", err: errors.New("unknown method local_models.list")})
	if m.localModels.err != "update the host" {
		t.Fatalf("unknown method: %q", m.localModels.err)
	}
}
