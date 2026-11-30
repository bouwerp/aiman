package localmodels

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/infra/config"
)

// Sentinel errors for Add, Set and Remove.
var (
	ErrInvalid     = errors.New("invalid local model request")
	ErrNotFound    = errors.New("local model not found")
	ErrUnreachable = errors.New("local model unreachable")
)

// ReconcilerOptions configures NewReconciler.
type ReconcilerOptions struct {
	Home     string
	Probe    Probe                                                                 // nil: HTTPProbe
	Apply    func(ctx context.Context, blocks []config.LocalModel) (Result, error) // nil: Apply with Options{Home}
	Ports    []int                                                                 // nil: DetectPorts
	Every    time.Duration                                                         // detection period; 0: 10 minutes
	OnChange func(State)                                                           // after every committed change
	OnFound  func(config.HostEndpoint)                                             // a new candidate
}

// Applied is the last Apply outcome for one endpoint.
type Applied struct {
	OK        bool      `json:"ok"`
	Error     string    `json:"error,omitempty"`
	At        time.Time `json:"at"`
	Conflicts []string  `json:"conflicts,omitempty"`
}

// EndpointState is a host endpoint plus its runtime apply status.
type EndpointState struct {
	config.HostEndpoint
	Provider string  `json:"provider"` // "aiman-"+ID
	Applied  Applied `json:"applied"`
}

// State is the reconciler's public view of the host store.
type State struct {
	Rev       int             `json:"rev"`
	Endpoints []EndpointState `json:"endpoints"`
}

// AddRequest is a manual endpoint add.
type AddRequest struct {
	BaseURL, Name, KeyRef string
	Lean                  *bool
}

// SetRequest changes fields of an existing endpoint. Nil pointers leave the
// field alone.
type SetRequest struct {
	ID            string
	Enabled, Lean *bool
	Name, KeyRef  *string
	Models        *[]config.LocalModelEntry
}

// Reconciler owns the host local-models file, detection and Apply.
type Reconciler struct {
	home     string
	probe    Probe
	applyFn  func(ctx context.Context, blocks []config.LocalModel) (Result, error)
	ports    []int
	every    time.Duration
	onChange func(State)
	onFound  func(config.HostEndpoint)

	mu       sync.Mutex
	file     config.HostLocalModels
	applied  map[string]Applied
	last     Result
	lastOK   bool
	dirtyApp bool // true when enabled endpoints need Apply
}

// NewReconciler builds a reconciler. It loads the host file once.
func NewReconciler(opts ReconcilerOptions) *Reconciler {
	probe := opts.Probe
	if probe == nil {
		probe = HTTPProbe
	}
	applyFn := opts.Apply
	if applyFn == nil {
		home := opts.Home
		applyFn = func(ctx context.Context, blocks []config.LocalModel) (Result, error) {
			return Apply(ctx, blocks, Options{Home: home})
		}
	}
	ports := opts.Ports
	if ports == nil {
		ports = append([]int(nil), DetectPorts...)
	}
	every := opts.Every
	if every <= 0 {
		every = 10 * time.Minute
	}
	r := &Reconciler{
		home:     opts.Home,
		probe:    probe,
		applyFn:  applyFn,
		ports:    ports,
		every:    every,
		onChange: opts.OnChange,
		onFound:  opts.OnFound,
		applied:  map[string]Applied{},
	}
	if h, err := config.LoadHostLocalModels(opts.Home); err == nil {
		r.file = h
	}
	return r
}

// Run detects at once, then every Every, until ctx ends.
func (r *Reconciler) Run(ctx context.Context) {
	_, _ = r.Detect(ctx)
	t := time.NewTicker(r.every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_, _ = r.Detect(ctx)
		}
	}
}

// List returns the current state without probing.
func (r *Reconciler) List() State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.stateLocked()
}

// LastResult is the last Apply result; ok is false before the first Apply.
func (r *Reconciler) LastResult() (Result, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last, r.lastOK
}

// Detect probes the configured ports and merges the results.
func (r *Reconciler) Detect(ctx context.Context) (State, error) {
	r.mu.Lock()
	changed := false
	var found []config.HostEndpoint
	for _, port := range r.ports {
		base := fmt.Sprintf("http://127.0.0.1:%d/v1", port)
		kind, models, err := r.probe(ctx, base, "")
		if err != nil {
			if r.markUnreachableLocked(base) {
				changed = true
			}
			continue
		}
		e, isNew, ch := r.mergeProbeLocked(base, kind, models)
		if ch {
			changed = true
		}
		if isNew {
			found = append(found, e)
		}
	}
	var commitErr error
	if changed {
		commitErr = r.commitLocked()
	}
	if commitErr == nil && (r.dirtyApp || changed) {
		r.applyLocked(ctx)
	}
	st := r.stateLocked()
	notifyChange := changed && commitErr == nil
	r.mu.Unlock()
	if notifyChange || len(found) > 0 {
		r.emit(st, found)
	}
	return st, commitErr
}

// Add registers a manual endpoint after probing it.
func (r *Reconciler) Add(ctx context.Context, req AddRequest) (EndpointState, error) {
	canon, err := config.CanonicalBaseURL(req.BaseURL)
	if err != nil {
		return EndpointState{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	if req.KeyRef != "" && !config.ValidKeyRef(req.KeyRef) {
		return EndpointState{}, fmt.Errorf("%w: key_ref", ErrInvalid)
	}
	if req.KeyRef != "" && !loopbackURL(canon) && !strings.HasPrefix(canon, "https://") {
		return EndpointState{}, fmt.Errorf("%w: credentialed URL must be https", ErrInvalid)
	}

	r.mu.Lock()
	if id := r.idByURLLocked(canon); id != "" {
		r.mu.Unlock()
		return EndpointState{}, fmt.Errorf("%w: url already registered as %s", ErrInvalid, id)
	}
	kind, models, err := r.probe(ctx, canon, req.KeyRef)
	if err != nil {
		r.mu.Unlock()
		return EndpointState{}, fmt.Errorf("%w: %v", ErrUnreachable, err)
	}
	lean := true
	if req.Lean != nil {
		lean = *req.Lean
	}
	idBase := addIDBase(kind, canon)
	e := config.HostEndpoint{
		ID:        r.allocIDLocked(idBase),
		Name:      req.Name,
		BaseURL:   canon,
		Kind:      kind,
		Source:    "manual",
		Enabled:   true,
		Lean:      lean,
		KeyRef:    req.KeyRef,
		Observed:  models,
		Reachable: true,
	}
	if e.Name == "" {
		e.Name = e.ID
	}
	r.file.Endpoints = append(r.file.Endpoints, e)
	r.file.Suppressed = removeURL(r.file.Suppressed, canon)
	if err := r.commitLocked(); err != nil {
		r.mu.Unlock()
		return EndpointState{}, err
	}
	r.applyLocked(ctx)
	st := r.stateLocked()
	out := endpointOf(st, e.ID)
	r.mu.Unlock()
	r.emit(st, nil)
	return out, nil
}

// Set changes fields of an existing endpoint.
func (r *Reconciler) Set(ctx context.Context, req SetRequest) (EndpointState, error) {
	r.mu.Lock()
	i := r.indexLocked(req.ID)
	if i < 0 {
		r.mu.Unlock()
		return EndpointState{}, ErrNotFound
	}
	e := &r.file.Endpoints[i]
	if req.Enabled != nil {
		e.Enabled = *req.Enabled
	}
	if req.Lean != nil {
		e.Lean = *req.Lean
	}
	if req.Name != nil {
		e.Name = *req.Name
	}
	if req.KeyRef != nil {
		if *req.KeyRef != "" && !config.ValidKeyRef(*req.KeyRef) {
			r.mu.Unlock()
			return EndpointState{}, fmt.Errorf("%w: key_ref", ErrInvalid)
		}
		e.KeyRef = *req.KeyRef
	}
	if req.Models != nil {
		e.Models = append([]config.LocalModelEntry(nil), (*req.Models)...)
	}
	if err := r.commitLocked(); err != nil {
		r.mu.Unlock()
		return EndpointState{}, err
	}
	r.applyLocked(ctx)
	st := r.stateLocked()
	out := endpointOf(st, req.ID)
	r.mu.Unlock()
	r.emit(st, nil)
	return out, nil
}

// Remove drops an endpoint. A detected URL is suppressed so Detect will not
// add it again.
func (r *Reconciler) Remove(ctx context.Context, id string) error {
	r.mu.Lock()
	i := r.indexLocked(id)
	if i < 0 {
		r.mu.Unlock()
		return ErrNotFound
	}
	e := r.file.Endpoints[i]
	r.file.Endpoints = append(r.file.Endpoints[:i], r.file.Endpoints[i+1:]...)
	delete(r.applied, id)
	if e.Source == "detected" {
		r.file.Suppressed = appendUnique(r.file.Suppressed, e.BaseURL)
	}
	if err := r.commitLocked(); err != nil {
		r.mu.Unlock()
		return err
	}
	r.applyLocked(ctx)
	st := r.stateLocked()
	r.mu.Unlock()
	r.emit(st, nil)
	return nil
}

// Import folds a pushed local_models block into the host store once per URL.
func (r *Reconciler) Import(ctx context.Context, blocks []config.LocalModel) error {
	r.mu.Lock()
	changed := false
	for _, b := range blocks {
		canon, err := config.CanonicalBaseURL(b.BaseURL)
		if err != nil {
			continue
		}
		if containsURL(r.file.Imported, canon) {
			continue
		}
		r.file.Imported = append(r.file.Imported, canon)
		changed = true
		if r.idByURLLocked(canon) != "" {
			continue
		}
		lean := b.LeanOn()
		idBase := b.Name
		if idBase == "" {
			idBase = idFromURL(canon)
		}
		e := config.HostEndpoint{
			ID:        r.allocIDLocked(idBase),
			Name:      b.Name,
			BaseURL:   canon,
			Source:    "imported",
			Enabled:   true,
			Lean:      lean,
			KeyRef:    b.APIKeyEnv,
			Models:    append([]config.LocalModelEntry(nil), b.Models...),
			Reachable: true,
		}
		if e.Name == "" {
			e.Name = e.ID
		}
		r.file.Endpoints = append(r.file.Endpoints, e)
	}
	if !changed {
		r.mu.Unlock()
		return nil
	}
	if err := r.commitLocked(); err != nil {
		r.mu.Unlock()
		return err
	}
	r.applyLocked(ctx)
	st := r.stateLocked()
	r.mu.Unlock()
	r.emit(st, nil)
	return nil
}

func addIDBase(kind, canon string) string {
	hostID := idFromURL(canon)
	if hostID != "" && hostID != "localhost" && hostID != "127-0-0-1" {
		return hostID
	}
	if kind != "" {
		return kind
	}
	if hostID != "" {
		return hostID
	}
	return "endpoint"
}
