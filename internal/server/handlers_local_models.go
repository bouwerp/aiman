package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/localmodels"
)

// LocalModels is the reconciler surface serve exposes over RPC.
type LocalModels interface {
	List() localmodels.State
	Detect(ctx context.Context) (localmodels.State, error)
	Add(ctx context.Context, req localmodels.AddRequest) (localmodels.EndpointState, error)
	Set(ctx context.Context, req localmodels.SetRequest) (localmodels.EndpointState, error)
	Remove(ctx context.Context, id string) error
}

// SetLocalModels wires the local_models.* RPCs. None set: every method
// answers unavailable.
func (s *Server) SetLocalModels(lm LocalModels) {
	s.localModels.Store(&lm)
}

func (s *Server) localModelsOrNil() LocalModels {
	p := s.localModels.Load()
	if p == nil {
		return nil
	}
	return *p
}

func (s *Server) dispatchLocalModels(ctx context.Context, req Request) Response {
	switch req.Method {
	case "local_models.list":
		return s.handleLocalModelsList(req)
	case "local_models.detect":
		return s.handleLocalModelsDetect(ctx, req)
	case "local_models.add":
		return s.handleLocalModelsAdd(ctx, req)
	case "local_models.set":
		return s.handleLocalModelsSet(ctx, req)
	case "local_models.remove":
		return s.handleLocalModelsRemove(ctx, req)
	default:
		return errResp(req.ID, CodeInvalidParams, "unknown method "+req.Method)
	}
}

func (s *Server) handleLocalModelsList(req Request) Response {
	lm := s.localModelsOrNil()
	if lm == nil {
		return errResp(req.ID, CodeUnavailable, "local models are not configured on this host")
	}
	st := lm.List()
	return Response{ID: req.ID, Result: map[string]any{
		"type":      "local_models",
		"rev":       st.Rev,
		"endpoints": st.Endpoints,
	}}
}

func (s *Server) handleLocalModelsDetect(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "only the operator may detect local models")
	}
	lm := s.localModelsOrNil()
	if lm == nil {
		return errResp(req.ID, CodeUnavailable, "local models are not configured on this host")
	}
	st, err := lm.Detect(ctx)
	if err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	return Response{ID: req.ID, Result: map[string]any{
		"type":      "local_models",
		"rev":       st.Rev,
		"endpoints": st.Endpoints,
	}}
}

func (s *Server) handleLocalModelsAdd(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "only the operator may add a local model")
	}
	lm := s.localModelsOrNil()
	if lm == nil {
		return errResp(req.ID, CodeUnavailable, "local models are not configured on this host")
	}
	var p struct {
		BaseURL string `json:"base_url"`
		Name    string `json:"name"`
		KeyRef  string `json:"key_ref"`
		Lean    *bool  `json:"lean"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || p.BaseURL == "" {
		return errResp(req.ID, CodeInvalidParams, "base_url is required")
	}
	e, err := lm.Add(ctx, localmodels.AddRequest{BaseURL: p.BaseURL, Name: p.Name, KeyRef: p.KeyRef, Lean: p.Lean})
	if err != nil {
		return localModelsErr(req.ID, err)
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "local_model", "endpoint": e}}
}

func (s *Server) handleLocalModelsSet(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "only the operator may change a local model")
	}
	lm := s.localModelsOrNil()
	if lm == nil {
		return errResp(req.ID, CodeUnavailable, "local models are not configured on this host")
	}
	var p struct {
		ID      string                    `json:"id"`
		Enabled *bool                     `json:"enabled"`
		Lean    *bool                     `json:"lean"`
		Name    *string                   `json:"name"`
		KeyRef  *string                   `json:"key_ref"`
		Models  *[]config.LocalModelEntry `json:"models"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || p.ID == "" {
		return errResp(req.ID, CodeInvalidParams, "id is required")
	}
	e, err := lm.Set(ctx, localmodels.SetRequest{
		ID: p.ID, Enabled: p.Enabled, Lean: p.Lean, Name: p.Name, KeyRef: p.KeyRef, Models: p.Models,
	})
	if err != nil {
		return localModelsErr(req.ID, err)
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "local_model", "endpoint": e}}
}

func (s *Server) handleLocalModelsRemove(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "only the operator may remove a local model")
	}
	lm := s.localModelsOrNil()
	if lm == nil {
		return errResp(req.ID, CodeUnavailable, "local models are not configured on this host")
	}
	var p struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil || p.ID == "" {
		return errResp(req.ID, CodeInvalidParams, "id is required")
	}
	if err := lm.Remove(ctx, p.ID); err != nil {
		return localModelsErr(req.ID, err)
	}
	return Response{ID: req.ID, Result: map[string]any{"type": "local_models_removed", "id": p.ID}}
}

func localModelsErr(id string, err error) Response {
	switch {
	case errors.Is(err, localmodels.ErrNotFound):
		return errResp(id, CodeNotFound, err.Error())
	case errors.Is(err, localmodels.ErrUnreachable):
		return errResp(id, CodeUnreachable, err.Error())
	case errors.Is(err, localmodels.ErrInvalid):
		return errResp(id, CodeInvalidParams, err.Error())
	default:
		return errResp(id, CodeInvalidParams, err.Error())
	}
}

// WireLocalModelsCallbacks binds OnChange and OnFound to the hub and notify
// recorder. Call after SetLocalModels when building the reconciler in serve.
func WireLocalModelsCallbacks(s *Server, opts *localmodels.ReconcilerOptions) {
	if s == nil || opts == nil {
		return
	}
	opts.OnChange = func(st localmodels.State) {
		s.hub.Publish(SessionEvent{Type: "local_models", Rev: int64(st.Rev)})
	}
	opts.OnFound = func(e config.HostEndpoint) {
		detail := fmt.Sprintf("found %s at %s; enable it with aiman local-models enable %s", e.Kind, e.BaseURL, e.ID)
		if rec := s.NotifyRecorder(); rec != nil {
			_ = rec.Emit(context.Background(), "", "", domain.NotifyLocalModelFound, detail)
		}
	}
}
