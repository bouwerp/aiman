package agentupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const ocAllow = "--allow-scripts=@opencode/cli"

func hasArg(c Command, arg string) bool {
	for _, a := range c.Argv {
		if a == arg {
			return true
		}
	}
	return false
}

func installCmd(t *testing.T, cmds []Command) Command {
	t.Helper()
	for _, c := range cmds {
		if len(c.Argv) > 1 && c.Argv[0] == "npm" && c.Argv[1] == "install" {
			return c
		}
	}
	t.Fatalf("no npm install in %v", cmds)
	return Command{}
}

func TestAllowScriptsByNPMVersion(t *testing.T) {
	oc, _ := Lookup("opencode")
	qw, _ := Lookup("qwen")
	if !oc.AllowScripts || qw.AllowScripts {
		t.Fatalf("AllowScripts: opencode %v, qwen %v", oc.AllowScripts, qw.AllowScripts)
	}
	paths := func(e Entry) map[string][]Command {
		return map[string][]Command{
			"npm method":       {e.UpdateCommand(MethodNPM)},
			"catalog fallback": {e.UpdateCommand(MethodUnknown)},
			"move prefix":      MovePrefixCommands("/home/u", e),
		}
	}
	for _, v := range []string{"12.0.0", "11.17.0", "11.17.3"} {
		for name, cmds := range paths(oc) {
			got, _ := AllowScripts(oc, cmds, NPMInfo{Version: v})
			if c := installCmd(t, got); !hasArg(c, ocAllow) {
				t.Errorf("npm %s %s: %v lacks %s", v, name, c.Argv, ocAllow)
			}
		}
	}
	for name, cmds := range paths(oc) {
		got, _ := AllowScripts(oc, cmds, NPMInfo{Version: "11.6.0"})
		if c := installCmd(t, got); strings.Contains(c.String(), "--allow-scripts") {
			t.Errorf("npm 11.6 %s: %v", name, c.Argv)
		}
	}
	for _, v := range []string{"12.0.0", "11.17.0", "11.6.0"} {
		for name, cmds := range paths(qw) {
			got, _ := AllowScripts(qw, cmds, NPMInfo{Version: v})
			if c := installCmd(t, got); strings.Contains(c.String(), "--allow-scripts") {
				t.Errorf("qwen npm %s %s: %v", v, name, c.Argv)
			}
		}
	}
	// The catalog itself never changes.
	if got := oc.Update.String(); got != "npm install -g @opencode/cli@latest" {
		t.Errorf("catalog update changed: %q", got)
	}
}

func TestAllowScriptsRespectsIgnoreScripts(t *testing.T) {
	oc, _ := Lookup("opencode")
	got, note := AllowScripts(oc, []Command{oc.UpdateCommand(MethodNPM)}, NPMInfo{Version: "12.0.0", IgnoreScripts: true})
	if c := installCmd(t, got); strings.Contains(c.String(), "--allow-scripts") || strings.Contains(c.String(), "ignore-scripts") {
		t.Errorf("ignore-scripts not respected: %v", c.Argv)
	}
	if !strings.Contains(note, "ignore-scripts=true") {
		t.Errorf("note = %q", note)
	}
}

// ocHost fakes a host with OpenCode installed by npm. An npm install leaves
// the package as after says; "" models npm 12: the binary appears only when
// the install script was allowed.
type ocHost struct {
	mu            sync.Mutex
	npmVersion    string
	ignoreScripts bool
	// installed is the version opencode --version reports; "" with broken
	// false means the executable is missing.
	installed string
	broken    bool
	latest    string
	registry  bool
	after     string // "", "missing", "broken", "old", "healthy"
	timeouts  int
	installs  []string
	prefix    string
	npmReads  int
	versions  int
}

func newOCHost() *ocHost {
	return &ocHost{npmVersion: "12.0.0", installed: "2.4.2", latest: "2.4.3", registry: true}
}

func (h *ocHost) Run(_ context.Context, c Command) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	j := strings.Join(c.Argv, " ")
	switch {
	case j == "npm --version":
		h.npmReads++
		return h.npmVersion + "\n", nil
	case j == "npm config get ignore-scripts":
		if h.ignoreScripts {
			return "true\n", nil
		}
		return "false\n", nil
	case strings.Contains(j, "command -v opencode"):
		if h.installed == "" && !h.broken {
			return "", errors.New("exit status 1")
		}
		return "/home/u/.npm-global/lib/node_modules/@opencode/cli/bin/opencode.exe\n", nil
	case strings.HasSuffix(j, "opencode --version"):
		h.versions++
		if h.timeouts > 0 {
			h.timeouts--
			return "", context.DeadlineExceeded
		}
		if h.broken {
			return "Error: opencode binary not found for linux-x64\n", errors.New("exit status 1")
		}
		if h.installed == "" {
			return "", errors.New("exec: \"opencode\": executable file not found in $PATH")
		}
		return "opencode v" + h.installed + "\n", nil
	case j == "npm view @opencode/cli version":
		if !h.registry {
			return "npm error code ENOTFOUND\n", errors.New("exit status 1")
		}
		return h.latest + "\n", nil
	case strings.HasPrefix(j, "npm config set prefix "):
		h.prefix = c.Argv[4]
		return "", nil
	case strings.HasPrefix(j, "npm install -g "):
		h.installs = append(h.installs, j)
		switch h.after {
		case "missing":
			h.installed, h.broken = "", false
		case "broken":
			h.installed, h.broken = "", true
		case "old":
		case "healthy":
			h.installed, h.broken = h.latest, false
		default:
			if strings.Contains(j, ocAllow) && !h.ignoreScripts {
				h.installed, h.broken = h.latest, false
			} else {
				h.installed, h.broken = "", true
			}
		}
		return "changed 5 packages in 9s\n", nil
	}
	return "", errors.New("exit status 127")
}

func (h *ocHost) set(fn func(h *ocHost)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	fn(h)
}

func (h *ocHost) installCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.installs)
}

type ocFixture struct {
	h       *ocHost
	m       *Manager
	dir     string
	applied []Applied
	hooks   int
	mu      sync.Mutex
}

func newOCFixture(t *testing.T, h *ocHost, dir string) *ocFixture {
	t.Helper()
	pol, err := NewPolicy("auto", "03:00-06:00", nil)
	if err != nil {
		t.Fatal(err)
	}
	oc, _ := Lookup("opencode")
	f := &ocFixture{h: h, dir: dir}
	f.m = &Manager{
		Prober:    &Prober{Exec: h, HTTP: &fakeHTTP{}},
		Runner:    NewRunner(h, filepath.Join(dir, "agent-updates.log")),
		Entries:   []Entry{oc},
		StatePath: filepath.Join(dir, "agent-versions.json"),
		Policy:    pol,
		Home:      "/home/u",
		RootOwned: func(string) bool { return false },
		OnApplied: func(a Applied) {
			f.mu.Lock()
			f.applied = append(f.applied, a)
			f.mu.Unlock()
		},
		AfterUpdate: func(string) {
			f.mu.Lock()
			f.hooks++
			f.mu.Unlock()
		},
		Now:  func() time.Time { return time.Date(2026, 12, 1, 4, 0, 0, 0, time.Local) },
		Logf: t.Logf,
	}
	return f
}

func (f *ocFixture) update(t *testing.T) {
	t.Helper()
	out, err := f.m.Request(context.Background(), "opencode", false)
	if err != nil || len(out) != 1 || !out[0].Accepted {
		t.Fatalf("Request = %+v, %v", out, err)
	}
	f.m.Wait()
}

func (f *ocFixture) last(t *testing.T) Applied {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.applied) == 0 {
		t.Fatal("OnApplied never ran")
	}
	return f.applied[len(f.applied)-1]
}

func (f *ocFixture) status(t *testing.T, refresh bool) AgentStatus {
	t.Helper()
	list, err := f.m.Status(context.Background(), refresh)
	if err != nil {
		t.Fatal(err)
	}
	return statusOf(t, list, "opencode")
}

func (f *ocFixture) logText(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.dir, "agent-updates.log"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestAllowScriptsManagerInstall(t *testing.T) {
	h := newOCHost()
	f := newOCFixture(t, h, t.TempDir())
	f.update(t)
	if len(h.installs) != 1 || !strings.Contains(h.installs[0], ocAllow) {
		t.Fatalf("installs = %v", h.installs)
	}
	if h.npmReads != 1 {
		t.Errorf("npm --version read %d times, want once per run", h.npmReads)
	}
	if a := f.last(t); !a.OK || a.To != "2.4.3" {
		t.Errorf("applied = %+v", a)
	}
	if got := f.status(t, false); got.Status != StatusCurrent {
		t.Errorf("status = %+v", got)
	}
}

func TestAllowScriptsIgnoreScriptsReported(t *testing.T) {
	h := newOCHost()
	h.ignoreScripts = true
	f := newOCFixture(t, h, t.TempDir())
	f.update(t)
	if len(h.installs) != 1 || strings.Contains(h.installs[0], "--allow-scripts") {
		t.Fatalf("installs = %v", h.installs)
	}
	a := f.last(t)
	if a.OK || !strings.Contains(a.Err, "ignore-scripts=true") {
		t.Errorf("applied = %+v, want a failure that reports ignore-scripts", a)
	}
	if log := f.logText(t); !strings.Contains(log, "ignore-scripts=true") {
		t.Errorf("log does not report ignore-scripts:\n%s", log)
	}
}

func TestReprobeFailsEndsRunFailed(t *testing.T) {
	for _, after := range []string{"missing", "broken", "old"} {
		t.Run(after, func(t *testing.T) {
			h := newOCHost()
			h.after = after
			f := newOCFixture(t, h, t.TempDir())
			f.status(t, true)
			h.set(func(h *ocHost) { h.registry = false })
			f.update(t)
			a := f.last(t)
			if a.OK || a.Err == "" {
				t.Fatalf("applied = %+v, want failed", a)
			}
			if strings.Contains(a.Err, "\n") {
				t.Errorf("error is not one line: %q", a.Err)
			}
			if f.hooks != 0 {
				t.Errorf("AfterUpdate ran %d times after a failed verification", f.hooks)
			}
			log := f.logText(t)
			if strings.Contains(log, "=== ok") || !strings.Contains(log, "=== failed") {
				t.Errorf("log line:\n%s", log)
			}
			if got := f.status(t, false); got.Status != StatusFailed {
				t.Errorf("status = %+v", got)
			}
		})
	}
}

func TestReprobeFailsHealthyIsOK(t *testing.T) {
	h := newOCHost()
	h.after = "healthy"
	f := newOCFixture(t, h, t.TempDir())
	f.status(t, true)
	h.set(func(h *ocHost) { h.registry = false })
	f.update(t)
	if a := f.last(t); !a.OK || a.To != "2.4.3" {
		t.Fatalf("applied = %+v", a)
	}
	if f.hooks != 1 {
		t.Errorf("AfterUpdate ran %d times", f.hooks)
	}
	if log := f.logText(t); !strings.Contains(log, "=== ok") {
		t.Errorf("log:\n%s", log)
	}
}

func TestReprobeFailsTimeoutRetriedWithoutReinstall(t *testing.T) {
	h := newOCHost()
	h.after = "healthy"
	f := newOCFixture(t, h, t.TempDir())
	f.status(t, true)
	h.set(func(h *ocHost) { h.timeouts = 2 })
	f.update(t)
	if n := h.installCount(); n != 1 {
		t.Errorf("installs = %d, want 1", n)
	}
	if a := f.last(t); !a.OK {
		t.Errorf("applied = %+v, want ok after two timeouts", a)
	}

	h2 := newOCHost()
	h2.after = "healthy"
	f2 := newOCFixture(t, h2, t.TempDir())
	f2.status(t, true)
	h2.set(func(h *ocHost) { h.timeouts = 3 })
	f2.update(t)
	if n := h2.installCount(); n != 1 {
		t.Errorf("installs = %d, want 1", n)
	}
	if a := f2.last(t); a.OK {
		t.Errorf("applied = %+v, want failed after three timeouts", a)
	}
}

func TestReprobeFailsTargetKeptAndRepaired(t *testing.T) {
	dir := t.TempDir()
	h := newOCHost()
	h.after = "missing"
	f := newOCFixture(t, h, dir)
	f.status(t, true)
	f.update(t)

	if got := f.status(t, true); got.Status != StatusFailed {
		t.Fatalf("after refresh: %+v", got)
	}
	// A new manager over the same state file: a serve restart.
	f2 := newOCFixture(t, h, dir)
	if got := f2.status(t, true); got.Status != StatusFailed || got.Reason == "" {
		t.Fatalf("after restart: %+v", got)
	}
	// No sweep reinstalls it for the same target.
	f2.m.Sweep(context.Background())
	f2.m.Wait()
	if n := h.installCount(); n != 1 {
		t.Fatalf("installs after sweep = %d, want 1", n)
	}
	// The operator repairs it.
	h.set(func(h *ocHost) { h.after = "" })
	f2.update(t)
	if a := f2.last(t); !a.OK {
		t.Fatalf("repair = %+v", a)
	}
	if got := f2.status(t, true); got.Status != StatusCurrent || got.Installed != "2.4.3" {
		t.Errorf("after repair: %+v", got)
	}
}

// TestReprobeFailsLoggedLoop starts from the state the host's update log
// left: npm reported ok, the re-probe still read the old version, and the
// record says ok. The sweep must not reinstall for that target again.
func TestReprobeFailsLoggedLoop(t *testing.T) {
	dir := t.TempDir()
	st := NewState()
	st.CheckedAt = time.Date(2026, 12, 1, 3, 50, 31, 0, time.UTC)
	st.Agents["opencode"] = AgentState{
		Agent: "opencode", Installed: "1.17.16", Latest: "2.4.3", Method: MethodNPM,
		Path:       "/home/u/.npm-global/lib/node_modules/@opencode/cli/bin/opencode.exe",
		CheckedAt:  st.CheckedAt,
		LastUpdate: &LastUpdate{At: st.CheckedAt, From: "1.17.16", To: "1.17.16", Target: "2.4.3", OK: true},
	}
	if err := st.Save(filepath.Join(dir, "agent-versions.json")); err != nil {
		t.Fatal(err)
	}
	h := newOCHost()
	h.installed = "1.17.16"
	h.after = "old"
	f := newOCFixture(t, h, dir)
	for i := 0; i < 3; i++ {
		f.m.Sweep(context.Background())
		f.m.Wait()
	}
	if n := h.installCount(); n != 0 {
		t.Errorf("sweeps reinstalled %d times: %v", n, h.installs)
	}
	if got := f.status(t, false); got.Status != StatusFailed {
		t.Errorf("status = %+v", got)
	}
}

func TestMovePrefixVerifiesNewPrefix(t *testing.T) {
	h := newOCHost()
	f := newOCFixture(t, h, t.TempDir())
	f.status(t, true)
	if _, err := f.m.MovePrefix(context.Background(), "opencode"); err != nil {
		t.Fatal(err)
	}
	f.m.Wait()
	if len(h.installs) != 1 || !strings.Contains(h.installs[0], ocAllow) {
		t.Fatalf("installs = %v", h.installs)
	}
	if a := f.last(t); !a.OK {
		t.Errorf("applied = %+v", a)
	}
}

func TestLocalExecResolvesOnCommandPATH(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "aiman-fake-agent")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho from-env-path\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	out, err := LocalExec{}.Run(context.Background(), Command{
		Argv: []string{"aiman-fake-agent"},
		Env:  map[string]string{"PATH": dir + ":" + os.Getenv("PATH")},
	})
	if err != nil || strings.TrimSpace(out) != "from-env-path" {
		t.Fatalf("out %q, err %v", out, err)
	}
}
