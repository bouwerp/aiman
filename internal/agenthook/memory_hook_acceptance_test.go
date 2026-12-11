package agenthook

// Acceptance tests for the shared-memory design (piece M4). Do not edit.
//
// Spec: docs/specs/shared-memory.md section 7. One script serves every hook
// agent: it exits 0 at once unless it runs in a session, hands the hook
// payload to `aiman memory hook --vendor <v> --event <e>` under timeout 5,
// passes that command's stdout through and always exits 0.
//
// Contract assumed (identifiers M4 adds in internal/agenthook/memory_hook.go):
//
//	const MemoryHookMarker = "memory-hook.sh" // ~/.aiman/hooks/memory-hook.sh
//	Options.MemoryHooks bool                  // memory.enabled; false removes the script and only aiman's memory groups
//	func MemoryHookOutput(vendor, event, text string) ([]byte, error)
//	    // claude, codex, grok, qwen: {"hookSpecificOutput":{"hookEventName":event,"additionalContext":text}}
//	    // text:                      text as it is
//	    // empty text: empty output, no error; an unknown vendor: an error
//
// The hook command each agent runs is `<home>/.aiman/hooks/memory-hook.sh
// <vendor> <Event>`, one group per event, matching every source or tool:
//
//	Claude ~/.claude/settings.json   SessionStart, PreCompact, Stop, SessionEnd
//	Codex  ~/.codex/hooks.json       SessionStart, PreCompact, Stop, SessionEnd
//	Qwen   ~/.qwen/settings.json     SessionStart, PreCompact, Stop, SessionEnd
//	Grok   ~/.grok/hooks/aiman.json  SessionStart, Stop, SessionEnd
//
// None for Copilot, Cursor, agy, Muse or Kilo. The Pi extension and the
// OpenCode plugin (piExtension, OpenCodePluginSource) run
// `aiman memory hook --vendor text --event <Event>` in a child process while
// ~/.aiman/hooks/memory-hook.sh exists (the plugin's on switch; OpenCode's
// options.memory === false also turns it off): SessionStart on Pi's
// session_start and OpenCode's first event of a session, delivering a
// non-empty output that starts with "[aiman] memory:" to the agent (Pi
// sendMessage with customType "aiman-memory"; OpenCode ctx.session.prompt for
// the session), Stop on Pi's agent_settled and OpenCode's
// session.execution.succeeded|failed|interrupted, SessionEnd on Pi's
// session_shutdown and OpenCode's cleanup.
//
// Run: go test ./internal/agenthook -run TestMemoryHook

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func memHookInstall(t *testing.T, home string, on bool, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := EnsureOnHostWith(home, Options{MemoryHooks: on}); err != nil {
		t.Fatal(err)
	}
}

func memHookScriptPath(home string) string {
	return filepath.Join(home, ".aiman", "hooks", MemoryHookMarker)
}

// memHookGroups returns the groups under hooks[event] that run the memory hook.
func memHookGroups(t *testing.T, path, event string) []map[string]any {
	t.Helper()
	hooks, _ := readJSONMap(t, path)["hooks"].(map[string]any)
	arr, _ := hooks[event].([]any)
	var out []map[string]any
	for _, g := range arr {
		if commandHasMarker(g, MemoryHookMarker) {
			m, _ := g.(map[string]any)
			out = append(out, m)
		}
	}
	return out
}

var memHookVendorFiles = []struct {
	vendor, path string
	events       []string
}{
	{"claude", ".claude/settings.json", []string{"SessionStart", "PreCompact", "Stop", "SessionEnd"}},
	{"codex", ".codex/hooks.json", []string{"SessionStart", "PreCompact", "Stop", "SessionEnd"}},
	{"qwen", ".qwen/settings.json", []string{"SessionStart", "PreCompact", "Stop", "SessionEnd"}},
	{"grok", ".grok/hooks/aiman.json", []string{"SessionStart", "Stop", "SessionEnd"}},
}

var memHookAgentDirs = []string{".claude", ".codex", ".qwen", ".grok"}

func TestMemoryHookScriptContent(t *testing.T) {
	home := t.TempDir()
	memHookInstall(t, home, true)
	body, err := os.ReadFile(memHookScriptPath(home))
	if err != nil {
		t.Fatalf("memory hook script not written: %v", err)
	}
	script := string(body)
	for _, want := range []string{
		`[ "${AIMAN_ENV:-}" = 1 ] || exit 0`,
		`[ -n "${AIMAN_ID:-}" ] || exit 0`,
		"timeout 5",
		"memory hook --vendor",
		"--event",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q:\n%s", want, script)
		}
	}
	fi, err := os.Stat(memHookScriptPath(home))
	if err != nil || fi.Mode().Perm()&0o100 == 0 {
		t.Fatalf("script mode %v %v, want executable", fi, err)
	}
}

type memHookRun struct {
	code   int
	stdout string
	args   string // the fake aiman's argv, "" when it never ran
	stdin  string
}

// runMemHookScript runs the installed script with a fake aiman that records
// its argv and stdin, prints out and exits aimanExit.
func runMemHookScript(t *testing.T, home string, env []string, args []string, payload, out string, aimanExit int) memHookRun {
	t.Helper()
	binDir := filepath.Join(home, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	argsFile := filepath.Join(home, "aiman-args")
	stdinFile := filepath.Join(home, "aiman-stdin")
	outFile := filepath.Join(home, "aiman-out")
	_ = os.Remove(argsFile)
	_ = os.Remove(stdinFile)
	if err := os.WriteFile(outFile, []byte(out), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := "#!/bin/sh\necho \"$@\" > " + argsFile + "\ncat > " + stdinFile + "\ncat " + outFile + "\nexit " + itoa(aimanExit) + "\n"
	bin := filepath.Join(binDir, "aiman")
	if err := os.WriteFile(bin, []byte(fake), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", append([]string{memHookScriptPath(home)}, args...)...) //nolint:gosec // G204: test script
	cmd.Env = append([]string{"HOME=" + home, "PATH=" + binDir + ":/usr/bin:/bin", "AIMAN_BIN_PATH=" + bin}, env...)
	cmd.Stdin = strings.NewReader(payload)
	stdout, err := cmd.Output()
	var res memHookRun
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		res.code = exit.ExitCode()
	default:
		t.Fatal(err)
	}
	res.stdout = string(stdout)
	a, _ := os.ReadFile(argsFile)  //nolint:gosec // G304: test temp dir
	s, _ := os.ReadFile(stdinFile) //nolint:gosec // G304: test temp dir
	res.args = strings.TrimSpace(string(a))
	res.stdin = string(s)
	return res
}

const memHookPayload = `{"session_id":"x","hook_event_name":"SessionStart","source":"startup","cwd":"/w"}`

var memHookSessionEnv = []string{"AIMAN_ENV=1", "AIMAN_ID=s1"}

func TestMemoryHookScriptOutsideASessionCallsNothing(t *testing.T) {
	home := t.TempDir()
	memHookInstall(t, home, true)
	for _, env := range [][]string{
		nil,
		{"AIMAN_ENV=1"},
		{"AIMAN_ENV=1", "AIMAN_ID="},
		{"AIMAN_ID=s1"},
		{"AIMAN_ENV=0", "AIMAN_ID=s1"},
	} {
		r := runMemHookScript(t, home, env, []string{"claude", "SessionStart"}, memHookPayload, `{"x":1}`, 0)
		if r.code != 0 || r.args != "" || r.stdout != "" {
			t.Fatalf("env %v: exit %d, aiman %q, stdout %q; want 0, no call, nothing printed", env, r.code, r.args, r.stdout)
		}
	}
}

func TestMemoryHookScriptPassesVendorEventAndStdout(t *testing.T) {
	out := `{"hookSpecificOutput":{"hookEventName":"SessionStart","additionalContext":"[aiman] memory:\n- run make ci"}}`
	for _, c := range []struct{ vendor, event string }{
		{"claude", "SessionStart"},
		{"codex", "Stop"},
		{"qwen", "PreCompact"},
		{"grok", "SessionEnd"},
	} {
		t.Run(c.vendor+"/"+c.event, func(t *testing.T) {
			home := t.TempDir()
			memHookInstall(t, home, true)
			r := runMemHookScript(t, home, memHookSessionEnv, []string{c.vendor, c.event}, memHookPayload, out, 0)
			if r.code != 0 {
				t.Fatalf("exit %d", r.code)
			}
			want := "memory hook --vendor " + c.vendor + " --event " + c.event
			if r.args != want {
				t.Fatalf("aiman args %q, want %q", r.args, want)
			}
			if r.stdin != memHookPayload {
				t.Fatalf("aiman stdin %q, want the hook payload", r.stdin)
			}
			if r.stdout != out {
				t.Fatalf("stdout %q, want aiman's output passed through", r.stdout)
			}
		})
	}
}

func TestMemoryHookScriptAlwaysExitsZero(t *testing.T) {
	home := t.TempDir()
	memHookInstall(t, home, true)
	if r := runMemHookScript(t, home, memHookSessionEnv, []string{"claude", "Stop"}, memHookPayload, "", 3); r.code != 0 {
		t.Fatalf("aiman exit 3: script exit %d, want 0", r.code)
	}

	// No aiman anywhere: still 0 and nothing printed.
	cmd := exec.Command("/bin/sh", memHookScriptPath(home), "claude", "SessionStart") //nolint:gosec // G204: test script
	cmd.Env = append([]string{"HOME=" + home, "PATH=/usr/bin:/bin", "AIMAN_BIN_PATH=/nonexistent"}, memHookSessionEnv...)
	cmd.Stdin = strings.NewReader(memHookPayload)
	out, err := cmd.Output()
	if err != nil || len(out) != 0 {
		t.Fatalf("missing aiman: %v, stdout %q; want exit 0 and nothing printed", err, out)
	}
}

func TestMemoryHookScriptRemovedWhenOff(t *testing.T) {
	home := t.TempDir()
	memHookInstall(t, home, true)
	memHookInstall(t, home, false)
	if _, err := os.Stat(memHookScriptPath(home)); !os.IsNotExist(err) {
		t.Fatalf("memory hook script still there with memory off: %v", err)
	}
}

func TestMemoryHookInstallsGroupsPerVendor(t *testing.T) {
	home := t.TempDir()
	memHookInstall(t, home, true, memHookAgentDirs...)
	for _, c := range memHookVendorFiles {
		t.Run(c.vendor, func(t *testing.T) {
			path := filepath.Join(home, c.path)
			for _, event := range c.events {
				groups := memHookGroups(t, path, event)
				if len(groups) != 1 {
					t.Fatalf("%s %s: %d memory groups, want 1", c.path, event, len(groups))
				}
				if !allToolsMatcher(groups[0]) {
					t.Errorf("%s %s: matcher %v, want every source", c.path, event, groups[0]["matcher"])
				}
				want := memHookScriptPath(home) + " " + c.vendor + " " + event
				if cmd := toString(groups[0]); !strings.Contains(cmd, want) {
					t.Errorf("%s %s: group %s, want command %q", c.path, event, cmd, want)
				}
			}
		})
	}
}

// Grok gets no PreCompact memory group: aiman registers no PreCompact for it.
func TestMemoryHookGrokHasNoPreCompact(t *testing.T) {
	home := t.TempDir()
	memHookInstall(t, home, true, ".grok")
	if n := len(memHookGroups(t, filepath.Join(home, ".grok/hooks/aiman.json"), "PreCompact")); n != 0 {
		t.Fatalf("grok: %d PreCompact memory groups, want 0", n)
	}
}

func TestMemoryHookNotInstalledForOtherAgents(t *testing.T) {
	home := t.TempDir()
	memHookInstall(t, home, true, ".copilot", ".cursor", ".gemini", ".config/muse", ".config/kilo")
	for _, dir := range []string{".copilot", ".cursor", ".gemini", ".config/muse", ".config/kilo"} {
		_ = filepath.WalkDir(filepath.Join(home, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return nil
			}
			body, _ := os.ReadFile(path) //nolint:gosec // G304: test temp dir
			if strings.Contains(string(body), MemoryHookMarker) {
				t.Errorf("%s runs the memory hook", path)
			}
			return nil
		})
	}
}

const memHookUserHooks = `{"hooks":{"SessionStart":[{"matcher":"startup","hooks":[{"type":"command","command":"/usr/local/bin/hello.sh"}]}],"Stop":[{"hooks":[{"type":"command","command":"/usr/local/bin/notify.sh"}]}]}}`

func TestMemoryHookInstallKeepsUserEntriesAndIsIdempotent(t *testing.T) {
	for _, c := range memHookVendorFiles {
		if c.vendor == "grok" {
			continue // aiman owns the whole grok hooks file
		}
		t.Run(c.vendor, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, c.path)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(memHookUserHooks), 0o600); err != nil {
				t.Fatal(err)
			}
			memHookInstall(t, home, true)
			memHookInstall(t, home, true)
			for _, event := range c.events {
				if n := len(memHookGroups(t, path, event)); n != 1 {
					t.Fatalf("after two installs: %s %d memory groups, want 1", event, n)
				}
			}
			doc := toString(readJSONMap(t, path))
			for _, user := range []string{"/usr/local/bin/hello.sh", "/usr/local/bin/notify.sh"} {
				if !strings.Contains(doc, user) {
					t.Errorf("install dropped the user's hook %s", user)
				}
			}
		})
	}
}

// memory.enabled off removes only aiman's memory groups: the user's hooks,
// the session reporter and the steer hook stay.
func TestMemoryHookOffRemovesOnlyOurGroups(t *testing.T) {
	home := t.TempDir()
	for _, d := range memHookAgentDirs {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.WriteFile(settings, []byte(memHookUserHooks), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureOnHostWith(home, Options{MemoryHooks: true, SteerHooks: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureOnHostWith(home, Options{MemoryHooks: false, SteerHooks: true}); err != nil {
		t.Fatal(err)
	}
	for _, c := range memHookVendorFiles {
		for _, event := range append(append([]string{}, c.events...), "PreCompact") {
			if n := len(memHookGroups(t, filepath.Join(home, c.path), event)); n != 0 {
				t.Errorf("%s %s: %d memory groups left with memory off", c.path, event, n)
			}
		}
	}
	claude := toString(readJSONMap(t, settings))
	for _, keep := range []string{"/usr/local/bin/hello.sh", "/usr/local/bin/notify.sh", Marker, SteerHookMarker} {
		if !strings.Contains(claude, keep) {
			t.Errorf("memory off dropped %q from Claude's settings", keep)
		}
	}
}

func TestMemoryHookOutputVendorShapes(t *testing.T) {
	const text = "[aiman] memory:\n- run <make ci> & \"push\""
	for _, vendor := range []string{"claude", "codex", "grok", "qwen"} {
		for _, event := range []string{"SessionStart", "PreCompact"} {
			out, err := MemoryHookOutput(vendor, event, text)
			if err != nil {
				t.Fatalf("%s %s: %v", vendor, event, err)
			}
			var got any
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatalf("%s: output is not JSON: %v\n%s", vendor, err, out)
			}
			want := map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": event, "additionalContext": text}}
			if toString(got) != toString(want) {
				t.Fatalf("%s %s: output %s, want %s", vendor, event, toString(got), toString(want))
			}
		}
	}
	out, err := MemoryHookOutput("text", "SessionStart", text)
	if err != nil || string(out) != text {
		t.Fatalf("text = %q %v, want the text as it is", out, err)
	}
	for _, vendor := range []string{"claude", "codex", "grok", "qwen", "text"} {
		if out, err := MemoryHookOutput(vendor, "SessionStart", ""); err != nil || len(out) != 0 {
			t.Errorf("%s with empty text = %q %v, want empty output", vendor, out, err)
		}
	}
	if _, err := MemoryHookOutput("cursor", "SessionStart", text); err == nil {
		t.Error("an unknown vendor gave no error")
	}
}

// Static checks that hold without node.
func TestMemoryHookPluginSources(t *testing.T) {
	for name, src := range map[string]string{"pi": piExtension, "opencode": OpenCodePluginSource} {
		for _, word := range []string{"memory", "hook", "--vendor", "text", "--event", "SessionStart", "Stop", "SessionEnd"} {
			if !regexp.MustCompile(`["']` + regexp.QuoteMeta(word) + `["']`).MatchString(src) {
				t.Errorf("%s source lacks the argument %q", name, word)
			}
		}
		if !strings.Contains(src, MemoryHookMarker) {
			t.Errorf("%s source does not check for %s (its on switch)", name, MemoryHookMarker)
		}
		if !strings.Contains(src, "[aiman] memory:") {
			t.Errorf("%s source does not check the recall output's prefix", name)
		}
		if strings.Contains(src, "execSync") || strings.Contains(src, "spawnSync") {
			t.Errorf("%s source runs aiman on the event thread", name)
		}
	}
	if !strings.Contains(piExtension, `"aiman-memory"`) {
		t.Error(`pi extension does not send the recall as customType "aiman-memory"`)
	}
	if !regexp.MustCompile(`opts\.memory\s*===\s*false`).MatchString(OpenCodePluginSource) {
		t.Error("opencode plugin does not honour options.memory === false")
	}
	for _, s := range []string{"memory hook", "aiman-memory"} {
		if strings.Contains(kiloPlugin, s) {
			t.Errorf("kilo plugin mentions %q; it gets no memory code", s)
		}
	}
}

const memHookRecallText = `[aiman] memory:\n- run make ci before every commit`

// memHookFakeAiman logs `memory hook` calls (argv) to log and answers the
// SessionStart recall with memHookRecallText; any other call prints nothing.
func memHookFakeAiman(t *testing.T, dir, log string) string {
	t.Helper()
	bin := filepath.Join(dir, "fake-aiman")
	script := `#!/bin/sh
case "$1 $2" in
"memory hook")
  echo "memory $*" >> ` + log + `
  cat > /dev/null
  case "$*" in
  *"--event SessionStart"*) printf '%b' '` + memHookRecallText + `' ;;
  esac
  ;;
*)
  cat > /dev/null
  ;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

const memHookWait = `
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const read = () => (fs.existsSync(log) ? fs.readFileSync(log, "utf8") : "");
const until = async (pred, ms) => {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    if (pred()) return true;
    await sleep(50);
  }
  return false;
};
setTimeout(() => process.exit(3), 20000);
`

const piMemoryHarness = `import fs from "node:fs";
const [ext, log] = process.argv.slice(2);
const mod = await import(ext);
const handlers = {};
const pi = {
  on: (ev, h) => { (handlers[ev] ||= []).push(h); return () => {}; },
  sendMessage: async (message, options) => {
    fs.appendFileSync(log, "send " + JSON.stringify({ message, options }) + "\n");
  },
};
mod.default(pi);
const ctx = {
  sessionManager: {
    getSessionId: () => "01a18182-808d-7087-a9b4-a7a8665626b3",
    getSessionFile: () => "/home/u/.pi/agent/sessions/--w--/2026_01a18182.jsonl",
    getSessionName: () => undefined,
  },
  isIdle: () => true,
};
` + memHookWait + `
for (const h of handlers["session_start"] || []) h({ type: "session_start", reason: "startup" }, ctx);
await until(() => /aiman-memory/.test(read()), 3000);
await sleep(300);
fs.appendFileSync(log, "mark settled\n");
for (const h of handlers["agent_start"] || []) h({ type: "agent_start" }, ctx);
for (const h of handlers["agent_settled"] || []) h({ type: "agent_settled" }, ctx);
await until(() => /--event Stop/.test(read()), 3000);
await sleep(300);
fs.appendFileSync(log, "mark shutdown\n");
for (const h of handlers["session_shutdown"] || []) h({ type: "session_shutdown", reason: "quit" }, ctx);
await until(() => /--event SessionEnd/.test(read()), 3000);
await sleep(300);
process.exit(0);
`

const openCodeMemoryHarness = `import fs from "node:fs";
const [plugin, log, memoryOpt] = process.argv.slice(2);
const mod = await import(plugin);
let push;
const queue = [];
async function* events() {
  for (;;) {
    if (queue.length) { yield queue.shift(); continue; }
    await new Promise((r) => { push = r; });
  }
}
const emit = (e) => { queue.push(e); if (push) { const p = push; push = null; p(); } };
const ctx = {
  options: memoryOpt === "off" ? { steer: false, memory: false } : { steer: false },
  event: { subscribe: () => events() },
  session: {
    prompt: async (arg) => {
      fs.appendFileSync(log, "send " + JSON.stringify(arg) + "\n");
    },
    hook: async () => null,
  },
};
const cleanup = mod.default.setup(ctx);
` + memHookWait + `
emit({ type: "session.created", properties: { info: { id: "ses_mem1", title: "t" } } });
await until(() => /send /.test(read()), 3000);
await sleep(500);
fs.appendFileSync(log, "mark settled\n");
emit({ type: "session.execution.started", properties: { sessionID: "ses_mem1" } });
emit({ type: "session.execution.succeeded", properties: { sessionID: "ses_mem1" } });
await until(() => /--event Stop/.test(read()), 3000);
await sleep(300);
fs.appendFileSync(log, "mark shutdown\n");
if (typeof cleanup === "function") cleanup();
await until(() => /--event SessionEnd/.test(read()), 3000);
await sleep(300);
process.exit(0);
`

type memPluginRun struct{ start, settled, shutdown []string }

// runMemPlugin runs a harness against the plugin source with a fake aiman.
// on writes ~/.aiman/hooks/memory-hook.sh first, the plugins' on switch.
func runMemPlugin(t *testing.T, node string, nodeArgs []string, source, sourceName, harness string, on bool, extra ...string) memPluginRun {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(filepath.Join(home, ".aiman", "hooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if on {
		if err := os.WriteFile(filepath.Join(home, ".aiman", "hooks", MemoryHookMarker), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	src := filepath.Join(dir, sourceName)
	if err := os.WriteFile(src, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	h := filepath.Join(dir, "harness.mjs")
	if err := os.WriteFile(h, []byte(harness), 0o600); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(dir, "log")
	bin := memHookFakeAiman(t, dir, log)
	args := append(append(append([]string{}, nodeArgs...), h, src, log), extra...)
	cmd := exec.Command(node, args...) //nolint:gosec // G204: test harness
	cmd.Env = append(os.Environ(), "HOME="+home, "AIMAN_ENV=1", "AIMAN_ID=s1", "AIMAN_BIN_PATH="+bin)
	if out, err := cmd.CombinedOutput(); err != nil {
		body, _ := os.ReadFile(log) //nolint:gosec // G304: test temp dir
		t.Fatalf("harness: %v\n%s\nlog:\n%s", err, out, body)
	}
	body, _ := os.ReadFile(log) //nolint:gosec // G304: test temp dir
	var run memPluginRun
	phase := &run.start
	for _, line := range strings.Split(strings.TrimRight(string(body), "\n"), "\n") {
		switch line {
		case "":
			continue
		case "mark settled":
			phase = &run.settled
			continue
		case "mark shutdown":
			phase = &run.shutdown
			continue
		}
		*phase = append(*phase, line)
	}
	return run
}

func memLines(lines []string, prefix string) []string {
	var out []string
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			out = append(out, l)
		}
	}
	return out
}

func checkMemPluginRun(t *testing.T, run memPluginRun, sendOK func(string) bool) {
	t.Helper()
	calls := memLines(run.start, "memory ")
	if len(calls) != 1 || !strings.Contains(calls[0], "memory hook --vendor text --event SessionStart") {
		t.Fatalf("session start: calls %v, want one aiman memory hook --vendor text --event SessionStart", calls)
	}
	sends := memLines(run.start, "send ")
	if len(sends) != 1 || !strings.Contains(sends[0], "run make ci before every commit") || !sendOK(sends[0]) {
		t.Fatalf("session start: sends %v, want the recalled text delivered once", sends)
	}
	if calls := memLines(run.settled, "memory "); len(calls) != 1 || !strings.Contains(calls[0], "--vendor text --event Stop") {
		t.Fatalf("turn settled: calls %v, want one --event Stop", calls)
	}
	if s := memLines(run.settled, "send "); len(s) != 0 {
		t.Fatalf("a retain delivered text to the agent: %v", s)
	}
	if calls := memLines(run.shutdown, "memory "); len(calls) != 1 || !strings.Contains(calls[0], "--vendor text --event SessionEnd") {
		t.Fatalf("shutdown: calls %v, want one --event SessionEnd", calls)
	}
}

func TestMemoryHookPiExtension(t *testing.T) {
	node := requireNodeTS(t)
	run := runMemPlugin(t, node, []string{"--experimental-strip-types", "--no-warnings"},
		piExtension, "aiman-native-session.mts", piMemoryHarness, true)
	checkMemPluginRun(t, run, func(line string) bool { return strings.Contains(line, `"customType":"aiman-memory"`) })
}

func TestMemoryHookOpenCodePlugin(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	run := runMemPlugin(t, node, []string{"--no-warnings"}, OpenCodePluginSource, "server.mjs", openCodeMemoryHarness, true)
	checkMemPluginRun(t, run, func(line string) bool { return strings.Contains(line, "ses_mem1") })
}

// Without the script (memory.enabled off) neither plugin runs aiman memory;
// OpenCode's options.memory false does the same. Nothing happens, so each
// harness waits out its steps (about 10s) and still exits 0.
func TestMemoryHookPluginsOffCallNothing(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	runs := map[string]func() memPluginRun{
		"opencode script absent": func() memPluginRun {
			return runMemPlugin(t, node, []string{"--no-warnings"}, OpenCodePluginSource, "server.mjs", openCodeMemoryHarness, false)
		},
		"opencode memory false": func() memPluginRun {
			return runMemPlugin(t, node, []string{"--no-warnings"}, OpenCodePluginSource, "server.mjs", openCodeMemoryHarness, true, "off")
		},
	}
	if memNodeStripsTypes(t, node) {
		runs["pi script absent"] = func() memPluginRun {
			return runMemPlugin(t, node, []string{"--experimental-strip-types", "--no-warnings"},
				piExtension, "aiman-native-session.mts", piMemoryHarness, false)
		}
	}
	for name, run := range runs {
		r := run()
		all := append(append(append([]string{}, r.start...), r.settled...), r.shutdown...)
		if c := memLines(all, "memory "); len(c) != 0 {
			t.Errorf("%s: aiman memory ran: %v", name, c)
		}
		if s := memLines(all, "send "); len(s) != 0 {
			t.Errorf("%s: text reached the agent: %v", name, s)
		}
	}
}

func memNodeStripsTypes(t *testing.T, node string) bool {
	t.Helper()
	probe := filepath.Join(t.TempDir(), "probe.mts")
	if err := os.WriteFile(probe, []byte("const n: number = 1; console.log(n);\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(node, "--experimental-strip-types", "--no-warnings", probe).CombinedOutput() //nolint:gosec // G204: test probe
	return err == nil && strings.TrimSpace(string(out)) == "1"
}
