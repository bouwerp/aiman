package agenthook

// Acceptance tests for the steer-inject design (piece P3). Do not edit.
//
// Design: .aiman_design_steer.md rev 2 (Contract row "Pi extension, OpenCode
// plugin", Decisions 8, 12, 17). The Pi extension and the OpenCode plugin
// watch ~/.aiman/steer/pending for create and modify events on their own
// session's flag, claim in a child process (`aiman steer claim --hook text`,
// never on the event thread), hand the text to the agent's steer API, and ack
// only after that call returned. Kilo waits for a live mid-turn check.
//
// Contract assumed:
//
//	piExtension          (plugin.go)          the Pi extension source
//	OpenCodePluginSource (opencode_plugin.go) the OpenCode 2 plugin source
//	kiloPlugin           (plugin.go)          unchanged: no steer code
//
// `aiman steer claim --hook text` prints {"lease":"…","ids":[…],"text":"…"}
// (empty text when nothing is claimable) and does not ack; the plugin acks
// with `aiman steer ack <lease>` (piece P2's CLI). The aiman binary is
// AIMAN_BIN_PATH, else aiman, as the reporters already use.
//
// Pi: pi.sendMessage(message, {deliverAs: "steer", …}) with the text in the
// message. OpenCode: ctx.session.prompt({…, delivery: "steer"}) naming the
// session the plugin last saw and carrying the text.

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const steerPluginText = `[aiman] notes queued for you while you worked:\nrebase on main`

// steerFakeAiman answers steer claim with an empty claim until modeFile
// exists, then once with lease L9 (removing the session's flag, as serve
// does, and modeFile, so later claims are empty again), and logs claims and
// acks to log.
func steerFakeAiman(t *testing.T, dir, log, modeFile string) string {
	t.Helper()
	bin := filepath.Join(dir, "fake-aiman")
	script := `#!/bin/sh
case "$1 $2" in
"steer claim")
  echo "claim $*" >> ` + log + `
  if [ -f ` + modeFile + ` ]; then
    rm -f "$HOME/.aiman/steer/pending/$AIMAN_ID" ` + modeFile + `
    printf '%s\n' '{"lease":"L9","ids":[1],"text":"` + steerPluginText + `"}'
  else
    printf '%s\n' '{"lease":"","ids":[],"text":""}'
  fi
  ;;
"steer ack")
  echo "ack $*" >> ` + log + `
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

// steerWatchSteps is the part of both harnesses that drives the flag
// directory: a flag for another session, a create of this session's flag
// while serve has nothing claimable, then a modify of it once serve has a
// note. Markers in the log split the phases.
const steerWatchSteps = `
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const read = () => (fs.existsSync(log) ? fs.readFileSync(log, "utf8") : "");
const count = (re) => (read().match(re) || []).length;
const until = async (pred, ms) => {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    if (pred()) return true;
    await sleep(50);
  }
  return false;
};
setTimeout(() => process.exit(3), 20000);
const flag = path.join(pending, process.env.AIMAN_ID);
await sleep(400);
fs.writeFileSync(path.join(pending, "other-session"), "");
await sleep(600);
fs.appendFileSync(log, "mark created\n");
fs.writeFileSync(flag, "");
await until(() => count(/^claim /gm) >= 1, 5000);
await sleep(500);
fs.appendFileSync(log, "mark modify\n");
fs.writeFileSync(modeFile, "");
fs.writeFileSync(flag, "x");
await until(() => count(/^ack /gm) >= 1, 5000);
await sleep(200);
`

const piSteerHarness = `import fs from "node:fs";
import path from "node:path";
const [ext, log, modeFile, pending] = process.argv.slice(2);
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
  isIdle: () => false,
};
for (const h of handlers["session_start"] || []) h({ type: "session_start", reason: "startup" }, ctx);
for (const h of handlers["agent_start"] || []) h({ type: "agent_start" }, ctx);
` + steerWatchSteps + `
for (const h of handlers["session_shutdown"] || []) h({ type: "session_shutdown", reason: "quit" }, ctx);
process.exit(0);
`

const openCodeSteerHarness = `import fs from "node:fs";
import path from "node:path";
const [plugin, log, modeFile, pending] = process.argv.slice(2);
const mod = await import(plugin);
async function* events() {
  yield { type: "session.created", properties: { info: { id: "ses_steer1", title: "t" } } };
  yield { type: "session.execution.started", properties: { sessionID: "ses_steer1" } };
  await new Promise(() => {});
}
const ctx = {
  options: {},
  event: { subscribe: () => events() },
  session: {
    prompt: async (arg) => {
      fs.appendFileSync(log, "send " + JSON.stringify(arg) + "\n");
    },
    hook: async () => null,
  },
};
const cleanup = mod.default.setup(ctx);
` + steerWatchSteps + `
if (typeof cleanup === "function") cleanup();
process.exit(0);
`

type steerPluginRun struct {
	created []string // log lines between "mark created" and "mark modify"
	before  []string // log lines before "mark created"
	after   []string // log lines after "mark modify"
}

func runSteerPlugin(t *testing.T, node string, nodeArgs []string, source, sourceName, harness string) steerPluginRun {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	pending := filepath.Join(home, ".aiman", "steer", "pending")
	if err := os.MkdirAll(pending, 0o700); err != nil {
		t.Fatal(err)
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
	modeFile := filepath.Join(dir, "mode-text")
	bin := steerFakeAiman(t, dir, log, modeFile)
	args := append(append([]string{}, nodeArgs...), h, src, log, modeFile, pending)
	cmd := exec.Command(node, args...)
	cmd.Env = append(os.Environ(), "HOME="+home, "AIMAN_ENV=1", "AIMAN_ID=s1", "AIMAN_BIN_PATH="+bin)
	if out, err := cmd.CombinedOutput(); err != nil {
		body, _ := os.ReadFile(log) //nolint:gosec // G304: test temp dir
		t.Fatalf("harness: %v\n%s\nlog:\n%s", err, out, body)
	}
	body, err := os.ReadFile(log) //nolint:gosec // G304: test temp dir
	if err != nil {
		t.Fatal(err)
	}
	var run steerPluginRun
	phase := &run.before
	for _, line := range strings.Split(strings.TrimRight(string(body), "\n"), "\n") {
		switch line {
		case "mark created":
			phase = &run.created
			continue
		case "mark modify":
			phase = &run.after
			continue
		}
		*phase = append(*phase, line)
	}
	return run
}

func linesWith(lines []string, prefix string) []string {
	var out []string
	for _, l := range lines {
		if strings.HasPrefix(l, prefix) {
			out = append(out, l)
		}
	}
	return out
}

func indexWith(lines []string, prefix string) int {
	for i, l := range lines {
		if strings.HasPrefix(l, prefix) {
			return i
		}
	}
	return -1
}

// checkSteerPluginRun holds what both plugins must do; sendOK checks the one
// steer call's logged argument.
func checkSteerPluginRun(t *testing.T, run steerPluginRun, sendOK func(string) bool) {
	t.Helper()
	if c := linesWith(run.before, "claim "); len(c) != 0 {
		t.Fatalf("claimed before this session's flag existed (another session's flag?): %v", c)
	}
	claims := linesWith(run.created, "claim ")
	if len(claims) == 0 {
		t.Fatalf("creating the flag started no claim; log %v", run.created)
	}
	for _, c := range claims {
		if !strings.Contains(c, "steer claim --hook text") {
			t.Fatalf("claim %q, want aiman steer claim --hook text", c)
		}
	}
	if s := linesWith(run.created, "send "); len(s) != 0 {
		t.Fatalf("an empty claim reached the agent: %v", s)
	}
	if a := linesWith(run.created, "ack "); len(a) != 0 {
		t.Fatalf("an empty claim was acked: %v", a)
	}

	// Modify, not create: the flag already existed (Decision 12).
	claim, send, ack := indexWith(run.after, "claim "), indexWith(run.after, "send "), indexWith(run.after, "ack ")
	if claim < 0 || send < 0 || ack < 0 {
		t.Fatalf("modifying the flag: claim %d send %d ack %d; log %v", claim, send, ack, run.after)
	}
	if !(claim < send && send < ack) {
		t.Fatalf("order claim %d, send %d, ack %d; the ack must follow the steer call: %v", claim, send, ack, run.after)
	}
	sends := linesWith(run.after, "send ")
	if len(sends) != 1 {
		t.Fatalf("steer calls %v, want exactly one", sends)
	}
	if !strings.Contains(sends[0], "rebase on main") || !sendOK(sends[0]) {
		t.Fatalf("steer call %s", sends[0])
	}
	acks := linesWith(run.after, "ack ")
	if len(acks) != 1 || !strings.Contains(acks[0], "steer ack") || !strings.Contains(acks[0], "L9") {
		t.Fatalf("acks %v, want one aiman steer ack with lease L9", acks)
	}
}

var (
	deliverAsSteer = regexp.MustCompile(`"deliverAs":"steer"`)
	deliverySteer  = regexp.MustCompile(`"delivery":"steer"`)
)

func TestSteerPluginPiExtension(t *testing.T) {
	node := requireNodeTS(t)
	run := runSteerPlugin(t, node, []string{"--experimental-strip-types", "--no-warnings"},
		piExtension, "aiman-native-session.mts", piSteerHarness)
	checkSteerPluginRun(t, run, func(line string) bool { return deliverAsSteer.MatchString(line) })
}

func TestSteerPluginOpenCode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	run := runSteerPlugin(t, node, []string{"--no-warnings"}, OpenCodePluginSource, "server.mjs", openCodeSteerHarness)
	checkSteerPluginRun(t, run, func(line string) bool {
		return deliverySteer.MatchString(line) && strings.Contains(line, "ses_steer1")
	})
}

// Static checks that hold without node: both sources watch the pending
// directory, claim with --hook text in a child process and use the steer API.
func TestSteerPluginSourcesWatchAndClaim(t *testing.T) {
	pendingDir := regexp.MustCompile(`steer["'/,\s]+pending`)
	for name, src := range map[string]string{"pi": piExtension, "opencode": OpenCodePluginSource} {
		if !strings.Contains(src, "watch(") {
			t.Errorf("%s source does not watch the flag directory", name)
		}
		for _, word := range []string{"claim", "--hook", "text", "ack"} {
			if !regexp.MustCompile(`["']` + regexp.QuoteMeta(word) + `["']`).MatchString(src) {
				t.Errorf("%s source lacks the argument %q", name, word)
			}
		}
		if !pendingDir.MatchString(src) {
			t.Errorf("%s source does not name the steer/pending directory", name)
		}
		if strings.Contains(src, "execSync") || strings.Contains(src, "spawnSync") {
			t.Errorf("%s source claims on the event thread", name)
		}
	}
	if !regexp.MustCompile(`deliverAs:\s*["']steer["']`).MatchString(piExtension) {
		t.Error(`pi extension does not call sendMessage with deliverAs: "steer"`)
	}
	if !regexp.MustCompile(`delivery:\s*["']steer["']`).MatchString(OpenCodePluginSource) {
		t.Error(`opencode plugin does not prompt with delivery: "steer"`)
	}
}

// Kilo stays typed until a live mid-turn check passes (Decision 8).
func TestSteerPluginKiloUnchanged(t *testing.T) {
	for _, s := range []string{"steer", "pending", "promptAsync"} {
		if strings.Contains(kiloPlugin, s) {
			t.Errorf("kilo plugin mentions %q; it must not claim steering notes yet", s)
		}
	}
}
