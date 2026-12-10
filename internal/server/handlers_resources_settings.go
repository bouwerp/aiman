package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/cgroup"
	"github.com/bouwerp/aiman/internal/domain"
	"github.com/bouwerp/aiman/internal/infra/config"
)

// ResourcesSettingsTimeout bounds one resources.settings_set: the slice and
// every running scope, each unit at most resourcesUnitTimeout.
const ResourcesSettingsTimeout = 2 * time.Minute

// resourcesUnitTimeout bounds one systemctl call of a settings apply.
const resourcesUnitTimeout = 5 * time.Second

// Sources of the session limits resources.settings reports.
const (
	ResourcesSourcePushed   = "pushed"
	ResourcesSourceOperator = "operator"
	ResourcesSourceDefault  = "default"
)

// ResourcesStore is the host's resources file (config.HostResourcesStore).
// Load's bool reports whether the file exists.
type ResourcesStore interface {
	Load() (config.ResourcesConfig, bool, error)
	Update(fn func(*config.ResourcesConfig) error) (config.ResourcesConfig, error)
}

// resourcesHost is where serve's session limits come from.
type resourcesHost struct {
	store  ResourcesStore
	pushed config.ResourcesConfig
}

func (s *Server) resourcesHostState() resourcesHost {
	if h := s.resourcesHost.Load(); h != nil {
		return *h
	}
	return resourcesHost{}
}

// SetResourcesStore sets the host's resources file. While it does not
// exist the pushed block is the source of truth; resources.settings_set
// writes it.
func (s *Server) SetResourcesStore(st ResourcesStore) {
	h := s.resourcesHostState()
	h.store = st
	s.resourcesHost.Store(&h)
}

// SetResourcesPushed records the resources block the laptop pushed, which
// resources.settings reports while the host has no file of its own.
func (s *Server) SetResourcesPushed(cfg config.ResourcesConfig) {
	h := s.resourcesHostState()
	h.pushed = cfg
	s.resourcesHost.Store(&h)
}

// SessionDefaults are the limits a session scope gets without an override,
// read live: CI and verify scopes and the harness clamp follow a save.
func (s *Server) SessionDefaults() cgroup.Limits { return s.resourceOptions().Limits }

// OnResourcesChanged registers fn to run, under resourcesMu, after every
// change of the session defaults (the harness run-memory clamp).
func (s *Server) OnResourcesChanged(fn func(cgroup.Limits)) {
	s.resourcesMu.Lock()
	defer s.resourcesMu.Unlock()
	s.onResources = append(s.onResources, fn)
}

// resourcesConfigured is what the host stores, its source, and whether the
// file exists.
func (s *Server) resourcesConfigured() (config.ResourcesConfig, string, error) {
	h := s.resourcesHostState()
	if h.store != nil {
		cfg, exists, err := h.store.Load()
		if err != nil {
			return h.pushed, sourceOfPushed(h.pushed), err
		}
		if exists {
			return cfg, ResourcesSourceOperator, nil
		}
	}
	return h.pushed, sourceOfPushed(h.pushed), nil
}

func sourceOfPushed(cfg config.ResourcesConfig) string {
	if cfg.Session == (config.SessionResources{}) && cfg.SessionsSlice == (config.SliceResources{}) {
		return ResourcesSourceDefault
	}
	return ResourcesSourcePushed
}

// ResourcesSettings is resources.settings' result body.
type ResourcesSettings struct {
	Session       cgroup.Limits           `json:"session"`
	Configured    resourcesConfiguredView `json:"configured"`
	SessionsSlice sliceSettings           `json:"sessions_slice"`
	UserSlice     userSliceSettings       `json:"user_slice"`
	Supported     bool                    `json:"supported"`
	Source        string                  `json:"source"`
	Warnings      []string                `json:"warnings"`
}

type resourcesConfiguredView struct {
	Session       config.SessionResources `json:"session"`
	SessionsSlice config.SliceResources   `json:"sessions_slice"`
}

type sliceSettings struct {
	MemoryHigh int64 `json:"memory_high"`
	Derived    bool  `json:"derived"`
}

type userSliceSettings struct {
	MemoryHigh int64 `json:"memory_high,omitempty"`
	MemoryMax  int64 `json:"memory_max,omitempty"`
}

// HeldSession names a running session and the memory it holds.
type HeldSession struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
	Held int64  `json:"held"`
}

// FailedScope is a running scope a settings apply could not change.
type FailedScope struct {
	ID    string `json:"id"`
	Error string `json:"error"`
}

// runningScopes are the sessions whose scope exists now.
func (s *Server) runningScopes(ctx context.Context, sd *cgroup.Systemd) []cgroup.SessionRef {
	if sd == nil {
		return nil
	}
	var out []cgroup.SessionRef
	for _, ref := range s.resourceSessions(ctx) {
		if sd.Active(ref.ID) {
			out = append(out, ref)
		}
	}
	return out
}

func (s *Server) resourcesSettings(ctx context.Context) ResourcesSettings {
	opts := s.resourceOptions()
	cfg, source, err := s.resourcesConfigured()
	_, warns := cfg.SessionLimits()
	if _, more := cfg.SliceMemoryHigh(); len(more) > 0 {
		warns = append(warns, more...)
	}
	if err != nil {
		warns = append(warns, "reading "+config.ResourcesFile+": "+err.Error())
	}
	out := ResourcesSettings{
		Session:       opts.Limits,
		Configured:    resourcesConfiguredView{Session: cfg.Session, SessionsSlice: cfg.SessionsSlice},
		SessionsSlice: sliceSettings{MemoryHigh: opts.SliceMemoryHigh, Derived: strings.TrimSpace(cfg.SessionsSlice.MemoryHigh) == ""},
		Supported:     opts.Systemd != nil,
		Source:        source,
	}
	if sd := opts.Systemd; sd != nil {
		out.UserSlice.MemoryHigh = sd.UserSliceMemoryHigh()
		if snap := s.sampler.Load().Snapshot(); snap.UserSlice != nil {
			out.UserSlice.MemoryMax = snap.UserSlice.MemoryMax
		}
		n := int64(len(s.runningScopes(ctx, sd)))
		if high, slice := opts.Limits.MemoryHigh, opts.SliceMemoryHigh; n > 0 && high > 0 && slice > 0 && n*high > slice {
			warns = append(warns, fmt.Sprintf("%d running sessions at memory_high %s each exceed the sessions slice %s",
				n, cgroup.FormatSize(high), cgroup.FormatSize(slice)))
		}
	}
	out.Warnings = append([]string{}, warns...)
	return out
}

// handleResourcesSettings answers resources.settings {}: the effective
// session defaults, what the host stores and where it came from.
func (s *Server) handleResourcesSettings(ctx context.Context, req Request) Response {
	return Response{ID: req.ID, Result: settingsBody(s.resourcesSettings(ctx), nil)}
}

func settingsBody(st ResourcesSettings, extra map[string]any) map[string]any {
	out := map[string]any{
		"type": "resources_settings", "session": st.Session, "configured": st.Configured,
		"sessions_slice": st.SessionsSlice, "user_slice": st.UserSlice,
		"supported": st.Supported, "source": st.Source, "warnings": st.Warnings,
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// settingsSetParams is resources.settings_set's params. A nil field is left
// alone; "" resets it to its default (the slice: derived).
type settingsSetParams struct {
	Session *struct {
		MemoryHigh    *string `json:"memory_high"`
		MemoryMax     *string `json:"memory_max"`
		MemorySwapMax *string `json:"memory_swap_max"`
	} `json:"session"`
	SessionsSlice *struct {
		MemoryHigh *string `json:"memory_high"`
	} `json:"sessions_slice"`
	Force bool `json:"force"`
}

// apply writes the params onto cfg, checking each size.
func (p settingsSetParams) apply(cfg *config.ResourcesConfig) error {
	set := func(dst *string, v *string, key string) error {
		if v == nil {
			return nil
		}
		val := strings.TrimSpace(*v)
		if strings.EqualFold(val, "derived") && key == "sessions_slice.memory_high" {
			val = ""
		}
		if _, err := cgroup.ParseSize(val); err != nil {
			return fmt.Errorf("%s: %w", key, err)
		}
		*dst = val
		return nil
	}
	if p.Session != nil {
		if err := set(&cfg.Session.MemoryHigh, p.Session.MemoryHigh, "session.memory_high"); err != nil {
			return err
		}
		if err := set(&cfg.Session.MemoryMax, p.Session.MemoryMax, "session.memory_max"); err != nil {
			return err
		}
		if err := set(&cfg.Session.MemorySwapMax, p.Session.MemorySwapMax, "session.memory_swap_max"); err != nil {
			return err
		}
	}
	if p.SessionsSlice != nil {
		if err := set(&cfg.SessionsSlice.MemoryHigh, p.SessionsSlice.MemoryHigh, "sessions_slice.memory_high"); err != nil {
			return err
		}
	}
	return nil
}

// OverMaxData is the refusal data of a limit change that would put a
// running session at or above its new memory_max.
type OverMaxData struct {
	OverMax []HeldSession `json:"over_max"`
}

// heldOver lists running sessions whose held memory is at or above the value
// limit picks from their limits.
func heldOver(sd *cgroup.Systemd, refs []cgroup.SessionRef, limitsOf func(string) cgroup.Limits, pick func(cgroup.Limits) int64) []HeldSession {
	out := []HeldSession{}
	for _, ref := range refs {
		limit := pick(limitsOf(ref.ID))
		if limit <= 0 {
			continue
		}
		if held, ok := cgroup.ReadHeld(sd.ScopeDir(ref.ID)); ok && held >= limit {
			out = append(out, HeldSession{ID: ref.ID, Name: ref.Name, Held: held})
		}
	}
	return out
}

func memoryMaxOf(l cgroup.Limits) int64  { return l.MemoryMax }
func memoryHighOf(l cgroup.Limits) int64 { return l.MemoryHigh }

// handleResourcesSettingsSet answers resources.settings_set: validate the new
// defaults, apply them to the sessions slice and every running scope, then
// save them in the host's resources file.
func (s *Server) handleResourcesSettingsSet(ctx context.Context, req Request) Response {
	if s.isSessionCall(ctx, req) {
		return errResp(req.ID, CodeNeedsOperator, "only the operator may change the host's session limits")
	}
	var p settingsSetParams
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return errResp(req.ID, CodeInvalidParams, err.Error())
		}
	}
	store := s.resourcesHostState().store
	if store == nil {
		return errResp(req.ID, CodeUnavailable, "this serve keeps no host resources file")
	}

	s.resourcesMu.Lock()
	defer s.resourcesMu.Unlock()

	oldCfg, _, err := s.resourcesConfigured()
	if err != nil {
		return errResp(req.ID, CodeUnavailable, err.Error())
	}
	newCfg := oldCfg
	if err := p.apply(&newCfg); err != nil {
		return errResp(req.ID, CodeInvalidParams, err.Error())
	}
	old := s.resourceOptions()
	next, bad := s.optionsFor(newCfg, old)
	if bad != "" {
		return errResp(req.ID, CodeInvalidParams, bad)
	}
	sd := old.Systemd
	running := s.runningScopes(ctx, sd)
	if sd != nil && !p.Force {
		if over := heldOver(sd, running, next.sessionLimits, memoryMaxOf); len(over) > 0 {
			return Response{ID: req.ID, Error: &Error{
				Code:    CodeInvalidParams,
				Message: fmt.Sprintf("%d running sessions hold at least the new memory_max and would be killed; pass force to apply anyway", len(over)),
				Data:    OverMaxData{OverMax: over},
			}}
		}
	}

	s.SetResources(next)
	for _, fn := range s.onResources {
		fn(next.Limits)
	}
	applied, overridden, failed := []string{}, []string{}, []FailedScope{}
	overHigh := []HeldSession{}
	sliceErr := ""
	if sd != nil {
		raising := sliceRank(next.SliceMemoryHigh) >= sliceRank(old.SliceMemoryHigh)
		ensureSlice := func() {
			cctx, cancel := context.WithTimeout(ctx, resourcesUnitTimeout)
			defer cancel()
			if err := sd.EnsureSlice(cctx, next.SliceMemoryHigh); err != nil {
				sliceErr = err.Error()
			}
		}
		if raising {
			ensureSlice()
		}
		for _, ref := range running {
			if next.Overrides.Get(ref.ID) != (cgroup.Limits{}) {
				overridden = append(overridden, ref.ID)
			}
			cctx, cancel := context.WithTimeout(ctx, resourcesUnitTimeout)
			err := sd.SetLimits(cctx, ref.ID, next.sessionLimits(ref.ID))
			cancel()
			if err != nil {
				failed = append(failed, FailedScope{ID: ref.ID, Error: err.Error()})
				continue
			}
			applied = append(applied, ref.ID)
		}
		if !raising {
			ensureSlice()
		}
		overHigh = heldOver(sd, running, next.sessionLimits, memoryHighOf)
	}

	if _, err := store.Update(func(c *config.ResourcesConfig) error {
		keep := *c
		*c = newCfg
		// enabled, tmpdir and scratch_janitor are file-only.
		c.Enabled, c.Tmpdir, c.ScratchJanitor = keep.Enabled, keep.Tmpdir, keep.ScratchJanitor
		return nil
	}); err != nil {
		return errResp(req.ID, CodeUnavailable, "the limits are applied but saving "+config.ResourcesFile+" failed: "+err.Error())
	}
	s.appendEvent(ctx, domain.ResourcesLedger, domain.EventActorUser, domain.EventResourcesSettingsSet, map[string]any{
		"old":     resourcesConfiguredView{Session: oldCfg.Session, SessionsSlice: oldCfg.SessionsSlice},
		"new":     resourcesConfiguredView{Session: newCfg.Session, SessionsSlice: newCfg.SessionsSlice},
		"applied": len(applied), "failed": len(failed), "force": p.Force,
	})
	if sliceErr != "" || len(failed) > 0 {
		log.Printf("resources: settings applied with errors: slice %q, %d scopes failed", sliceErr, len(failed))
	}
	return Response{ID: req.ID, Result: settingsBody(s.resourcesSettings(ctx), map[string]any{
		"applied": applied, "overridden": overridden, "over_high": overHigh,
		"failed": failed, "slice_error": sliceErr,
	})}
}

// sliceRank orders slice limits for the raise-or-lower choice: no limit is
// the highest.
func sliceRank(v int64) int64 {
	if v <= 0 {
		return 1<<63 - 1
	}
	return v
}

// optionsFor builds the resource options cfg asks for on top of cur, or a
// reason to refuse it.
func (s *Server) optionsFor(cfg config.ResourcesConfig, cur ResourceOptions) (ResourceOptions, string) {
	limits, warns := cfg.SessionLimits()
	if len(warns) > 0 {
		return cur, warns[0]
	}
	if limits.MemoryHigh > 0 && limits.MemoryMax > 0 && limits.MemoryMax < limits.MemoryHigh {
		return cur, fmt.Sprintf("memory_max %s is below memory_high %s",
			cgroup.FormatSize(limits.MemoryMax), cgroup.FormatSize(limits.MemoryHigh))
	}
	slice, warns := cfg.SliceMemoryHigh()
	if len(warns) > 0 {
		return cur, warns[0]
	}
	next := cur
	next.Limits = limits
	if sd := cur.Systemd; sd != nil {
		userHigh := sd.UserSliceMemoryHigh()
		if slice != 0 && userHigh > 0 && (slice == cgroup.Infinity || slice > userHigh) {
			return cur, fmt.Sprintf("sessions_slice.memory_high %s is above the user slice's memory.high %s",
				cgroup.FormatSize(slice), cgroup.FormatSize(userHigh))
		}
		if slice == 0 {
			slice = cgroup.DefaultSliceMemoryHigh(userHigh)
		}
	}
	next.SliceMemoryHigh = slice
	return next, ""
}

// limitsLauncher is the ptyruntime Scoper serve gives the pty manager: the
// scope step of every holder start takes resourcesMu and reads the session's
// limits at the systemd call, so a start cannot restore replaced limits.
type limitsLauncher struct {
	s  *Server
	sd *cgroup.Systemd
}

// ScopeLauncher wraps sd for ptyruntime.Manager.Scopes.
func (s *Server) ScopeLauncher(sd *cgroup.Systemd) interface {
	Launch(key string, limits cgroup.Limits) ([]string, string)
	LiftThrottle(dir string) error
} {
	return limitsLauncher{s: s, sd: sd}
}

func (l limitsLauncher) Launch(key string, _ cgroup.Limits) ([]string, string) {
	l.s.resourcesMu.Lock()
	defer l.s.resourcesMu.Unlock()
	return l.sd.Launch(key, l.s.resourceOptions().sessionLimits(key))
}

func (l limitsLauncher) LiftThrottle(dir string) error { return l.sd.LiftThrottle(dir) }
