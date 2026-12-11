package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// State is the reconciler's view of the engine (spec 14.2).
type State string

const (
	StateDisabled  State = "disabled"   // memory.enabled false
	StateNoSystemd State = "no_systemd" // systemctl --user show-environment fails
	StateNoDocker  State = "no_docker"  // docker compose version fails
	StateWaiting   State = "waiting"    // install or start held: gate closed, RAM or disk short
	StatePulling   State = "pulling"    // docker compose pull in progress
	StateStarting  State = "starting"   // unit started or restarted, no healthy check yet
	StateRunning   State = "running"    // last health check passed
	StateFailing   State = "failing"    // pull failed, or health failed; backing off
)

// Status is the reconciler's answer. Error is "" in disabled, starting and
// running, except a running or starting engine whose upgrade is held, which
// carries "upgrade waits: <reason>". In no_systemd and no_docker it is the
// probe's error, in waiting the reason, in failing the pull or health error.
// One line, at most 1 KiB. NextTry is the end of the backoff while failing,
// else zero.
type Status struct {
	State   State
	Error   string
	Since   time.Time // when State last changed
	NextTry time.Time
}

// Docker is the reconciler's Docker seam.
type Docker struct {
	Compose func(ctx context.Context) error            // `docker compose version`
	Pull    func(ctx context.Context, o Options) error // `docker compose -p .. -f .. pull`
}

// Host is the reconciler's preflight seam.
type Host struct {
	MemAvailable   func() (uint64, error)                    // bytes, /proc/meminfo MemAvailable
	DockerRootFree func(ctx context.Context) (uint64, error) // bytes free on `docker info` DockerRootDir
}

// ReconcileOptions configures a Reconciler.
type ReconcileOptions struct {
	Enabled bool
	// Engine returns the options and LLM key `aiman memory engine run` would
	// use now, so the compose file the reconciler compares and writes is byte
	// for byte the unit's.
	Engine   func() (Options, string)
	Unit     string // "" is DefaultUnit
	UnitPath string // absolute path of the user unit file
	UnitFile []byte
	// Units runs `systemctl --user <args...>` and returns its stdout and its
	// exit error. Every systemd action goes through it.
	Units  func(ctx context.Context, args ...string) (string, error)
	Docker Docker
	Health func(ctx context.Context) error
	Host   Host
	Gate   func() bool // nil is always open
	// WarmUp runs once per start of the engine, in the background, the first
	// time a health check passes: the api loads its reranker lazily, so the
	// first recall otherwise pays about 3s. Its result is ignored. Nil is off.
	WarmUp func(ctx context.Context)
	Now    func() time.Time                 // nil is time.Now
	Logf   func(format string, args ...any) // nil is log.Printf
}

const (
	DefaultUnit              = "aiman-memory.service"
	StepEvery                = 5 * time.Minute
	CheckEvery               = 30 * time.Second
	StartGrace               = 10 * time.Minute
	FailedChecks             = 3
	MinMemAvailable   uint64 = 4 << 30
	MinDockerRootFree uint64 = 8 << 30
)

// Backoffs: the n-th consecutive failure (from 0) waits Backoffs[min(n, 2)].
var Backoffs = [3]time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

const maxStatusError = 1 << 10

// Reconciler installs, upgrades and keeps the engine's user unit running.
// Step calls are serialised; Check and Status never wait for a Step.
type Reconciler struct {
	o    ReconcileOptions
	kick chan struct{}

	stepMu  sync.Mutex // serialises Step
	checkMu sync.Mutex // serialises Check

	mu           sync.Mutex
	state        State
	err          string
	held         string // upgrade held while starting or running
	since        time.Time
	nextTry      time.Time
	graceAt      time.Time
	gen          uint64 // grows on every state write, so Check drops stale results
	fromPull     bool   // failing because of a pull (Check leaves it alone)
	pullFails    int    // consecutive pull failures
	restarts     int    // consecutive health failures that led to failing
	failedChecks int    // consecutive failed checks while running
	pullPending  bool   // a pull since the last Prepare has not yet succeeded
	warmed       bool   // WarmUp ran since the last start
	disabledDone bool   // rule 1 stop and disable ran
	logged       string
}

// NewReconciler returns a Reconciler for o.
func NewReconciler(o ReconcileOptions) *Reconciler {
	if o.Unit == "" {
		o.Unit = DefaultUnit
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logf == nil {
		o.Logf = log.Printf
	}
	return &Reconciler{o: o, kick: make(chan struct{}, 1)}
}

// Status returns the current status.
func (r *Reconciler) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := Status{State: r.state, Error: r.err, Since: r.since}
	if st.Error == "" && r.held != "" && (r.state == StateStarting || r.state == StateRunning) {
		st.Error = "upgrade waits: " + r.held
	}
	if r.state == StateFailing {
		st.NextTry = r.nextTry
	}
	return st
}

// Kick asks Run for a Step now. It never blocks.
func (r *Reconciler) Kick() {
	select {
	case r.kick <- struct{}{}:
	default:
	}
}

// Run calls Step at once, then every StepEvery and on Kick, and Check every
// CheckEvery, until ctx ends.
func (r *Reconciler) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Go(func() {
		t := time.NewTicker(CheckEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				r.Check(ctx)
			}
		}
	})
	t := time.NewTicker(StepEvery)
	defer t.Stop()
	for {
		r.Step(ctx)
		select {
		case <-ctx.Done():
			wg.Wait()
			return
		case <-t.C:
		case <-r.kick:
		}
	}
}

// setLocked changes state and error under r.mu and logs a change once.
func (r *Reconciler) setLocked(st State, errText string) {
	errText = foldError(errText)
	if st != r.state {
		r.since = r.o.Now()
	}
	r.state, r.err = st, errText
	if st == StateStarting {
		r.warmed = false
	}
	if st != StateFailing {
		r.nextTry = time.Time{}
		r.fromPull = false
	}
	r.gen++
	line := "memory engine: " + string(st)
	if errText != "" {
		line += ": " + errText
	}
	if line != r.logged {
		r.logged = line
		r.o.Logf("%s", line)
	}
}

func (r *Reconciler) set(st State, errText string) {
	r.mu.Lock()
	r.setLocked(st, errText)
	r.mu.Unlock()
}

// starting enters starting with the grace clock at now.
func (r *Reconciler) starting() {
	r.mu.Lock()
	r.held = ""
	r.graceAt = r.o.Now()
	r.setLocked(StateStarting, "")
	r.mu.Unlock()
}

func foldError(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxStatusError {
		s = s[:maxStatusError]
	}
	return s
}

func backoff(n int) time.Duration { return Backoffs[min(n, len(Backoffs)-1)] }

func (r *Reconciler) units(ctx context.Context, args ...string) (string, error) {
	out, err := r.o.Units(ctx, args...)
	if err != nil {
		switch args[0] {
		case "is-active", "is-enabled", "show-environment":
		default:
			r.o.Logf("memory engine: systemctl --user %s: %v", strings.Join(args, " "), err)
		}
	}
	return out, err
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return strings.TrimSpace(line)
}

// Step reconciles the unit and the engine (spec 14.3).
func (r *Reconciler) Step(ctx context.Context) {
	r.stepMu.Lock()
	defer r.stepMu.Unlock()
	o := r.o
	unit := o.Unit

	// Rule 1.
	if !o.Enabled {
		r.mu.Lock()
		first := !r.disabledDone
		r.disabledDone = true
		r.held = ""
		r.setLocked(StateDisabled, "")
		r.mu.Unlock()
		if first && o.UnitPath != "" {
			if _, err := os.Stat(o.UnitPath); err == nil {
				_, _ = r.units(ctx, "stop", unit)
				_, _ = r.units(ctx, "disable", unit)
			}
		}
		return
	}
	// Rules 2 and 3.
	if _, err := r.units(ctx, "show-environment"); err != nil {
		r.set(StateNoSystemd, err.Error())
		return
	}
	if err := o.Docker.Compose(ctx); err != nil {
		r.set(StateNoDocker, err.Error())
		return
	}
	// Rule 4.
	if err := r.ensureUnitFile(ctx); err != nil {
		r.set(StateWaiting, "unit file: "+err.Error())
		return
	}
	// Rule 5.
	if out, _ := r.units(ctx, "is-enabled", unit); firstLine(out) != "enabled" {
		_, _ = r.units(ctx, "enable", unit)
	}
	// Rule 6.
	eo, key := o.Engine()
	differs := r.differs(eo)
	out, _ := r.units(ctx, "is-active", unit)
	active := firstLine(out)
	up := active == "active" || active == "activating" || active == "reloading"

	r.mu.Lock()
	cur, nextTry := r.state, r.nextTry
	r.mu.Unlock()

	// Rule 7.
	if cur == StateFailing && o.Now().Before(nextTry) && (differs || !up) {
		return
	}
	// Rule 8.
	if !differs {
		if up {
			r.mu.Lock()
			r.held = ""
			switch r.state {
			case StateStarting, StateRunning, StateFailing:
			default:
				r.graceAt = o.Now()
				r.setLocked(StateStarting, "")
			}
			r.mu.Unlock()
			return
		}
		if reason := r.preflight(ctx); reason != "" {
			r.set(StateWaiting, reason)
			return
		}
		_, _ = r.units(ctx, "reset-failed", unit)
		_, _ = r.units(ctx, "start", unit)
		r.starting()
		return
	}
	// Rule 9.
	if reason := r.preflight(ctx); reason != "" {
		r.mu.Lock()
		if up && (r.state == StateStarting || r.state == StateRunning) {
			r.held = reason
		} else {
			r.held = ""
			r.setLocked(StateWaiting, reason)
		}
		r.mu.Unlock()
		return
	}
	if err := Prepare(eo, key); err != nil {
		r.failPull(err)
		return
	}
	r.mu.Lock()
	r.pullPending = true
	r.held = ""
	r.setLocked(StatePulling, "")
	r.mu.Unlock()
	if err := o.Docker.Pull(ctx, eo); err != nil {
		r.failPull(err)
		return
	}
	r.mu.Lock()
	r.pullPending = false
	r.pullFails = 0
	r.mu.Unlock()
	_, _ = r.units(ctx, "reset-failed", unit)
	if up {
		_, _ = r.units(ctx, "restart", unit)
	} else {
		_, _ = r.units(ctx, "start", unit)
	}
	r.starting()
}

func (r *Reconciler) failPull(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.held = ""
	r.setLocked(StateFailing, err.Error())
	r.fromPull = true
	r.nextTry = r.o.Now().Add(backoff(r.pullFails))
	r.pullFails++
}

// differs reports whether the engine needs an install or upgrade.
func (r *Reconciler) differs(o Options) bool {
	r.mu.Lock()
	pending := r.pullPending
	r.mu.Unlock()
	if pending {
		return true
	}
	want, err := Compose(o)
	if err != nil {
		return true
	}
	got, err := os.ReadFile(filepath.Join(o.Dir, ComposeFile)) //nolint:gosec // G304: the engine's own directory
	return err != nil || !bytes.Equal(got, want)
}

// ensureUnitFile writes the unit file when it is missing or differs, then
// runs daemon-reload.
func (r *Reconciler) ensureUnitFile(ctx context.Context) error {
	path := r.o.UnitPath
	if path == "" {
		return nil
	}
	if got, err := os.ReadFile(path); err == nil && bytes.Equal(got, r.o.UnitFile) {
		return nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // G301: systemd's user unit directory is world-readable
		return err
	}
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if _, err := f.Write(r.o.UnitFile); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil { //nolint:gosec // G302: a unit file is not secret
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	_, _ = r.units(ctx, "daemon-reload")
	return nil
}

// preflight returns why a start or upgrade must wait, or "".
func (r *Reconciler) preflight(ctx context.Context) string {
	if r.o.Gate != nil && !r.o.Gate() {
		return "pressure gate closed"
	}
	gib := func(n uint64) string { return fmt.Sprintf("%.1fG", float64(n)/(1<<30)) }
	if r.o.Host.MemAvailable != nil {
		n, err := r.o.Host.MemAvailable()
		if err != nil {
			return fmt.Sprintf("MemAvailable unknown below %s: %v", gib(MinMemAvailable), err)
		}
		if n < MinMemAvailable {
			return fmt.Sprintf("MemAvailable %s below %s", gib(n), gib(MinMemAvailable))
		}
	}
	if r.o.Host.DockerRootFree != nil {
		n, err := r.o.Host.DockerRootFree(ctx)
		if err != nil {
			return fmt.Sprintf("docker root free unknown below %s: %v", gib(MinDockerRootFree), err)
		}
		if n < MinDockerRootFree {
			return fmt.Sprintf("docker root free %s below %s", gib(n), gib(MinDockerRootFree))
		}
	}
	return ""
}

// Check watches a started engine's health (spec 14.4).
func (r *Reconciler) Check(ctx context.Context) {
	r.checkMu.Lock()
	defer r.checkMu.Unlock()
	r.mu.Lock()
	st, gen, fromPull := r.state, r.gen, r.fromPull
	r.mu.Unlock()
	switch st {
	case StateStarting, StateRunning:
	case StateFailing:
		if fromPull {
			return
		}
	default:
		return
	}
	herr := errors.New("memory engine health: no health check")
	if r.o.Health != nil {
		herr = r.o.Health(ctx)
	}

	r.mu.Lock()
	if r.gen != gen {
		r.mu.Unlock()
		return // a Step changed the state meanwhile
	}
	now := r.o.Now()
	if herr == nil {
		r.failedChecks, r.restarts = 0, 0
		r.setLocked(StateRunning, "")
		warm := r.o.WarmUp != nil && !r.warmed
		r.warmed = true
		r.mu.Unlock()
		if warm {
			go r.warm(ctx)
		}
		return
	}
	switch st {
	case StateStarting:
		if now.Sub(r.graceAt) >= StartGrace {
			r.failHealthLocked(herr)
		}
		r.mu.Unlock()
		return
	case StateFailing:
		if now.Before(r.nextTry) {
			r.mu.Unlock()
			return
		}
	}
	r.mu.Unlock()

	out, _ := r.units(ctx, "is-active", r.o.Unit)
	activating := firstLine(out) == "activating"

	r.mu.Lock()
	if r.gen != gen {
		r.mu.Unlock()
		return
	}
	if st == StateRunning {
		if !activating {
			r.failedChecks++
			if r.failedChecks >= FailedChecks {
				r.failHealthLocked(herr)
			}
		}
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	// Failing from health, past the backoff.
	if activating {
		return
	}
	_, _ = r.units(ctx, "reset-failed", r.o.Unit)
	_, _ = r.units(ctx, "restart", r.o.Unit)
	r.mu.Lock()
	if r.gen == gen {
		r.graceAt = r.o.Now()
		r.setLocked(StateStarting, "")
	}
	r.mu.Unlock()
}

func (r *Reconciler) failHealthLocked(err error) {
	r.failedChecks = 0
	r.setLocked(StateFailing, err.Error())
	r.nextTry = r.o.Now().Add(backoff(r.restarts))
	r.restarts++
}

// warm runs the warm-up seam under a 30s cap.
func (r *Reconciler) warm(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 30*time.Second)
	defer cancel()
	r.o.WarmUp(ctx)
}
