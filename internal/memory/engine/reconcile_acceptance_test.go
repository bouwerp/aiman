package engine

// Acceptance tests for A1. Do not edit.
//
// Contract: docs/specs/shared-memory.md section 14 (engine managed by serve).
// No Docker, no systemd, no network: every seam is a fake and the clock is
// fake.
//
// Contract assumed:
//
//	type State string // StateDisabled ... StateFailing, values as in 14.2
//	type Status struct { State State; Error string; Since, NextTry time.Time }
//	type Docker struct {
//	    Compose func(ctx context.Context) error                // docker compose version
//	    Pull    func(ctx context.Context, o Options) error     // docker compose ... pull
//	}
//	type Host struct {
//	    MemAvailable   func() (uint64, error)
//	    DockerRootFree func(ctx context.Context) (uint64, error)
//	}
//	type ReconcileOptions struct {
//	    Enabled  bool
//	    Engine   func() (Options, string)
//	    Unit     string // "" is "aiman-memory.service"
//	    UnitPath string
//	    UnitFile []byte
//	    Units    func(ctx context.Context, args ...string) (string, error)
//	    Docker   Docker
//	    Health   func(ctx context.Context) error
//	    Host     Host
//	    Gate     func() bool
//	    Now      func() time.Time
//	    Logf     func(format string, args ...any)
//	}
//	func NewReconciler(o ReconcileOptions) *Reconciler
//	func (r *Reconciler) Step(ctx context.Context)
//	func (r *Reconciler) Check(ctx context.Context)
//	func (r *Reconciler) Status() Status
//
// Run: go test ./internal/memory/engine -run 'TestReconcile|TestComposePullPolicy'

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const rcUnit = "aiman-memory.service"

var rcUnitFile = []byte("[Unit]\nDescription=Aiman memory\n\n[Service]\nExecStart=%h/.local/bin/aiman memory engine run\nRestart=on-failure\n\n[Install]\nWantedBy=default.target\n")

type rcFake struct {
	mu         sync.Mutex
	now        time.Time
	calls      []string
	noSystemd  error
	active     string
	enabled    string
	composeErr error
	pullErr    error
	onPull     func(o Options)
	pullOpts   []Options
	healthErr  error
	gate       bool
	mem, disk  uint64
}

func (f *rcFake) record(c string) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	f.mu.Unlock()
}

func (f *rcFake) units(_ context.Context, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join(args, " "))
	if len(args) == 0 {
		return "", errors.New("no args")
	}
	switch args[0] {
	case "show-environment":
		if f.noSystemd != nil {
			return "", f.noSystemd
		}
		return "PATH=/usr/bin\n", nil
	case "is-active":
		if f.active == "active" {
			return "active\n", nil
		}
		return f.active + "\n", errors.New("exit status 3")
	case "is-enabled":
		if f.enabled == "enabled" {
			return "enabled\n", nil
		}
		return f.enabled + "\n", errors.New("exit status 1")
	case "start", "restart":
		f.active = "active"
	case "stop":
		f.active = "inactive"
	case "enable":
		f.enabled = "enabled"
	case "disable":
		f.enabled = "disabled"
	}
	return "", nil
}

func (f *rcFake) pull(_ context.Context, o Options) error {
	f.mu.Lock()
	f.calls = append(f.calls, "<pull>")
	f.pullOpts = append(f.pullOpts, o)
	err, hook := f.pullErr, f.onPull
	f.mu.Unlock()
	if hook != nil {
		hook(o)
	}
	return err
}

func (f *rcFake) health(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "<health>")
	return f.healthErr
}

func (f *rcFake) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *rcFake) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	f.mu.Unlock()
}

func (f *rcFake) reset() {
	f.mu.Lock()
	f.calls = nil
	f.mu.Unlock()
}

func (f *rcFake) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *rcFake) index(c string) int {
	for i, got := range f.snapshot() {
		if got == c {
			return i
		}
	}
	return -1
}

func (f *rcFake) count(c string) int {
	n := 0
	for _, got := range f.snapshot() {
		if got == c {
			n++
		}
	}
	return n
}

// verbs lists the systemctl verbs called, in order.
func (f *rcFake) verbs() []string {
	var out []string
	for _, c := range f.snapshot() {
		if !strings.HasPrefix(c, "<") {
			out = append(out, strings.Fields(c)[0])
		}
	}
	return out
}

func (f *rcFake) hasVerb(v string) bool {
	for _, got := range f.verbs() {
		if got == v {
			return true
		}
	}
	return false
}

type rcRig struct {
	r    *Reconciler
	f    *rcFake
	o    Options
	path string // unit file path
}

func newRCRig(t *testing.T, enabled bool) *rcRig {
	t.Helper()
	f := &rcFake{
		now:     time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC),
		active:  "inactive",
		enabled: "disabled",
		gate:    true,
		mem:     16 << 30,
		disk:    100 << 30,
	}
	o := Options{Dir: memDir(t), Project: "aiman-memory-rc", Port: 18997, LLMProvider: "none"}
	path := filepath.Join(t.TempDir(), "systemd", "user", rcUnit)
	r := NewReconciler(ReconcileOptions{
		Enabled:  enabled,
		Engine:   func() (Options, string) { return o, "" },
		UnitPath: path,
		UnitFile: rcUnitFile,
		Units:    f.units,
		Docker: Docker{
			Compose: func(context.Context) error {
				f.record("<compose-version>")
				f.mu.Lock()
				defer f.mu.Unlock()
				return f.composeErr
			},
			Pull: f.pull,
		},
		Health: f.health,
		Host: Host{
			MemAvailable: func() (uint64, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				return f.mem, nil
			},
			DockerRootFree: func(context.Context) (uint64, error) {
				f.mu.Lock()
				defer f.mu.Unlock()
				return f.disk, nil
			},
		},
		Gate: func() bool {
			f.mu.Lock()
			defer f.mu.Unlock()
			return f.gate
		},
		Now:  f.clock,
		Logf: func(string, ...any) {},
	})
	return &rcRig{r: r, f: f, o: o, path: path}
}

func (g *rcRig) step(t *testing.T) {
	t.Helper()
	g.r.Step(context.Background())
}

func (g *rcRig) check(t *testing.T) {
	t.Helper()
	g.r.Check(context.Background())
}

func (g *rcRig) wantState(t *testing.T, want State) Status {
	t.Helper()
	st := g.r.Status()
	if st.State != want {
		t.Fatalf("state %q (error %q), want %q; calls %v", st.State, st.Error, want, g.f.snapshot())
	}
	return st
}

// running installs the engine and passes one health check.
func (g *rcRig) running(t *testing.T) {
	t.Helper()
	g.step(t)
	g.wantState(t, StateStarting)
	g.check(t)
	g.wantState(t, StateRunning)
	g.f.reset()
}

// writeCompose puts this binary's compose file on disk, as an install does.
func (g *rcRig) writeCompose(t *testing.T) {
	t.Helper()
	if err := Prepare(g.o, ""); err != nil {
		t.Fatal(err)
	}
}

func noForbidden(t *testing.T, f *rcFake) {
	t.Helper()
	for _, c := range f.snapshot() {
		if strings.HasPrefix(c, "stop") || strings.HasPrefix(c, "kill") || strings.Contains(c, "--now") {
			t.Errorf("forbidden systemctl call %q; calls %v", c, f.snapshot())
		}
	}
}

func TestReconcileStateNames(t *testing.T) {
	for st, want := range map[State]string{
		StateDisabled: "disabled", StateNoSystemd: "no_systemd", StateNoDocker: "no_docker",
		StateWaiting: "waiting", StatePulling: "pulling", StateStarting: "starting",
		StateRunning: "running", StateFailing: "failing",
	} {
		if string(st) != want {
			t.Errorf("state %q, want %q", st, want)
		}
	}
}

func TestReconcileInstall(t *testing.T) {
	g := newRCRig(t, true)
	var sawPulling, composeOnDisk bool
	g.f.onPull = func(o Options) {
		sawPulling = g.r.Status().State == StatePulling
		want, err := Compose(g.o)
		if err != nil {
			t.Error(err)
			return
		}
		got, err := os.ReadFile(filepath.Join(o.Dir, ComposeFile))
		composeOnDisk = err == nil && string(got) == string(want)
	}
	g.step(t)
	g.wantState(t, StateStarting)

	b, err := os.ReadFile(g.path)
	if err != nil || string(b) != string(rcUnitFile) {
		t.Fatalf("unit file %q (%v), want the given bytes", b, err)
	}
	if fi, err := os.Stat(g.path); err == nil && fi.Mode().Perm() != 0o644 {
		t.Errorf("unit file mode %v, want 0644", fi.Mode().Perm())
	}
	if !sawPulling {
		t.Error("state during pull was not pulling")
	}
	if !composeOnDisk {
		t.Error("compose.yaml on disk during pull is not Compose(o): Prepare must run before pull")
	}
	if len(g.f.pullOpts) != 1 || g.f.pullOpts[0].Dir != g.o.Dir || g.f.pullOpts[0].Project != g.o.Project {
		t.Errorf("pull options %+v, want the engine's", g.f.pullOpts)
	}
	order := []string{"show-environment", "daemon-reload", "enable " + rcUnit, "<pull>", "reset-failed " + rcUnit, "start " + rcUnit}
	last := -1
	for _, c := range order {
		i := g.f.index(c)
		if i < 0 {
			t.Fatalf("no %q call; calls %v", c, g.f.snapshot())
		}
		if i < last {
			t.Fatalf("%q out of order; calls %v", c, g.f.snapshot())
		}
		last = i
	}
	if g.f.hasVerb("restart") {
		t.Errorf("install restarted the unit: %v", g.f.snapshot())
	}
	noForbidden(t, g.f)
}

func TestReconcilePullRunsOutsideCheck(t *testing.T) {
	g := newRCRig(t, true)
	done := make(chan struct{})
	g.f.onPull = func(Options) {
		go func() {
			g.r.Check(context.Background())
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Check blocked behind a pull in progress")
		}
	}
	g.step(t)
	if n := g.f.count("<health>"); n != 0 {
		t.Errorf("Check during a pull asked health %d times", n)
	}
	if g.f.hasVerb("restart") {
		t.Errorf("Check during a pull restarted: %v", g.f.snapshot())
	}
}

func TestReconcileUnitFileWrittenOnlyWhenChanged(t *testing.T) {
	g := newRCRig(t, true)
	g.running(t)

	g.step(t)
	if g.f.hasVerb("daemon-reload") || g.f.count("<pull>") != 0 {
		t.Errorf("unchanged step reloaded or pulled: %v", g.f.snapshot())
	}
	if g.f.hasVerb("start") || g.f.hasVerb("restart") || g.f.hasVerb("enable") {
		t.Errorf("unchanged step touched a running, enabled unit: %v", g.f.snapshot())
	}
	g.wantState(t, StateRunning)

	g.f.reset()
	if err := os.WriteFile(g.path, []byte("[Unit]\nDescription=old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g.step(t)
	if b, _ := os.ReadFile(g.path); string(b) != string(rcUnitFile) {
		t.Errorf("changed unit file not rewritten: %q", b)
	}
	if g.f.count("daemon-reload") != 1 {
		t.Errorf("daemon-reload count %d, want 1: %v", g.f.count("daemon-reload"), g.f.snapshot())
	}
	if g.f.hasVerb("start") || g.f.hasVerb("restart") {
		t.Errorf("a unit file change restarted a running engine: %v", g.f.snapshot())
	}
	noForbidden(t, g.f)
	g.wantState(t, StateRunning)
}

func TestReconcileEnablesWithoutStop(t *testing.T) {
	g := newRCRig(t, true)
	g.running(t)
	g.f.enabled = "disabled"
	g.step(t)
	if g.f.count("enable "+rcUnit) != 1 {
		t.Errorf("disabled unit not enabled: %v", g.f.snapshot())
	}
	noForbidden(t, g.f)
	if g.f.hasVerb("restart") || g.f.hasVerb("start") {
		t.Errorf("enable restarted a running engine: %v", g.f.snapshot())
	}
}

func TestReconcileStartsOnlyWhenInactive(t *testing.T) {
	g := newRCRig(t, true)
	g.writeCompose(t)
	g.f.active = "active"
	g.step(t)
	if g.f.hasVerb("start") || g.f.hasVerb("restart") || g.f.count("<pull>") != 0 {
		t.Errorf("active unit with an unchanged compose file was touched: %v", g.f.snapshot())
	}
	g.wantState(t, StateStarting)
	g.check(t)
	g.wantState(t, StateRunning)

	g.f.reset()
	g.f.active = "failed"
	g.step(t)
	g.wantState(t, StateStarting)
	if g.f.count("<pull>") != 0 {
		t.Errorf("start of an unchanged engine pulled: %v", g.f.snapshot())
	}
	rf, st := g.f.index("reset-failed "+rcUnit), g.f.index("start "+rcUnit)
	if rf < 0 || st < 0 || rf > st {
		t.Errorf("want reset-failed then start; calls %v", g.f.snapshot())
	}
	if g.f.hasVerb("restart") {
		t.Errorf("inactive unit restarted instead of started: %v", g.f.snapshot())
	}
}

func TestReconcileUpgradePullsThenRestarts(t *testing.T) {
	g := newRCRig(t, true)
	g.running(t)
	if err := os.WriteFile(filepath.Join(g.o.Dir, ComposeFile), []byte("name: old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	g.step(t)
	g.wantState(t, StateStarting)
	p, rf, rs := g.f.index("<pull>"), g.f.index("reset-failed "+rcUnit), g.f.index("restart "+rcUnit)
	if p < 0 || rf < 0 || rs < 0 || p > rf || rf > rs {
		t.Fatalf("want pull, reset-failed, restart in order; calls %v", g.f.snapshot())
	}
	if g.f.hasVerb("start") {
		t.Errorf("upgrade of an active unit used start: %v", g.f.snapshot())
	}
	noForbidden(t, g.f)
	want, _ := Compose(g.o)
	if got, _ := os.ReadFile(filepath.Join(g.o.Dir, ComposeFile)); string(got) != string(want) {
		t.Error("compose.yaml after the upgrade is not this binary's Compose(o)")
	}
}

func TestReconcilePullFailureBacksOff(t *testing.T) {
	g := newRCRig(t, true)
	g.f.pullErr = errors.New("docker compose pull: exit status 1: manifest unknown")
	g.step(t)
	st := g.wantState(t, StateFailing)
	if !strings.Contains(st.Error, "manifest unknown") {
		t.Errorf("error %q does not carry compose's message", st.Error)
	}
	if g.f.hasVerb("start") || g.f.hasVerb("restart") {
		t.Fatalf("failed pull started the unit: %v", g.f.snapshot())
	}

	pulls := func() int { return g.f.count("<pull>") }
	for i, wait := range []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, 15 * time.Minute} {
		before := pulls()
		g.f.advance(wait - time.Second)
		g.step(t)
		g.check(t)
		if pulls() != before {
			t.Fatalf("retry %d: pulled before the %v backoff ended", i+1, wait)
		}
		if n := g.f.count("<health>"); n != 0 {
			t.Fatalf("health asked while the pull is failing: %v", g.f.snapshot())
		}
		g.f.advance(time.Second)
		g.step(t)
		if pulls() != before+1 {
			t.Fatalf("retry %d: no pull after the %v backoff", i+1, wait)
		}
		g.wantState(t, StateFailing)
	}

	g.f.pullErr = nil
	g.f.advance(15 * time.Minute)
	g.step(t)
	g.wantState(t, StateStarting)
	if g.f.count("start "+rcUnit) != 1 {
		t.Errorf("successful retry did not start the unit: %v", g.f.snapshot())
	}
}

func TestReconcileGateAndPreflight(t *testing.T) {
	t.Run("gate closed on install", func(t *testing.T) {
		g := newRCRig(t, true)
		g.f.gate = false
		g.step(t)
		st := g.wantState(t, StateWaiting)
		if !strings.Contains(st.Error, "pressure gate") {
			t.Errorf("waiting reason %q does not name the pressure gate", st.Error)
		}
		if g.f.count("<pull>") != 0 || g.f.hasVerb("start") || g.f.hasVerb("restart") {
			t.Errorf("closed gate pulled or started: %v", g.f.snapshot())
		}
		g.check(t)
		if g.f.count("<health>") != 0 {
			t.Error("Check asked health while waiting")
		}
		g.f.gate = true
		g.step(t)
		g.wantState(t, StateStarting)
		if g.f.count("<pull>") != 1 {
			t.Errorf("open gate did not pull: %v", g.f.snapshot())
		}
	})
	t.Run("low MemAvailable", func(t *testing.T) {
		g := newRCRig(t, true)
		g.f.mem = 3 << 30
		g.step(t)
		st := g.wantState(t, StateWaiting)
		if !strings.Contains(st.Error, "MemAvailable") {
			t.Errorf("waiting reason %q does not name MemAvailable", st.Error)
		}
		if g.f.count("<pull>") != 0 {
			t.Error("pulled with too little memory")
		}
		g.f.mem = 4 << 30
		g.step(t)
		g.wantState(t, StateStarting)
	})
	t.Run("low docker root space", func(t *testing.T) {
		g := newRCRig(t, true)
		g.f.disk = 5 << 30
		g.step(t)
		st := g.wantState(t, StateWaiting)
		if !strings.Contains(st.Error, "docker root") {
			t.Errorf("waiting reason %q does not name the docker root", st.Error)
		}
		if g.f.count("<pull>") != 0 {
			t.Error("pulled with too little disk")
		}
		g.f.disk = 8 << 30
		g.step(t)
		g.wantState(t, StateStarting)
	})
	t.Run("gate closed on plain start", func(t *testing.T) {
		g := newRCRig(t, true)
		g.writeCompose(t)
		g.f.gate = false
		g.step(t)
		g.wantState(t, StateWaiting)
		if g.f.hasVerb("start") || g.f.hasVerb("restart") {
			t.Errorf("closed gate started the unit: %v", g.f.snapshot())
		}
	})
	t.Run("gate closed on upgrade", func(t *testing.T) {
		g := newRCRig(t, true)
		g.running(t)
		if err := os.WriteFile(filepath.Join(g.o.Dir, ComposeFile), []byte("name: old\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		g.f.gate = false
		g.step(t)
		st := g.wantState(t, StateRunning)
		if !strings.Contains(st.Error, "pressure gate") {
			t.Errorf("held upgrade reason %q does not name the pressure gate", st.Error)
		}
		if g.f.count("<pull>") != 0 || g.f.hasVerb("restart") {
			t.Errorf("closed gate upgraded: %v", g.f.snapshot())
		}
		g.check(t)
		g.wantState(t, StateRunning)
		g.f.gate = true
		g.step(t)
		g.wantState(t, StateStarting)
		if g.f.count("<pull>") != 1 || g.f.count("restart "+rcUnit) != 1 {
			t.Errorf("open gate did not upgrade: %v", g.f.snapshot())
		}
	})
}

func TestReconcileStartingGrace(t *testing.T) {
	g := newRCRig(t, true)
	g.step(t)
	g.f.reset()
	g.f.healthErr = errors.New("memory engine health: status 503")

	for _, at := range []time.Duration{30 * time.Second, 5 * time.Minute, 10*time.Minute - time.Second} {
		g.f.advance(at - (g.f.clock().Sub(time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC))))
		g.check(t)
		g.wantState(t, StateStarting)
	}
	if g.f.hasVerb("restart") || g.f.hasVerb("reset-failed") {
		t.Fatalf("restart inside the 10m start grace: %v", g.f.snapshot())
	}
	g.f.advance(time.Second) // 10m after start
	g.check(t)
	st := g.wantState(t, StateFailing)
	if !strings.Contains(st.Error, "503") {
		t.Errorf("failing error %q does not carry the health error", st.Error)
	}
	if g.f.hasVerb("restart") {
		t.Fatal("restart at once; want it after the 1m backoff")
	}

	g.f.advance(time.Minute - time.Second)
	g.check(t)
	if g.f.hasVerb("restart") {
		t.Fatal("restart before the 1m backoff ended")
	}
	g.f.advance(time.Second)
	g.check(t)
	g.wantState(t, StateStarting)
	rf, rs := g.f.index("reset-failed "+rcUnit), g.f.index("restart "+rcUnit)
	if rf < 0 || rs < 0 || rf > rs {
		t.Fatalf("want reset-failed then restart; calls %v", g.f.snapshot())
	}

	// The second failure backs off 5m.
	g.f.reset()
	g.f.advance(10 * time.Minute)
	g.check(t)
	g.wantState(t, StateFailing)
	g.f.advance(5*time.Minute - time.Second)
	g.check(t)
	if g.f.hasVerb("restart") {
		t.Fatal("second restart before the 5m backoff ended")
	}
	g.f.advance(time.Second)
	g.check(t)
	if g.f.count("restart "+rcUnit) != 1 {
		t.Fatalf("no restart after the 5m backoff: %v", g.f.snapshot())
	}

	g.f.healthErr = nil
	g.check(t)
	st = g.wantState(t, StateRunning)
	if st.Error != "" {
		t.Errorf("running carries error %q", st.Error)
	}
	noForbidden(t, g.f)
}

func TestReconcileRunningHealthRestart(t *testing.T) {
	g := newRCRig(t, true)
	g.running(t)
	g.check(t)
	for _, c := range g.f.snapshot() {
		if c != "<health>" {
			t.Fatalf("healthy check made call %q", c)
		}
	}
	g.f.gate = false // a health restart does not wait for the gate
	g.f.healthErr = errors.New("memory engine health: connection refused")

	g.check(t)
	g.check(t)
	g.wantState(t, StateRunning)
	g.check(t)
	g.wantState(t, StateFailing)
	if g.f.hasVerb("restart") {
		t.Fatal("restart at the third failure; want it after the 1m backoff")
	}
	g.f.advance(time.Minute)
	g.check(t)
	g.wantState(t, StateStarting)
	rf, rs := g.f.index("reset-failed "+rcUnit), g.f.index("restart "+rcUnit)
	if rf < 0 || rs < 0 || rf > rs {
		t.Fatalf("want reset-failed then restart while the gate is closed; calls %v", g.f.snapshot())
	}
	noForbidden(t, g.f)

	g.f.healthErr = nil
	g.check(t)
	g.wantState(t, StateRunning)
}

func TestReconcileActivatingIsNotCounted(t *testing.T) {
	g := newRCRig(t, true)
	g.running(t)
	g.f.active = "activating"
	g.f.healthErr = errors.New("memory engine health: connection refused")
	for range 6 {
		g.check(t)
		g.f.advance(30 * time.Second)
	}
	g.wantState(t, StateRunning)
	if g.f.hasVerb("restart") || g.f.hasVerb("reset-failed") {
		t.Fatalf("restart while systemd restarts the unit: %v", g.f.snapshot())
	}
	g.f.active = "active"
	g.check(t)
	g.check(t)
	g.check(t)
	g.wantState(t, StateFailing)
}

func TestReconcileDisabled(t *testing.T) {
	t.Run("unit installed", func(t *testing.T) {
		g := newRCRig(t, false)
		if err := os.MkdirAll(filepath.Dir(g.path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(g.path, []byte("[Unit]\nDescription=old\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		g.f.active, g.f.enabled = "active", "enabled"
		g.step(t)
		g.wantState(t, StateDisabled)
		if g.f.count("stop "+rcUnit) != 1 || g.f.count("disable "+rcUnit) != 1 {
			t.Errorf("want stop and disable; calls %v", g.f.snapshot())
		}
		for _, v := range []string{"enable", "start", "restart", "daemon-reload", "reset-failed"} {
			if g.f.hasVerb(v) {
				t.Errorf("disabled engine got %q: %v", v, g.f.snapshot())
			}
		}
		for _, c := range []string{"<pull>", "<compose-version>", "<health>"} {
			if g.f.count(c) != 0 {
				t.Errorf("disabled engine called %s", c)
			}
		}
		if b, _ := os.ReadFile(g.path); string(b) != "[Unit]\nDescription=old\n" {
			t.Error("disabled engine rewrote the unit file")
		}
		g.f.reset()
		g.check(t)
		if len(g.f.snapshot()) != 0 {
			t.Errorf("Check on a disabled engine made calls %v", g.f.snapshot())
		}
	})
	t.Run("no unit", func(t *testing.T) {
		g := newRCRig(t, false)
		g.step(t)
		g.wantState(t, StateDisabled)
		if len(g.f.snapshot()) != 0 {
			t.Errorf("disabled engine with no unit made calls %v", g.f.snapshot())
		}
		if _, err := os.Stat(g.path); !errors.Is(err, os.ErrNotExist) {
			t.Error("disabled engine wrote a unit file")
		}
	})
}

func TestReconcileNoSystemd(t *testing.T) {
	g := newRCRig(t, true)
	g.f.noSystemd = errors.New("Failed to connect to bus: No medium found")
	g.step(t)
	g.wantState(t, StateNoSystemd)
	if got := g.f.snapshot(); len(got) != 1 || got[0] != "show-environment" {
		t.Errorf("no user systemd: calls %v, want only show-environment", got)
	}
	if _, err := os.Stat(g.path); !errors.Is(err, os.ErrNotExist) {
		t.Error("unit file written without user systemd")
	}
	g.f.reset()
	g.check(t)
	if len(g.f.snapshot()) != 0 {
		t.Errorf("Check without user systemd made calls %v", g.f.snapshot())
	}
}

func TestReconcileNoDocker(t *testing.T) {
	g := newRCRig(t, true)
	g.f.composeErr = errors.New("docker: 'compose' is not a docker command")
	g.step(t)
	st := g.wantState(t, StateNoDocker)
	if !strings.Contains(st.Error, "not a docker command") {
		t.Errorf("no_docker error %q does not carry the probe's message", st.Error)
	}
	if _, err := os.Stat(g.path); !errors.Is(err, os.ErrNotExist) {
		t.Error("unit file written without docker compose")
	}
	for _, v := range []string{"daemon-reload", "enable", "start", "restart"} {
		if g.f.hasVerb(v) {
			t.Errorf("no_docker called %q: %v", v, g.f.snapshot())
		}
	}
	g.f.reset()
	g.check(t)
	if len(g.f.snapshot()) != 0 {
		t.Errorf("Check without docker made calls %v", g.f.snapshot())
	}

	g.f.composeErr = nil
	g.step(t)
	g.wantState(t, StateStarting)
}

func TestComposePullPolicyMissing(t *testing.T) {
	b, err := Compose(Options{Dir: memDir(t)})
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Services map[string]map[string]any `yaml:"services"`
	}
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Services) == 0 {
		t.Fatal("no services")
	}
	for name, s := range doc.Services {
		if s["pull_policy"] != "missing" {
			t.Errorf("service %s pull_policy %v, want missing", name, s["pull_policy"])
		}
	}
}
