// Acceptance tests for the agent-install design (piece I2). Do not edit.

package agentupdate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// autoClock is a settable clock for retry and window tests.
type autoClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *autoClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *autoClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// autoMgr is instManager with an install list, a settable clock (noon local,
// outside the 03:00-06:00 window) and serve's version set.
func autoMgr(t *testing.T, h *instHost, mode string, install []string, explicit bool, hold ...string) (*Manager, *instRecord, *autoClock) {
	t.Helper()
	m, rec := instManager(t, h, mode, hold...)
	m.Policy.Install = install
	m.Policy.InstallExplicit = explicit
	m.Version = "v0.86.0"
	clk := &autoClock{t: time.Date(2026, 12, 7, 12, 0, 0, 0, time.Local)}
	m.Now = clk.now
	return m, rec, clk
}

// installAgents names the agents whose install commands ran.
func installAgents(ran [][]string) []string {
	var out []string
	add := func(a string) {
		if !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	for _, argv := range ran {
		c := Command{Argv: argv}
		switch {
		case isShellC(c) && strings.Contains(argv[2], "astral.sh"),
			filepath.Base(argv[0]) == "uv" && slices.Contains(argv, "freehand-ai"):
			add("freehand")
		case filepath.Base(argv[0]) == "npm":
			for _, e := range Catalog() {
				if e.Package != "" && slices.Contains(argv, e.Package+"@latest") {
					add(e.Agent)
				}
			}
		}
	}
	return out
}

func autoDue(t *testing.T, m *Manager) {
	t.Helper()
	m.InstallDue(context.Background())
	m.Wait()
}

func loadAutoState(t *testing.T, m *Manager) *State {
	t.Helper()
	st, err := LoadState(m.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func TestAutoInstallConstants(t *testing.T) {
	if AutoInstallRetry != 24*time.Hour {
		t.Fatalf("AutoInstallRetry = %v", AutoInstallRetry)
	}
	if AutoInstallMaxTries != 3 {
		t.Fatalf("AutoInstallMaxTries = %d", AutoInstallMaxTries)
	}
}

func TestAutoInstallMissingListedAgent(t *testing.T) {
	h := newInstHost()
	m, rec, _ := autoMgr(t, h, "auto", []string{"freehand"}, false)
	autoDue(t, m)
	ran := h.installs()
	if got := installAgents(ran); !slices.Equal(got, []string{"freehand"}) {
		t.Fatalf("ran %q, want freehand's install", ran)
	}
	if !slices.ContainsFunc(ran, func(a []string) bool {
		return filepath.Base(a[0]) == "uv" && slices.Equal(a[1:], []string{"tool", "install", "--python", "3.12", "freehand-ai"})
	}) {
		t.Fatalf("ran %q, want uv tool install --python 3.12 freehand-ai", ran)
	}
	if row := instStatus(t, m, "freehand"); row.Status == StatusNotInstalled || row.Installed != "0.1.1" {
		t.Fatalf("after auto install %+v", row)
	}
	applied, hooks, _ := rec.snapshot()
	if len(applied) != 1 || !applied[0].Install || !applied[0].OK || applied[0].Agent != "freehand" {
		t.Fatalf("applied %+v, want one Install applied for freehand", applied)
	}
	if !slices.Equal(hooks, []string{"freehand"}) {
		t.Fatalf("AfterUpdate %v", hooks)
	}
}

func TestAutoInstallIgnoresWindow(t *testing.T) {
	h := newInstHost()
	m, _, clk := autoMgr(t, h, "auto", []string{"freehand"}, false)
	if m.Policy.Window.Contains(clk.now()) {
		t.Fatal("test clock should be outside the window")
	}
	autoDue(t, m)
	if got := installAgents(h.installs()); !slices.Equal(got, []string{"freehand"}) {
		t.Fatalf("outside the window installed %v, want freehand", got)
	}
}

func TestAutoInstallSweepInstalls(t *testing.T) {
	h := newInstHost()
	m, _, _ := autoMgr(t, h, "auto", []string{"freehand"}, false)
	m.Sweep(context.Background())
	m.Wait()
	if got := installAgents(h.installs()); !slices.Equal(got, []string{"freehand"}) {
		t.Fatalf("Sweep in auto mode installed %v, want freehand", got)
	}
}

func TestAutoInstallSkipped(t *testing.T) {
	cases := []struct {
		name  string
		mode  string
		hold  []string
		setup func(h *instHost, m *Manager)
	}{
		{name: "notify", mode: "notify"},
		{name: "off", mode: "off"},
		{name: "held", mode: "auto", hold: []string{"freehand"}},
		{name: "pressure", mode: "auto", setup: func(_ *instHost, m *Manager) {
			m.PressureOpen = func() bool { return false }
		}},
		{name: "installed", mode: "auto", setup: func(h *instHost, _ *Manager) {
			h.installed["freehand"] = "0.1.1"
			h.paths["freehand"] = "/home/u/.local/share/uv/tools/freehand-ai/bin/freehand"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newInstHost()
			m, rec, _ := autoMgr(t, h, tc.mode, []string{"freehand"}, true, tc.hold...)
			if tc.setup != nil {
				tc.setup(h, m)
			}
			autoDue(t, m)
			if ran := h.installs(); len(ran) != 0 {
				t.Fatalf("ran %q", ran)
			}
			if applied, _, _ := rec.snapshot(); len(applied) != 0 {
				t.Fatalf("applied %+v", applied)
			}
			if st := loadAutoState(t, m); len(st.InstallFailed) != 0 {
				t.Fatalf("InstallFailed %+v", st.InstallFailed)
			}
		})
	}
}

func TestAutoInstallPressureOpenRuns(t *testing.T) {
	h := newInstHost()
	m, _, _ := autoMgr(t, h, "auto", []string{"freehand"}, false)
	m.PressureOpen = func() bool { return true }
	autoDue(t, m)
	if got := installAgents(h.installs()); !slices.Equal(got, []string{"freehand"}) {
		t.Fatalf("installed %v, want freehand", got)
	}
}

// waitStarted waits for the first blocked install command, releasing the
// block on failure.
func waitStarted(t *testing.T, h *instHost) {
	t.Helper()
	select {
	case <-h.started:
	case <-time.After(10 * time.Second):
		close(h.block)
		t.Fatal("install command never started")
	}
}

func TestAutoInstallSkippedWhileInstallRunning(t *testing.T) {
	for _, running := range []string{"freehand", "deepcode"} {
		t.Run(running, func(t *testing.T) {
			h := newInstHost()
			h.block = make(chan struct{})
			m, _, _ := autoMgr(t, h, "auto", []string{"freehand"}, false)
			out, err := m.Install(context.Background(), running)
			if err != nil || !out.Accepted {
				close(h.block)
				t.Fatalf("manual install %+v %v", out, err)
			}
			waitStarted(t, h)
			m.InstallDue(context.Background())
			close(h.block)
			m.Wait()
			if got := installAgents(h.installs()); !slices.Equal(got, []string{running}) {
				t.Fatalf("installs %v, want only the running %s", got, running)
			}
			want := 1 // deepcode: one npm install
			if running == "freehand" {
				want = 2 // the uv bootstrap and uv tool install, once
			}
			if n := len(h.installs()); n != want {
				t.Fatalf("ran %q, want %d commands", h.installs(), want)
			}
		})
	}
}

func TestAutoInstallSkippedWhileUpdateRunning(t *testing.T) {
	h := newInstHost()
	m, _, _ := autoMgr(t, h, "auto", []string{"freehand"}, false)
	m.mu.Lock()
	m.loadLocked()
	m.updating["claude"] = true
	m.mu.Unlock()
	m.InstallDue(context.Background())
	m.mu.Lock()
	delete(m.updating, "claude")
	m.mu.Unlock()
	m.Wait()
	if ran := h.installs(); len(ran) != 0 {
		t.Fatalf("installed while an update ran: %q", ran)
	}
}

func TestAutoInstallAtMostOnePerCall(t *testing.T) {
	h := newInstHost()
	m, _, _ := autoMgr(t, h, "auto", []string{"freehand", "deepcode"}, true)
	autoDue(t, m)
	first := installAgents(h.installs())
	if len(first) != 1 {
		t.Fatalf("one InstallDue installed %v, want exactly one agent", first)
	}
	autoDue(t, m)
	both := installAgents(h.installs())
	slices.Sort(both)
	if !slices.Equal(both, []string{"deepcode", "freehand"}) {
		t.Fatalf("two InstallDue calls installed %v, want both", both)
	}
}

func TestAutoInstallDoesNotWait(t *testing.T) {
	h := newInstHost()
	h.block = make(chan struct{})
	m, _, _ := autoMgr(t, h, "auto", []string{"freehand"}, false)
	done := make(chan struct{})
	go func() {
		m.InstallDue(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		close(h.block)
		m.Wait()
		t.Fatal("InstallDue waited for the install to finish")
	}
	waitStarted(t, h)
	if m.InstallsRunning() != 1 || m.Updating() != 1 {
		close(h.block)
		m.Wait()
		t.Fatalf("while installing: InstallsRunning %d Updating %d, want 1 1", m.InstallsRunning(), m.Updating())
	}
	if row := instStatus(t, m, "freehand"); row.Status != StatusUpdating {
		close(h.block)
		m.Wait()
		t.Fatalf("while installing %+v", row)
	}
	close(h.block)
	m.Wait()
	if m.InstallsRunning() != 0 {
		t.Fatalf("after install InstallsRunning = %d", m.InstallsRunning())
	}
}

func TestAutoInstallsRunningCountsOnlyInstalls(t *testing.T) {
	if got := (*Manager)(nil).InstallsRunning(); got != 0 {
		t.Fatalf("nil InstallsRunning = %d", got)
	}
	m := &Manager{}
	if got := m.InstallsRunning(); got != 0 {
		t.Fatalf("fresh InstallsRunning = %d", got)
	}
	m.updating = map[string]bool{"claude": true}
	if got := m.InstallsRunning(); got != 0 {
		t.Fatalf("an update counted as an install: InstallsRunning = %d", got)
	}
}

func assertFailure(t *testing.T, m *Manager, count int, at time.Time, version string) {
	t.Helper()
	st := loadAutoState(t, m)
	f, ok := st.InstallFailed["freehand"]
	if !ok {
		t.Fatalf("no InstallFailed entry: %+v", st.InstallFailed)
	}
	if f.Count != count || !f.At.Equal(at) || f.AimanVersion != version || f.Reason == "" {
		t.Fatalf("InstallFailed %+v, want count %d at %v version %s with a reason", f, count, at, version)
	}
}

func TestAutoInstallRetryAndCap(t *testing.T) {
	h := newInstHost()
	h.fail = "curl: (6) could not resolve host\n"
	m, rec, clk := autoMgr(t, h, "auto", []string{"freehand"}, false)
	runs := func() int { return len(h.installs()) }

	autoDue(t, m)
	if runs() == 0 {
		t.Fatal("first InstallDue ran nothing")
	}
	assertFailure(t, m, 1, clk.now(), "v0.86.0")
	if row := instStatus(t, m, "freehand"); row.Status != StatusNotInstalled || row.Reason == "" {
		t.Fatalf("after failed auto install %+v", row)
	}
	applied, _, _ := rec.snapshot()
	if len(applied) != 1 || !applied[0].Install || applied[0].OK {
		t.Fatalf("applied %+v", applied)
	}

	n := runs()
	clk.add(23 * time.Hour)
	autoDue(t, m)
	if runs() != n {
		t.Fatalf("retried before %v: ran %q", AutoInstallRetry, h.installs())
	}

	clk.add(time.Hour + time.Minute) // 24h01m after the first failure
	autoDue(t, m)
	if runs() == n {
		t.Fatal("no retry after 24 hours")
	}
	assertFailure(t, m, 2, clk.now(), "v0.86.0")

	clk.add(AutoInstallRetry + time.Minute)
	n = runs()
	autoDue(t, m)
	if runs() == n {
		t.Fatal("no third try")
	}
	assertFailure(t, m, 3, clk.now(), "v0.86.0")
	capAt := clk.now()

	for i := 0; i < 2; i++ {
		clk.add(AutoInstallRetry + time.Minute)
		n = runs()
		autoDue(t, m)
		if runs() != n {
			t.Fatalf("tried again after %d failures", AutoInstallMaxTries)
		}
	}
	assertFailure(t, m, 3, capAt, "v0.86.0")

	m.Version = "v0.87.0"
	n = runs()
	autoDue(t, m)
	if runs() == n {
		t.Fatal("a new aiman version did not try again")
	}
	assertFailure(t, m, 1, clk.now(), "v0.87.0")
}

func TestAutoInstallSuccessClearsFailure(t *testing.T) {
	h := newInstHost()
	h.fail = "network down\n"
	m, _, clk := autoMgr(t, h, "auto", []string{"freehand"}, false)
	autoDue(t, m)
	assertFailure(t, m, 1, clk.now(), "v0.86.0")
	h.mu.Lock()
	h.fail = ""
	h.mu.Unlock()
	clk.add(AutoInstallRetry + time.Minute)
	autoDue(t, m)
	if st := loadAutoState(t, m); len(st.InstallFailed) != 0 {
		t.Fatalf("success left InstallFailed %+v", st.InstallFailed)
	}
	if row := instStatus(t, m, "freehand"); row.Installed != "0.1.1" {
		t.Fatalf("after install %+v", row)
	}
}

func TestAutoInstallProbeClearsFailure(t *testing.T) {
	h := newInstHost()
	h.fail = "network down\n"
	m, _, clk := autoMgr(t, h, "auto", []string{"freehand"}, false)
	autoDue(t, m)
	assertFailure(t, m, 1, clk.now(), "v0.86.0")
	h.mu.Lock()
	h.installed["freehand"] = "0.1.1"
	h.paths["freehand"] = "/home/u/.local/share/uv/tools/freehand-ai/bin/freehand"
	h.mu.Unlock()
	if _, err := m.Status(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if st := loadAutoState(t, m); len(st.InstallFailed) != 0 {
		t.Fatalf("a probe that found freehand left InstallFailed %+v", st.InstallFailed)
	}
}

func TestAutoInstallManualIgnoresBackoffAndCap(t *testing.T) {
	h := newInstHost()
	h.fail = "network down\n"
	m, _, clk := autoMgr(t, h, "auto", []string{"freehand"}, false)
	autoDue(t, m)
	n := len(h.installs())
	out, err := m.Install(context.Background(), "freehand")
	if err != nil || !out.Accepted {
		t.Fatalf("manual install inside the backoff %+v %v", out, err)
	}
	m.Wait()
	if len(h.installs()) == n {
		t.Fatal("manual install inside the backoff ran nothing")
	}
	for i := 0; i < AutoInstallMaxTries; i++ {
		clk.add(AutoInstallRetry + time.Minute)
		autoDue(t, m)
	}
	n = len(h.installs())
	out, err = m.Install(context.Background(), "freehand")
	if err != nil || !out.Accepted {
		t.Fatalf("manual install past the cap %+v %v", out, err)
	}
	m.Wait()
	if len(h.installs()) == n {
		t.Fatal("manual install past the cap ran nothing")
	}
}

func TestAutoInstallUnknownOrNoInstaller(t *testing.T) {
	h := newInstHost()
	m, rec, _ := autoMgr(t, h, "auto", []string{"nosuch", "agy"}, true)
	autoDue(t, m)
	autoDue(t, m)
	if ran := h.installs(); len(ran) != 0 {
		t.Fatalf("ran %q", ran)
	}
	if st := loadAutoState(t, m); len(st.InstallFailed) != 0 {
		t.Fatalf("InstallFailed %+v, want none for an unknown agent or one without an installer", st.InstallFailed)
	}
	applied, _, logs := rec.snapshot()
	if len(applied) != 0 {
		t.Fatalf("applied %+v", applied)
	}
	for _, agent := range []string{"nosuch", "agy"} {
		n := 0
		for _, l := range logs {
			if strings.Contains(l, agent) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s logged %d times over two InstallDue calls, want once: %q", agent, n, logs)
		}
	}
}

func TestAutoInstallNotifyMissingOnce(t *testing.T) {
	h := newInstHost()
	m, rec, _ := autoMgr(t, h, "notify", []string{"freehand"}, true)
	var mu sync.Mutex
	var missing []string
	m.OnMissing = func(agent string) {
		mu.Lock()
		missing = append(missing, agent)
		mu.Unlock()
	}
	got := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(missing)
	}
	ctx := context.Background()
	m.Sweep(ctx)
	m.InstallDue(ctx)
	m.Sweep(ctx)
	m.Wait()
	if !slices.Equal(got(), []string{"freehand"}) {
		t.Fatalf("OnMissing %v, want freehand once", got())
	}
	if ran := h.installs(); len(ran) != 0 {
		t.Fatalf("notify mode installed: %q", ran)
	}
	if applied, _, _ := rec.snapshot(); len(applied) != 0 {
		t.Fatalf("applied %+v", applied)
	}

	// Installed, then gone again: a new notification.
	h.mu.Lock()
	h.installed["freehand"] = "0.1.1"
	h.paths["freehand"] = "/home/u/.local/share/uv/tools/freehand-ai/bin/freehand"
	h.mu.Unlock()
	m.Sweep(ctx)
	if len(got()) != 1 {
		t.Fatalf("OnMissing while installed: %v", got())
	}
	h.mu.Lock()
	delete(h.installed, "freehand")
	delete(h.paths, "freehand")
	h.mu.Unlock()
	m.Sweep(ctx)
	m.Sweep(ctx)
	if !slices.Equal(got(), []string{"freehand", "freehand"}) {
		t.Fatalf("OnMissing after reinstall and removal %v, want a second notification", got())
	}

	// Delisted, then listed again: a new notification.
	m.Policy.Install = []string{}
	m.Sweep(ctx)
	if len(got()) != 2 {
		t.Fatalf("OnMissing for a delisted agent: %v", got())
	}
	m.Policy.Install = []string{"freehand"}
	m.Sweep(ctx)
	m.Sweep(ctx)
	if len(got()) != 3 {
		t.Fatalf("OnMissing after relisting %v, want a third notification", got())
	}
}

func TestAutoInstallNotifyDefaultListSilent(t *testing.T) {
	h := newInstHost()
	m, _, _ := autoMgr(t, h, "notify", []string{"freehand"}, false)
	called := false
	m.OnMissing = func(string) { called = true }
	m.Sweep(context.Background())
	m.Sweep(context.Background())
	m.Wait()
	if called {
		t.Fatal("OnMissing ran for the default list")
	}
}

func TestAutoInstallFailureJSON(t *testing.T) {
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	b, err := json.Marshal(InstallFailure{Reason: "boom", At: at, Count: 2, AimanVersion: "v0.86.0"})
	if err != nil {
		t.Fatal(err)
	}
	var keys map[string]any
	if err := json.Unmarshal(b, &keys); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"reason", "at", "count", "aiman_version"} {
		if _, ok := keys[k]; !ok {
			t.Errorf("InstallFailure JSON %s has no %q", b, k)
		}
	}
	path := filepath.Join(t.TempDir(), "agent-versions.json")
	st := NewState()
	st.InstallFailed = map[string]InstallFailure{"freehand": {Reason: "boom", At: at, Count: 2, AimanVersion: "v0.86.0"}}
	if err := st.Save(path); err != nil {
		t.Fatal(err)
	}
	back, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	f := back.InstallFailed["freehand"]
	if f.Reason != "boom" || !f.At.Equal(at) || f.Count != 2 || f.AimanVersion != "v0.86.0" {
		t.Fatalf("round trip %+v", f)
	}
}

func TestAutoInstallOldStateForm(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-versions.json")
	old := `{
  "checked_at": "2026-12-06T10:00:00Z",
  "agents": {"claude": {"agent": "claude", "installed": "1.0.0", "latest": "1.0.1", "checked_at": "2026-12-06T10:00:00Z"}},
  "notified": {"claude": "1.0.1"},
  "install_failed": {"freehand": "some reason"}
}
`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := LoadState(path)
	if err != nil {
		t.Fatalf("old install_failed form: %v", err)
	}
	if f := st.InstallFailed["freehand"]; f.Reason != "some reason" {
		t.Fatalf("InstallFailed %+v, want reason %q", st.InstallFailed, "some reason")
	}
	if a := st.Agents["claude"]; a.Installed != "1.0.0" || a.Latest != "1.0.1" {
		t.Fatalf("agents reset: %+v", st.Agents)
	}
	if st.Notified["claude"] != "1.0.1" || st.CheckedAt.IsZero() {
		t.Fatalf("state reset: notified %v checked_at %v", st.Notified, st.CheckedAt)
	}

	// A manager reading the old file keeps it and reports the reason.
	h := newInstHost()
	m, _, _ := autoMgr(t, h, "off", nil, false)
	m.StatePath = path
	m.Entries = []Entry{mustLookup(t, "freehand")}
	if row := instStatus(t, m, "freehand"); row.Status != StatusNotInstalled || row.Reason != "some reason" {
		t.Fatalf("row %+v", row)
	}
}

func mustLookup(t *testing.T, agent string) Entry {
	t.Helper()
	e, ok := Lookup(agent)
	if !ok {
		t.Fatalf("%s missing from the catalog", agent)
	}
	return e
}
