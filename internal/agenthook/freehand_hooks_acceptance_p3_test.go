// Acceptance tests for the FreeHand design (piece P3). Do not edit.
//
// FreeHand formats are from microsoft/FreeHand tag v0.1.1 (commit 26ec14cd):
//   - src/freehand/hooks.py: hooks live in ~/.freehand/config.json under
//     "hooks", keyed by event (on_session_start, pre_bash, post_bash,
//     post_turn). An event's value is a string, an object or a list of
//     either; an object is {"command": str, "timeout_s": number} (default 15,
//     clamped to 1..120). Each hook runs with shell=True, capture_output=True,
//     and gets {"event": <event>, **payload} on stdin. pre_bash is blocking:
//     a timeout or non-zero exit refuses the command. Because output is
//     captured, a hook that leaves a child holding stdout open runs into its
//     timeout. Payloads: on_session_start {session, cwd}; pre_bash {session,
//     cwd, command}; post_bash {session, cwd, command, exit_code, duration_s}.
//   - src/freehand/control.py: post_turn {session, cwd, status, elapsed_s}.
//   - src/freehand/session.py: read_settings refuses a config.json that is
//     not a JSON object, and the CLI will not start with one.

package agenthook

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/domain"
)

// fhp3Commands returns every command configured for event, in any of the
// forms FreeHand accepts, plus the object entries.
func fhp3Commands(t *testing.T, root map[string]any, event string) (cmds []string, objs []map[string]any) {
	t.Helper()
	hooks, _ := root["hooks"].(map[string]any)
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			cmds = append(cmds, x)
		case map[string]any:
			if c, ok := x["command"].(string); ok {
				cmds = append(cmds, c)
				objs = append(objs, x)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(hooks[event])
	return cmds, objs
}

// fhp3Ours returns the object entries for event whose command runs the reporter.
func fhp3Ours(t *testing.T, root map[string]any, event, reporter string) []map[string]any {
	t.Helper()
	cmds, objs := fhp3Commands(t, root, event)
	var out []map[string]any
	for _, o := range objs {
		if c, _ := o["command"].(string); strings.Contains(c, reporter) {
			out = append(out, o)
		}
	}
	n := 0
	for _, c := range cmds {
		if strings.Contains(c, reporter) {
			n++
		}
	}
	if n != len(out) {
		t.Errorf("%s: the reporter must be an object entry {command, timeout_s}, got %v", event, root["hooks"])
	}
	return out
}

func fhp3ReadConfig(t *testing.T, home string) (map[string]any, []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(home, ".freehand", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatalf("config.json is not JSON: %v\n%s", err, raw)
	}
	return root, raw
}

// fhp3EmptyPath leaves no freehand binary on PATH.
func fhp3EmptyPath(t *testing.T) {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
}

func TestFreehandHooksReporterPath(t *testing.T) {
	home := t.TempDir()
	want := filepath.Join(home, ".aiman", "hooks", "freehand-report.sh")
	if got := FreehandReporterPath(home); got != want {
		t.Fatalf("FreehandReporterPath = %q, want %q", got, want)
	}
}

func TestFreehandHooksInstallMergesConfig(t *testing.T) {
	fhp3EmptyPath(t)
	home := t.TempDir()
	mustMkdir(t, filepath.Join(home, ".freehand"))
	user := `{
  "model": "claude-opus-5-5",
  "projects": {"/p": "trusted"},
  "hooks": {
    "pre_bash": ["~/.freehand/hooks/check.sh"],
    "post_turn": {"command": "~/notify.sh", "timeout_s": 5},
    "post_bash": [{"command": "~/log.sh"}]
  }
}
`
	path := filepath.Join(home, ".freehand", "config.json")
	if err := os.WriteFile(path, []byte(user), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureOnHostWith(home, Options{}); err != nil {
		t.Fatalf("EnsureOnHostWith: %v", err)
	}
	reporter := FreehandReporterPath(home)
	root, first := fhp3ReadConfig(t, home)

	if root["model"] != "claude-opus-5-5" {
		t.Errorf("model lost: %v", root["model"])
	}
	if p, _ := root["projects"].(map[string]any); p["/p"] != "trusted" {
		t.Errorf("projects lost: %v", root["projects"])
	}
	for _, ev := range []string{"on_session_start", "pre_bash", "post_turn"} {
		ours := fhp3Ours(t, root, ev, reporter)
		if len(ours) != 1 {
			t.Fatalf("%s: want one reporter entry, got %d: %v", ev, len(ours), root["hooks"])
		}
	}
	pre := fhp3Ours(t, root, "pre_bash", reporter)[0]
	if ts, ok := pre["timeout_s"].(float64); !ok || ts != 2 {
		t.Errorf("pre_bash timeout_s = %v, want 2", pre["timeout_s"])
	}
	if ours := fhp3Ours(t, root, "post_bash", reporter); len(ours) != 0 {
		t.Errorf("post_bash must not run the reporter: %v", root["hooks"])
	}
	keep := map[string]string{
		"pre_bash":  "~/.freehand/hooks/check.sh",
		"post_turn": "~/notify.sh",
		"post_bash": "~/log.sh",
	}
	for ev, want := range keep {
		cmds, _ := fhp3Commands(t, root, ev)
		found := false
		for _, c := range cmds {
			if c == want {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: user hook %q lost: %v", ev, want, cmds)
		}
	}

	if _, err := EnsureOnHostWith(home, Options{}); err != nil {
		t.Fatalf("second EnsureOnHostWith: %v", err)
	}
	_, second := fhp3ReadConfig(t, home)
	if !bytes.Equal(first, second) {
		t.Errorf("second run changed config.json:\n%s\n---\n%s", first, second)
	}
}

func TestFreehandHooksReporterScriptInstalled(t *testing.T) {
	fhp3EmptyPath(t)
	home := t.TempDir()
	mustMkdir(t, filepath.Join(home, ".freehand"))
	if _, err := EnsureOnHostWith(home, Options{}); err != nil {
		t.Fatalf("EnsureOnHostWith: %v", err)
	}
	st, err := os.Stat(FreehandReporterPath(home))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm()&0o100 == 0 {
		t.Errorf("reporter mode = %v, want executable (0700)", st.Mode().Perm())
	}
}

func TestFreehandHooksCreatesConfigWhenMissing(t *testing.T) {
	fhp3EmptyPath(t)
	home := t.TempDir()
	mustMkdir(t, filepath.Join(home, ".freehand"))
	if _, err := EnsureOnHostWith(home, Options{}); err != nil {
		t.Fatalf("EnsureOnHostWith: %v", err)
	}
	root, _ := fhp3ReadConfig(t, home)
	if len(fhp3Ours(t, root, "on_session_start", FreehandReporterPath(home))) != 1 {
		t.Errorf("no on_session_start reporter: %v", root)
	}
}

// Decision 11: the binary on PATH is enough, and the file is created.
func TestFreehandHooksInstallWhenBinaryOnPath(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "freehand"), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil { //nolint:gosec // an executable test double
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	home := t.TempDir()
	if _, err := EnsureOnHostWith(home, Options{}); err != nil {
		t.Fatalf("EnsureOnHostWith: %v", err)
	}
	root, _ := fhp3ReadConfig(t, home)
	if len(fhp3Ours(t, root, "pre_bash", FreehandReporterPath(home))) != 1 {
		t.Errorf("no pre_bash reporter: %v", root)
	}
}

func TestFreehandHooksNothingWithoutFreehand(t *testing.T) {
	fhp3EmptyPath(t)
	home := t.TempDir()
	if _, err := EnsureOnHostWith(home, Options{}); err != nil {
		t.Fatalf("EnsureOnHostWith: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".freehand")); !os.IsNotExist(err) {
		t.Errorf("~/.freehand created on a host without FreeHand (err %v)", err)
	}
}

// FreeHand refuses to start with a config.json that is not a JSON object, so
// aiman must never rewrite one it cannot parse.
func TestFreehandHooksLeavesInvalidConfig(t *testing.T) {
	fhp3EmptyPath(t)
	home := t.TempDir()
	mustMkdir(t, filepath.Join(home, ".freehand"))
	path := filepath.Join(home, ".freehand", "config.json")
	broken := []byte("{\"hooks\": {\"pre_bash\": [\n")
	if err := os.WriteFile(path, broken, 0o600); err != nil {
		t.Fatal(err)
	}
	_, _ = EnsureOnHostWith(home, Options{}) // an error or a skip are both fine
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, broken) {
		t.Errorf("invalid config.json rewritten:\n%s", got)
	}
}

// fhp3FakeAiman reads its stdin, sleeps 5s, then records its arguments and
// stdin as <pid>.args and <pid>.json in dir.
func fhp3FakeAiman(t *testing.T, bin, dir string) string {
	t.Helper()
	path := filepath.Join(bin, "aiman")
	script := `#!/bin/sh
body=$(cat)
sleep 5
printf '%s' "$*" > "` + dir + `/$$.args"
printf '%s' "$body" > "` + dir + `/$$.tmp" && mv "` + dir + `/$$.tmp" "` + dir + `/$$.json"
`
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil { //nolint:gosec // an executable test double
		t.Fatal(err)
	}
	return path
}

// fhp3RunReporter runs the reporter the way FreeHand does: stdin piped and
// stdout and stderr captured until they close.
func fhp3RunReporter(t *testing.T, script, home, bin, aimanBin, payload string) time.Duration {
	t.Helper()
	cmd := exec.Command(script)
	cmd.Env = append(os.Environ(),
		"HOME="+home, "PATH="+bin+":/usr/bin:/bin", "AIMAN_BIN_PATH="+aimanBin,
		"AIMAN_ENV=1", "AIMAN_ID=sess-fh-p3")
	cmd.Stdin = strings.NewReader(payload)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.WaitDelay = 4 * time.Second
	start := time.Now()
	err := cmd.Run()
	took := time.Since(start)
	if err != nil {
		t.Fatalf("reporter: %v\n%s", err, out.String())
	}
	return took
}

func TestFreehandHooksReporterForwardsInBackground(t *testing.T) {
	fhp3EmptyPath(t)
	home := t.TempDir()
	mustMkdir(t, filepath.Join(home, ".freehand"))
	if _, err := EnsureOnHostWith(home, Options{}); err != nil {
		t.Fatalf("EnsureOnHostWith: %v", err)
	}
	script := FreehandReporterPath(home)
	bin := t.TempDir()
	logs := t.TempDir()
	aimanBin := fhp3FakeAiman(t, bin, logs)

	payloads := []string{
		`{"event":"pre_bash","session":"s1","cwd":"/w","command":"ls"}`,
		`{"event":"pre_bash","session":"s1","cwd":"/w","command":"pwd"}`,
	}
	for _, p := range payloads {
		// pre_bash is blocking with timeout_s 2: the reporter must return,
		// pipes closed, long before then.
		if took := fhp3RunReporter(t, script, home, bin, aimanBin, p); took >= 1500*time.Millisecond {
			t.Fatalf("reporter took %v; it must send in the background and exit at once", took)
		}
	}

	var bodies []string
	deadline := time.Now().Add(9 * time.Second)
	for time.Now().Before(deadline) {
		bodies, _ = filepath.Glob(filepath.Join(logs, "*.json"))
		if len(bodies) >= 2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(bodies) != 2 {
		t.Fatalf("fake aiman got %d reports, want 2", len(bodies))
	}
	seqByCmd := map[string]float64{}
	for _, b := range bodies {
		raw, err := os.ReadFile(b)
		if err != nil {
			t.Fatal(err)
		}
		args, err := os.ReadFile(strings.TrimSuffix(b, ".json") + ".args")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(args), "session report-agent-session --from-stdin") {
			t.Errorf("aiman args = %q", args)
		}
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("forwarded body is not JSON: %v\n%s", err, raw)
		}
		if m["event"] != "pre_bash" || m["session"] != "s1" || m["cwd"] != "/w" {
			t.Errorf("original payload not kept: %s", raw)
		}
		if m["vendor"] != "freehand" || m["source"] != SourceLifecycle {
			t.Errorf("vendor/source not stamped: %s", raw)
		}
		seq, ok := m["seq"].(float64)
		if !ok || seq <= 0 {
			t.Errorf("seq must be a positive JSON number: %s", raw)
		}
		cmd, _ := m["command"].(string)
		seqByCmd[cmd] = seq

		r := ExtractReport(raw)
		if r.ID != "s1" || r.Vendor != "freehand" || r.Source != SourceLifecycle ||
			r.State != domain.AgentStateWorking || r.Seq != int64(seq) {
			t.Errorf("ExtractReport(forwarded) = %+v", r)
		}
	}
	if seqByCmd["pwd"] <= seqByCmd["ls"] {
		t.Errorf("seq not monotonic: first %v, second %v", seqByCmd["ls"], seqByCmd["pwd"])
	}
}

func TestFreehandHooksPayloadSessionStart(t *testing.T) {
	raw := []byte(`{"event":"on_session_start","session":"abc123","cwd":"/w"}`)
	if got := ExtractNative(raw); got.ID != "abc123" {
		t.Errorf("ExtractNative id = %q, want abc123", got.ID)
	}
	r := ExtractReport(raw)
	if r.ID != "abc123" || r.State != domain.AgentStateIdle || r.Ended {
		t.Errorf("ExtractReport = %+v", r)
	}
}

func TestFreehandHooksPayloadStamped(t *testing.T) {
	r := ExtractReport([]byte(`{"event":"on_session_start","session":"abc123","cwd":"/w","vendor":"freehand","source":"lifecycle","seq":7}`))
	if r.ID != "abc123" || r.State != domain.AgentStateIdle || r.Source != SourceLifecycle || r.Vendor != "freehand" || r.Seq != 7 {
		t.Errorf("ExtractReport = %+v", r)
	}
}

func TestFreehandHooksPayloadPreBashWorking(t *testing.T) {
	r := ExtractReport([]byte(`{"event":"pre_bash","session":"s1","cwd":"/w","command":"ls"}`))
	if r.ID != "s1" || r.State != domain.AgentStateWorking || r.Ended {
		t.Errorf("ExtractReport = %+v", r)
	}
}

func TestFreehandHooksPayloadPostTurnIdle(t *testing.T) {
	for _, status := range []string{"ok", "error", "replied", "done"} {
		r := ExtractReport([]byte(`{"event":"post_turn","session":"s1","cwd":"/w","status":"` + status + `","elapsed_s":1.5}`))
		if r.ID != "s1" || r.State != domain.AgentStateIdle || r.Ended {
			t.Errorf("status %s: ExtractReport = %+v", status, r)
		}
	}
}

func TestFreehandHooksPayloadPostBashNoState(t *testing.T) {
	r := ExtractReport([]byte(`{"event":"post_bash","session":"s1","cwd":"/w","command":"ls","exit_code":0,"duration_s":0.1}`))
	if r.ID != "s1" {
		t.Errorf("id = %q", r.ID)
	}
	if r.State != "" || r.Ended {
		t.Errorf("post_bash must not change state: %+v", r)
	}
}

// An object session is walked as before the string form existed.
func TestFreehandHooksPayloadSessionObjectUnchanged(t *testing.T) {
	got := ExtractNative([]byte(`{"session":{"id":"conv-9","path":"/tmp/x.jsonl"}}`))
	if got.ID != "conv-9" || got.Path != "/tmp/x.jsonl" {
		t.Errorf("ExtractNative = %+v", got)
	}
	got = ExtractNative([]byte(`{"hook_event_name":"SessionStart","session_id":"top","session":{"id":"nested"}}`))
	if got.ID != "top" {
		t.Errorf("top-level session_id must win: %+v", got)
	}
}
