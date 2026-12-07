// Acceptance tests for the agent-install design (piece I1). Do not edit.

package agentupdate

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// npmInstallAgents are the catalog agents installed with npm.
var npmInstallAgents = []string{"codex", "kilo", "copilot", "qwen", "opencode", "deepcode"}

func TestInstallConstants(t *testing.T) {
	if InstallTimeout != 20*time.Minute {
		t.Fatalf("InstallTimeout = %v", InstallTimeout)
	}
	if UVVersion != "0.13.13" {
		t.Fatalf("UVVersion = %q", UVVersion)
	}
}

func isShellC(c Command) bool {
	if len(c.Argv) != 3 || c.Argv[1] != "-c" {
		return false
	}
	switch filepath.Base(c.Argv[0]) {
	case "sh", "bash":
		return true
	}
	return false
}

func TestInstallCatalogFreehand(t *testing.T) {
	e, ok := Lookup("freehand")
	if !ok {
		t.Fatal("freehand missing from the catalog")
	}
	if len(e.Install) < 2 {
		t.Fatalf("freehand Install %v, want the uv bootstrap and uv tool install", e.Install)
	}
	want := []string{"uv", "tool", "install", "--python", "3.12", "freehand-ai"}
	var sawTool, sawBoot bool
	for _, c := range e.Install {
		if slices.Equal(c.Argv, want) {
			sawTool = true
		}
		s := c.String()
		if strings.Contains(s, "https://astral.sh/uv/"+UVVersion+"/install.sh") && strings.Contains(s, "UV_NO_MODIFY_PATH=1") {
			sawBoot = true
		}
	}
	if !sawTool {
		t.Errorf("freehand Install %v has no argv %v", e.Install, want)
	}
	if !sawBoot {
		t.Errorf("freehand Install %v has no pinned uv %s bootstrap with UV_NO_MODIFY_PATH=1", e.Install, UVVersion)
	}
}

func TestInstallCatalogCommandsAreSafe(t *testing.T) {
	for _, e := range Catalog() {
		for _, c := range e.Install {
			if len(c.Argv) == 0 {
				t.Errorf("%s: empty install command", e.Agent)
				continue
			}
			for _, a := range c.Argv {
				if strings.Contains(a, "|") && !isShellC(c) {
					t.Errorf("%s: pipe in argv element of %q; only sh -c / bash -c may carry a shell string", e.Agent, c.Argv)
				}
			}
			s := c.String()
			for k, v := range c.Env {
				s += " " + k + "=" + v
			}
			if strings.Contains(s, "/main/") {
				t.Errorf("%s: install from a main branch URL: %q", e.Agent, s)
			}
			if strings.Contains(s, "sudo") {
				t.Errorf("%s: install uses sudo: %q", e.Agent, s)
			}
			if privileged(c.Argv[0]) {
				t.Errorf("%s: privileged install command %q", e.Agent, s)
			}
			if len(c.Argv) >= 4 && c.Argv[0] == "npm" && c.Argv[1] == "config" && c.Argv[2] == "set" && c.Argv[3] == "prefix" {
				t.Errorf("%s: install runs npm config set prefix", e.Agent)
			}
		}
	}
}

func TestInstallCatalogNoInstaller(t *testing.T) {
	for _, agent := range []string{"cursor-agent", "agy", "grok", "muse"} {
		e, ok := Lookup(agent)
		if !ok {
			t.Fatalf("%s missing from the catalog", agent)
		}
		if e.Install != nil {
			t.Errorf("%s Install = %v, want nil", agent, e.Install)
		}
	}
}

func TestInstallCatalogNPMAgents(t *testing.T) {
	for _, agent := range npmInstallAgents {
		e, ok := Lookup(agent)
		if !ok {
			t.Fatalf("%s missing from the catalog", agent)
		}
		if e.Package == "" {
			t.Fatalf("%s has no npm package", agent)
		}
		found := false
		for _, c := range e.Install {
			if isNPMInstall(c) && slices.Contains(c.Argv, e.Package+"@latest") && slices.Contains(c.Argv, "-g") {
				found = true
			}
		}
		if !found {
			t.Errorf("%s Install %v has no npm install -g %s@latest", agent, e.Install, e.Package)
		}
	}
}

func TestInstallCatalogClaude(t *testing.T) {
	e, _ := Lookup("claude")
	if !slices.ContainsFunc(e.Install, func(c Command) bool { return strings.Contains(c.String(), "https://claude.ai/install.sh") }) {
		t.Fatalf("claude Install %v, want the provisioner's native installer", e.Install)
	}
}

// instHost fakes a host on which agents are missing until an install command
// runs. Probe commands answer from its state; install commands are recorded.
type instHost struct {
	mu         sync.Mutex
	tools      map[string]bool   // npm, uv
	installed  map[string]string // agent -> version
	paths      map[string]string // agent -> resolved path
	npmPrefix  string
	npmVersion string
	fail       string // non-empty: install commands fail with this output
	noLand     bool   // install commands succeed but install nothing
	block      chan struct{}
	started    chan struct{}
	ran        [][]string
}

func newInstHost() *instHost {
	return &instHost{
		tools:      map[string]bool{"npm": true},
		installed:  map[string]string{},
		paths:      map[string]string{},
		npmPrefix:  "/usr",
		npmVersion: "12.0.0",
		started:    make(chan struct{}, 16),
	}
}

func instIsInstall(c Command) bool {
	if len(c.Argv) == 0 {
		return false
	}
	base := filepath.Base(c.Argv[0])
	switch {
	case base == "npm" && len(c.Argv) > 1 && c.Argv[1] == "install":
		return true
	case base == "uv" && len(c.Argv) > 1 && c.Argv[1] == "tool":
		return true
	case isShellC(c) && (strings.Contains(c.Argv[2], "astral.sh") || strings.Contains(c.Argv[2], "install.sh")):
		return true
	}
	return false
}

// commandVName is the name after "command -v " in j, or "".
func commandVName(j string) string {
	_, rest, ok := strings.Cut(j, "command -v ")
	if !ok {
		return ""
	}
	if i := strings.IndexAny(rest, " );&|\"'"); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

func (h *instHost) Run(_ context.Context, c Command) (string, error) {
	if instIsInstall(c) {
		return h.install(c)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	j := strings.Join(c.Argv, " ")
	if name := commandVName(j); name != "" {
		if p, ok := h.paths[name]; ok {
			return p + "\n", nil
		}
		if h.tools[name] {
			if name == "uv" {
				return "/home/u/.local/bin/uv\n", nil
			}
			return "/usr/bin/" + name + "\n", nil
		}
		return "", errors.New("exit status 1")
	}
	if len(c.Argv) == 0 {
		return "", errors.New("empty")
	}
	base := filepath.Base(c.Argv[0])
	if base == "npm" || base == "uv" {
		if !h.tools[base] {
			return base + ": not found\n", errors.New("exit status 127")
		}
		switch {
		case j == "npm --version" || strings.HasSuffix(j, "npm --version"):
			return h.npmVersion + "\n", nil
		case strings.Contains(j, "config get ignore-scripts"):
			return "false\n", nil
		case strings.Contains(j, "config get prefix"), strings.Contains(j, "prefix -g"):
			return h.npmPrefix + "\n", nil
		case strings.Contains(j, "npm view"):
			return "1.2.3\n", nil
		case base == "uv" && len(c.Argv) > 1 && c.Argv[1] == "--version":
			return "uv " + UVVersion + "\n", nil
		}
		return "", errors.New("exit status 1")
	}
	if len(c.Argv) == 2 && c.Argv[1] == "--version" {
		if v, ok := h.installed[base]; ok {
			return v + "\n", nil
		}
	}
	return "", errors.New("exit status 127")
}

func (h *instHost) install(c Command) (string, error) {
	h.mu.Lock()
	h.ran = append(h.ran, append([]string(nil), c.Argv...))
	block := h.block
	h.mu.Unlock()
	select {
	case h.started <- struct{}{}:
	default:
	}
	if block != nil {
		<-block
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fail != "" {
		return h.fail, errors.New("exit status 1")
	}
	if h.noLand {
		return "ok\n", nil
	}
	base := filepath.Base(c.Argv[0])
	switch {
	case isShellC(c) && strings.Contains(c.Argv[2], "astral.sh"):
		h.tools["uv"] = true
	case base == "uv":
		if slices.Contains(c.Argv, "freehand-ai") {
			h.installed["freehand"] = "0.1.1"
			h.paths["freehand"] = "/home/u/.local/share/uv/tools/freehand-ai/bin/freehand"
		}
	case base == "npm":
		prefix := h.npmPrefix
		for i, a := range c.Argv {
			if a == "--prefix" && i+1 < len(c.Argv) {
				prefix = c.Argv[i+1]
			}
		}
		for _, e := range Catalog() {
			if e.Package != "" && slices.Contains(c.Argv, e.Package+"@latest") {
				h.installed[e.Agent] = "1.2.3"
				h.paths[e.Agent] = prefix + "/lib/node_modules/" + e.Package + "/bin/" + e.Agent
			}
		}
	}
	return "installed\n", nil
}

func (h *instHost) installs() [][]string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ran)
}

type instRecord struct {
	mu      sync.Mutex
	applied []Applied
	hooks   []string
	logs    []string
}

func (r *instRecord) snapshot() ([]Applied, []string, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.applied), slices.Clone(r.hooks), slices.Clone(r.logs)
}

func instManager(t *testing.T, h *instHost, mode string, hold ...string) (*Manager, *instRecord) {
	t.Helper()
	pol, err := NewPolicy(mode, "03:00-06:00", hold)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	rec := &instRecord{}
	m := &Manager{
		Prober:    &Prober{Exec: h, HTTP: &fakeHTTP{}},
		Runner:    NewRunner(h, filepath.Join(dir, "logs", "agent-updates.log")),
		Entries:   Catalog(),
		StatePath: filepath.Join(dir, "agent-versions.json"),
		Policy:    pol,
		Home:      "/home/u",
		RootOwned: func(p string) bool { return strings.HasPrefix(p, "/usr") },
		OnApplied: func(a Applied) {
			rec.mu.Lock()
			rec.applied = append(rec.applied, a)
			rec.mu.Unlock()
		},
		AfterUpdate: func(agent string) {
			rec.mu.Lock()
			rec.hooks = append(rec.hooks, agent)
			rec.mu.Unlock()
		},
		Logf: func(format string, args ...any) {
			rec.mu.Lock()
			rec.logs = append(rec.logs, fmt.Sprintf(format, args...))
			rec.mu.Unlock()
			t.Logf(format, args...)
		},
		Now: func() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.Local) },
	}
	return m, rec
}

func instStatus(t *testing.T, m *Manager, agent string) AgentStatus {
	t.Helper()
	list, err := m.Status(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	return statusOf(t, list, agent)
}

func TestInstallUnknownAgent(t *testing.T) {
	m, _ := instManager(t, newInstHost(), "auto")
	if _, err := m.Install(context.Background(), "nosuch"); err == nil {
		t.Fatal("unknown agent accepted")
	}
}

func TestInstallAlreadyInstalled(t *testing.T) {
	h := newInstHost()
	h.installed["deepcode"] = "0.6.1"
	h.paths["deepcode"] = "/home/u/.npm-global/lib/node_modules/@vegamo/deepcode-cli/dist/cli.js"
	m, rec := instManager(t, h, "auto")
	out, err := m.Install(context.Background(), "deepcode")
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if out.Accepted || out.Reason != "already installed" || out.Agent != "deepcode" {
		t.Fatalf("outcome %+v", out)
	}
	if got := h.installs(); len(got) != 0 {
		t.Fatalf("ran %q", got)
	}
	if applied, _, _ := rec.snapshot(); len(applied) != 0 {
		t.Fatalf("applied %+v", applied)
	}
}

func TestInstallNoInstaller(t *testing.T) {
	h := newInstHost()
	m, _ := instManager(t, h, "auto")
	out, err := m.Install(context.Background(), "agy")
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if out.Accepted || out.Reason != "no installer" {
		t.Fatalf("outcome %+v", out)
	}
	if got := h.installs(); len(got) != 0 {
		t.Fatalf("ran %q", got)
	}
}

func TestInstallNeedsNPM(t *testing.T) {
	h := newInstHost()
	h.tools["npm"] = false
	m, _ := instManager(t, h, "auto")
	out, err := m.Install(context.Background(), "deepcode")
	if err != nil {
		t.Fatal(err)
	}
	m.Wait()
	if out.Accepted || out.Reason != "needs npm" {
		t.Fatalf("outcome %+v", out)
	}
	if got := h.installs(); len(got) != 0 {
		t.Fatalf("ran %q", got)
	}
}

func TestInstallFreehandSuccess(t *testing.T) {
	h := newInstHost() // uv missing
	m, rec := instManager(t, h, "auto")
	out, err := m.Install(context.Background(), "freehand")
	if err != nil {
		t.Fatal(err)
	}
	if !out.Accepted || out.Agent != "freehand" {
		t.Fatalf("outcome %+v", out)
	}
	m.Wait()
	ran := h.installs()
	boot, tool := -1, -1
	for i, argv := range ran {
		c := Command{Argv: argv}
		if isShellC(c) && strings.Contains(argv[2], "https://astral.sh/uv/"+UVVersion+"/install.sh") {
			boot = i
		}
		if filepath.Base(argv[0]) == "uv" && slices.Equal(argv[1:], []string{"tool", "install", "--python", "3.12", "freehand-ai"}) {
			tool = i
		}
	}
	if boot < 0 || tool < 0 || boot > tool {
		t.Fatalf("ran %q, want the pinned uv bootstrap, then uv tool install", ran)
	}
	row := instStatus(t, m, "freehand")
	if row.Status == StatusNotInstalled || row.Installed != "0.1.1" {
		t.Fatalf("after install %+v", row)
	}
	applied, hooks, logs := rec.snapshot()
	if len(applied) != 1 || !applied[0].Install || !applied[0].OK || applied[0].Agent != "freehand" || applied[0].To != "0.1.1" || applied[0].Auto {
		t.Fatalf("applied %+v", applied)
	}
	if !slices.Equal(hooks, []string{"freehand"}) {
		t.Fatalf("AfterUpdate %v", hooks)
	}
	if !slices.ContainsFunc(logs, func(s string) bool { return strings.Contains(s, "agent install") }) {
		t.Fatalf("no log line says agent install: %q", logs)
	}
}

func TestInstallNPMAgentsUseUserPrefix(t *testing.T) {
	for _, agent := range npmInstallAgents {
		t.Run(agent, func(t *testing.T) {
			h := newInstHost() // npm prefix /usr is root-owned
			m, rec := instManager(t, h, "auto")
			e, _ := Lookup(agent)
			out, err := m.Install(context.Background(), agent)
			if err != nil {
				t.Fatal(err)
			}
			if !out.Accepted {
				t.Fatalf("outcome %+v", out)
			}
			m.Wait()
			ran := h.installs()
			var npmRuns [][]string
			for _, argv := range ran {
				if len(argv) >= 4 && argv[0] == "npm" && argv[1] == "config" && argv[2] == "set" && argv[3] == "prefix" {
					t.Fatalf("ran npm config set prefix: %q", ran)
				}
				if filepath.Base(argv[0]) == "npm" && len(argv) > 1 && argv[1] == "install" {
					npmRuns = append(npmRuns, argv)
				}
			}
			if len(npmRuns) != 1 {
				t.Fatalf("npm installs %q", ran)
			}
			got := npmRuns[0]
			want := []string{"npm", "install", "-g", "--prefix", "/home/u/.npm-global", e.Package + "@latest"}
			if e.AllowScripts {
				want = append(want, "--allow-scripts="+e.Package)
			}
			i := slices.Index(got, "--prefix")
			if i < 0 || i+1 >= len(got) || got[i+1] != "/home/u/.npm-global" {
				t.Fatalf("argv %q, want --prefix /home/u/.npm-global", got)
			}
			gs, ws := slices.Clone(got), slices.Clone(want)
			slices.Sort(gs)
			slices.Sort(ws)
			if got[0] != "npm" || got[1] != "install" || !slices.Equal(gs, ws) {
				t.Fatalf("argv %q, want %q", got, want)
			}
			row := instStatus(t, m, agent)
			if row.Status == StatusNotInstalled || !strings.HasPrefix(row.Path, "/home/u/.npm-global/") {
				t.Fatalf("after install %+v", row)
			}
			applied, _, _ := rec.snapshot()
			if len(applied) != 1 || !applied[0].Install || !applied[0].OK {
				t.Fatalf("applied %+v", applied)
			}
		})
	}
}

func TestInstallNPMKeepsUserWritablePrefix(t *testing.T) {
	h := newInstHost()
	h.npmPrefix = t.TempDir() // user-writable, not root-owned
	m, _ := instManager(t, h, "auto")
	out, err := m.Install(context.Background(), "deepcode")
	if err != nil || !out.Accepted {
		t.Fatalf("outcome %+v %v", out, err)
	}
	m.Wait()
	ran := h.installs()
	if len(ran) != 1 {
		t.Fatalf("ran %q", ran)
	}
	argv := ran[0]
	if slices.ContainsFunc(argv, func(a string) bool { return strings.Contains(a, ".npm-global") }) {
		t.Fatalf("argv %q moved a user-writable prefix to ~/.npm-global", argv)
	}
	if i := slices.Index(argv, "--prefix"); i >= 0 && (i+1 >= len(argv) || argv[i+1] != h.npmPrefix) {
		t.Fatalf("argv %q, want the current prefix %s", argv, h.npmPrefix)
	}
	if row := instStatus(t, m, "deepcode"); row.Status == StatusNotInstalled {
		t.Fatalf("after install %+v", row)
	}
}

func TestInstallShowsUpdatingAndRefusesSecond(t *testing.T) {
	h := newInstHost()
	h.block = make(chan struct{})
	m, _ := instManager(t, h, "auto")
	ctx := context.Background()
	out, err := m.Install(ctx, "deepcode")
	if err != nil || !out.Accepted {
		t.Fatalf("outcome %+v %v", out, err)
	}
	select {
	case <-h.started:
	case <-time.After(10 * time.Second):
		close(h.block)
		t.Fatal("install command never started")
	}
	if row := instStatus(t, m, "deepcode"); row.Status != StatusUpdating {
		close(h.block)
		t.Fatalf("while installing %+v", row)
	}
	if m.Updating() != 1 {
		close(h.block)
		t.Fatalf("Updating() = %d", m.Updating())
	}
	second, err := m.Install(ctx, "deepcode")
	close(h.block)
	if err != nil || second.Accepted || second.Reason != StatusUpdating {
		t.Fatalf("second install %+v %v", second, err)
	}
	m.Wait()
	if got := h.installs(); len(got) != 1 {
		t.Fatalf("ran %q", got)
	}
}

func assertInstallFailed(t *testing.T, m *Manager, rec *instRecord, agent string) {
	t.Helper()
	row := instStatus(t, m, agent)
	applied, hooks, _ := rec.snapshot()
	if len(applied) != 1 || !applied[0].Install || applied[0].OK || applied[0].Agent != agent || applied[0].Err == "" {
		t.Fatalf("applied %+v", applied)
	}
	if row.Status != StatusNotInstalled || row.Reason == "" || row.Reason != applied[0].Err {
		t.Fatalf("after failed install %+v, want not installed with reason %q", row, applied[0].Err)
	}
	if len(hooks) != 0 {
		t.Fatalf("AfterUpdate ran after a failed install: %v", hooks)
	}
	st, err := LoadState(m.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	if a, ok := st.Agents[agent]; ok && a.LastUpdate != nil {
		t.Fatalf("failed install wrote LastUpdate %+v", a.LastUpdate)
	}
	if row.LastUpdate != nil {
		t.Fatalf("failed install has LastUpdate %+v", row.LastUpdate)
	}
}

func TestInstallFailureStaysNotInstalled(t *testing.T) {
	h := newInstHost()
	h.fail = "npm ERR! network unreachable\n"
	m, rec := instManager(t, h, "auto")
	out, err := m.Install(context.Background(), "deepcode")
	if err != nil || !out.Accepted {
		t.Fatalf("outcome %+v %v", out, err)
	}
	m.Wait()
	assertInstallFailed(t, m, rec, "deepcode")
}

func TestInstallVerifiedByReprobe(t *testing.T) {
	h := newInstHost()
	h.tools["uv"] = true
	h.noLand = true
	m, rec := instManager(t, h, "auto")
	out, err := m.Install(context.Background(), "freehand")
	if err != nil || !out.Accepted {
		t.Fatalf("outcome %+v %v", out, err)
	}
	m.Wait()
	if len(h.installs()) == 0 {
		t.Fatal("no install command ran")
	}
	assertInstallFailed(t, m, rec, "freehand")
}

func TestInstallIgnoresModeHoldAndOtherSessions(t *testing.T) {
	h := newInstHost()
	m, rec := instManager(t, h, "off", "deepcode")
	m.Sessions = func(context.Context) ([]LiveSession, error) {
		return []LiveSession{{Agent: "claude", HookState: "working"}, {Agent: "codex", HookState: "idle"}}, nil
	}
	out, err := m.Install(context.Background(), "deepcode")
	if err != nil || !out.Accepted {
		t.Fatalf("outcome %+v %v", out, err)
	}
	m.Wait()
	if len(h.installs()) != 1 {
		t.Fatalf("ran %q", h.installs())
	}
	applied, _, _ := rec.snapshot()
	if len(applied) != 1 || !applied[0].OK || !applied[0].Install {
		t.Fatalf("applied %+v", applied)
	}
}
