package main

// Acceptance tests for the steer-inject design (piece P2). Do not edit.
//
// Design: .aiman_design_steer.md rev 2 (Contract row
// "aiman steer claim --hook", Decisions 3, 8). The Go half of steer-hook.sh:
// read the hook payload, ask serve's steer.claim, print the vendor's shape,
// and ack the lease only once stdout was written. It never blocks the tool:
// every failure prints nothing and exits 0.
//
// Contract assumed (identifiers P2 adds in cmd/aiman/steer_claim_cmd.go):
//
//	func runSteer(args []string, getenv func(string) string) error // main routes "steer"
//	    // claim --hook <claude|codex|copilot|grok|agy|text>; ack <lease>
//	func steerClaimHook(stdin io.Reader, stdout io.Writer, getenv func(string) string, vendor string, call ciCaller) int
//	    // always 0; steer.claim {session: AIMAN_ID, vendor, event: the payload's
//	    // hook_event_name}; prints agenthook.SteerHookOutput(vendor, text);
//	    // steer.ack {lease} only after the whole output was written
//
// For --hook text (plugins, piece P3) the CLI prints one JSON object
// {"lease":"…","text":"…"} and does not ack: the plugin runs
// `aiman steer ack <lease>` once the agent's steer call returned (Decision 8).

import (
	"bufio"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const steerClaimPayload = `{"session_id":"c1","hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"ls"}}`

const steerNotes = "[aiman] notes queued for you while you worked:\nrebase on main"

type steerServeCall struct {
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

type steerServeLog struct {
	mu    sync.Mutex
	calls []steerServeCall
}

func (l *steerServeLog) all() []steerServeCall {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]steerServeCall(nil), l.calls...)
}

// steerFakeServe answers steer.claim with claimResult (a whole response body
// without the id) and steer.ack with acked:true, recording every call.
func steerFakeServe(t *testing.T, claimResult string) *steerServeLog {
	t.Helper()
	dir, err := os.MkdirTemp("", "scc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	rec := &steerServeLog{}
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			line, _ := bufio.NewReader(c).ReadBytes('\n')
			var req struct {
				ID     string         `json:"id"`
				Method string         `json:"method"`
				Params map[string]any `json:"params"`
			}
			_ = json.Unmarshal(line, &req)
			rec.mu.Lock()
			rec.calls = append(rec.calls, steerServeCall{Method: req.Method, Params: req.Params})
			rec.mu.Unlock()
			id, _ := json.Marshal(req.ID)
			body := `"result":{"type":"steer_ack","acked":true}`
			if req.Method == "steer.claim" {
				body = claimResult
			}
			_, _ = c.Write([]byte(`{"id":` + string(id) + `,` + body + "}\n"))
			_ = c.Close()
		}
	}()
	t.Setenv("AIMAN_SOCKET_PATH", sock)
	t.Setenv("AIMAN_ID", "s1")
	t.Setenv("AIMAN_ENV", "1")
	return rec
}

func claimResultBody(lease, text string) string {
	b, _ := json.Marshal(map[string]any{"type": "steer_claim", "lease": lease, "ids": []int64{7}, "text": text})
	return `"result":` + string(b)
}

// withStdin points os.Stdin at payload for fn.
func withStdin(t *testing.T, payload string, fn func()) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(path, []byte(payload), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path) //nolint:gosec // G304: test temp dir
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = f
	defer func() {
		os.Stdin = old
		_ = f.Close()
	}()
	fn()
}

func runSteerClaimCLI(t *testing.T, args []string, payload string) (stdout string, runErr error) {
	t.Helper()
	withStdin(t, payload, func() {
		stdout, _ = captureStdIO(t, func() { runErr = runSteer(args, os.Getenv) })
	})
	return stdout, runErr
}

func methodsOf(calls []steerServeCall) []string {
	var out []string
	for _, c := range calls {
		out = append(out, c.Method)
	}
	return out
}

func TestSteerClaimCmdPrintsClaudeShapeThenAcks(t *testing.T) {
	rec := steerFakeServe(t, claimResultBody("L1", steerNotes))
	stdout, err := runSteerClaimCLI(t, []string{"claim", "--hook", "claude"}, steerClaimPayload)
	if err != nil {
		t.Fatalf("steer claim: %v", err)
	}
	var out struct {
		HookSpecificOutput struct {
			HookEventName     string `json:"hookEventName"`
			AdditionalContext string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(stdout), &out); err != nil {
		t.Fatalf("stdout is not the Claude shape: %v\n%q", err, stdout)
	}
	if out.HookSpecificOutput.HookEventName != "PostToolUse" || out.HookSpecificOutput.AdditionalContext != steerNotes {
		t.Fatalf("stdout %s", stdout)
	}
	calls := rec.all()
	if got := strings.Join(methodsOf(calls), ","); got != "steer.claim,steer.ack" {
		t.Fatalf("serve calls %s, want steer.claim,steer.ack", got)
	}
	if calls[0].Params["vendor"] != "claude" || calls[0].Params["event"] != "PostToolUse" {
		t.Errorf("steer.claim params %v, want vendor claude and event PostToolUse", calls[0].Params)
	}
	if calls[1].Params["lease"] != "L1" {
		t.Errorf("steer.ack params %v, want lease L1", calls[1].Params)
	}
}

func TestSteerClaimCmdVendorShapes(t *testing.T) {
	for _, c := range []struct {
		vendor string
		check  func(map[string]any) bool
	}{
		{"copilot", func(m map[string]any) bool { return m["additionalContext"] == steerNotes }},
		{"agy", func(m map[string]any) bool {
			steps, _ := m["injectSteps"].([]any)
			if len(steps) != 1 {
				return false
			}
			step, _ := steps[0].(map[string]any)
			sm, _ := step["systemMessage"].(map[string]any)
			return sm["systemMessage"] == steerNotes
		}},
		{"codex", func(m map[string]any) bool {
			h, _ := m["hookSpecificOutput"].(map[string]any)
			return h["additionalContext"] == steerNotes
		}},
	} {
		t.Run(c.vendor, func(t *testing.T) {
			rec := steerFakeServe(t, claimResultBody("L2", steerNotes))
			stdout, err := runSteerClaimCLI(t, []string{"claim", "--hook", c.vendor}, steerClaimPayload)
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(stdout), &m); err != nil || !c.check(m) {
				t.Fatalf("stdout %q (%v) is not the %s shape", stdout, err, c.vendor)
			}
			if got := strings.Join(methodsOf(rec.all()), ","); got != "steer.claim,steer.ack" {
				t.Fatalf("serve calls %s", got)
			}
		})
	}
}

// Plugins ack themselves after the agent's steer call returned (Decision 8),
// so --hook text prints the lease beside the text and sends no ack.
func TestSteerClaimCmdTextPrintsLeaseAndDoesNotAck(t *testing.T) {
	rec := steerFakeServe(t, claimResultBody("L3", steerNotes))
	stdout, err := runSteerClaimCLI(t, []string{"claim", "--hook", "text"}, "")
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Lease string `json:"lease"`
		Text  string `json:"text"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(stdout)), &out); err != nil {
		t.Fatalf("stdout %q is not {lease, text}: %v", stdout, err)
	}
	if out.Lease != "L3" || out.Text != steerNotes {
		t.Fatalf("stdout %+v", out)
	}
	if got := strings.Join(methodsOf(rec.all()), ","); got != "steer.claim" {
		t.Fatalf("serve calls %s, want only steer.claim", got)
	}
}

func TestSteerClaimCmdAckSubcommand(t *testing.T) {
	rec := steerFakeServe(t, claimResultBody("", ""))
	stdout, err := runSteerClaimCLI(t, []string{"ack", "L4"}, "")
	if err != nil {
		t.Fatalf("steer ack: %v (stdout %q)", err, stdout)
	}
	calls := rec.all()
	if len(calls) != 1 || calls[0].Method != "steer.ack" || calls[0].Params["lease"] != "L4" {
		t.Fatalf("serve calls %+v, want one steer.ack with lease L4", calls)
	}
}

func TestSteerClaimCmdEmptyClaimPrintsNothing(t *testing.T) {
	rec := steerFakeServe(t, claimResultBody("", ""))
	stdout, err := runSteerClaimCLI(t, []string{"claim", "--hook", "claude"}, steerClaimPayload)
	if err != nil || stdout != "" {
		t.Fatalf("empty claim: err %v stdout %q, want nil and nothing", err, stdout)
	}
	if got := strings.Join(methodsOf(rec.all()), ","); got != "steer.claim" {
		t.Fatalf("serve calls %s, want no ack", got)
	}
}

func TestSteerClaimCmdServeErrorPrintsNothing(t *testing.T) {
	rec := steerFakeServe(t, `"error":{"code":"invalid_params","message":"steer hooks are off on this host (sessions.steer_hooks)"}`)
	stdout, err := runSteerClaimCLI(t, []string{"claim", "--hook", "claude"}, steerClaimPayload)
	if err != nil || stdout != "" {
		t.Fatalf("refused claim: err %v stdout %q, want nil (exit 0) and nothing", err, stdout)
	}
	if got := strings.Join(methodsOf(rec.all()), ","); got != "steer.claim" {
		t.Fatalf("serve calls %s, want no ack", got)
	}
}

func TestSteerClaimCmdServeDownPrintsNothing(t *testing.T) {
	t.Setenv("AIMAN_SOCKET_PATH", filepath.Join(t.TempDir(), "no-serve.sock"))
	t.Setenv("AIMAN_ID", "s1")
	stdout, err := runSteerClaimCLI(t, []string{"claim", "--hook", "claude"}, steerClaimPayload)
	if err != nil || stdout != "" {
		t.Fatalf("serve down: err %v stdout %q, want nil (exit 0) and nothing", err, stdout)
	}
}

// --- the seam: ordering of the write and the ack ---

type steerSeamCall struct {
	method string
	params map[string]any
}

type orderWriter struct {
	calls     *[]steerSeamCall
	sawCalls  []int // len(*calls) at each Write
	buf       strings.Builder
	failWrite bool
}

func (w *orderWriter) Write(p []byte) (int, error) {
	w.sawCalls = append(w.sawCalls, len(*w.calls))
	if w.failWrite {
		return 0, errors.New("broken pipe")
	}
	return w.buf.Write(p)
}

func seamCaller(claim string, calls *[]steerSeamCall) ciCaller {
	return func(method string, params map[string]any) (json.RawMessage, error) {
		*calls = append(*calls, steerSeamCall{method, params})
		if method == "steer.claim" {
			return json.RawMessage(claim), nil
		}
		return json.RawMessage(`{"type":"steer_ack","acked":true}`), nil
	}
}

func seamClaim(lease, text string) string {
	b, _ := json.Marshal(map[string]any{"type": "steer_claim", "lease": lease, "ids": []int64{1}, "text": text})
	return string(b)
}

func TestSteerClaimCmdAcksOnlyAfterTheWrite(t *testing.T) {
	var calls []steerSeamCall
	w := &orderWriter{calls: &calls}
	code := steerClaimHook(strings.NewReader(steerClaimPayload), w, hookEnv(map[string]string{"AIMAN_ID": "s1", "AIMAN_ENV": "1"}),
		"claude", seamCaller(seamClaim("L5", steerNotes), &calls))
	if code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	if len(calls) != 2 || calls[0].method != "steer.claim" || calls[1].method != "steer.ack" || calls[1].params["lease"] != "L5" {
		t.Fatalf("calls %+v, want claim then ack L5", calls)
	}
	if len(w.sawCalls) == 0 {
		t.Fatal("nothing written")
	}
	for _, n := range w.sawCalls {
		if n != 1 {
			t.Fatalf("a write happened with %d serve calls made; the ack must follow the whole write", n)
		}
	}
	if calls[0].params["session"] != "s1" {
		t.Errorf("steer.claim session %v, want AIMAN_ID s1", calls[0].params["session"])
	}
}

func TestSteerClaimCmdFailedWriteDoesNotAck(t *testing.T) {
	var calls []steerSeamCall
	w := &orderWriter{calls: &calls, failWrite: true}
	code := steerClaimHook(strings.NewReader(steerClaimPayload), w, hookEnv(map[string]string{"AIMAN_ID": "s1", "AIMAN_ENV": "1"}),
		"claude", seamCaller(seamClaim("L6", steerNotes), &calls))
	if code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	for _, c := range calls {
		if c.method == "steer.ack" {
			t.Fatal("acked although stdout was not written; the lease must expire instead")
		}
	}
}

func TestSteerClaimCmdServeErrorExitsZero(t *testing.T) {
	var calls []steerSeamCall
	var out strings.Builder
	call := func(method string, params map[string]any) (json.RawMessage, error) {
		calls = append(calls, steerSeamCall{method, params})
		return nil, errors.New("server_not_running")
	}
	if code := steerClaimHook(strings.NewReader(steerClaimPayload), &out, hookEnv(map[string]string{"AIMAN_ID": "s1"}), "claude", call); code != 0 {
		t.Fatalf("exit %d, want 0", code)
	}
	if out.Len() != 0 {
		t.Fatalf("printed %q on a serve error", out.String())
	}
}
