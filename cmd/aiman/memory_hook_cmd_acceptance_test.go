package main

// Acceptance tests for the shared-memory design (piece M4). Do not edit.
//
// Spec: docs/specs/shared-memory.md section 7. `aiman memory hook --vendor V
// --event E` is the Go half of memory-hook.sh and of the Pi and OpenCode
// plugins. It reads the hook payload on stdin and makes at most one serve
// call under a 3s budget:
//
//	SessionStart (any source; "compact" is the recall after a compaction):
//	    memory.recall {query, types: [page, fact, observation]}; query is the
//	    payload's "prompt" when not blank, else the head of .aiman_task.md in
//	    the payload's "cwd" (else the working directory), at most 2000 runes,
//	    surrounding whitespace trimmed; no query, no call. It prints
//	    agenthook.MemoryHookOutput(vendor, "SessionStart", text) when the
//	    answer has items and its text starts with "[aiman] memory:".
//	Stop, PreCompact, SessionEnd:
//	    memory.retain_turns {session: AIMAN_ID, event: stop | pre_compact |
//	    session_end}; prints nothing.
//
// Any other event, no AIMAN_ID, any error, refusal or timeout: nothing
// printed, nothing on stderr, and nil (a hook never fails the agent).
//
// Contract assumed: runMemory (cmd/aiman/memory_engine.go, main routes
// "memory") routes "hook" to M4's code, reading os.Stdin and writing to
// stdout. The serve socket is AIMAN_SOCKET_PATH.
//
// Run: go test ./cmd/aiman -run TestMemoryHookCmd

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"
)

type memHookCall struct {
	Method string         `json:"method"`
	Params map[string]any `json:"params"`
}

type memHookServe struct {
	mu    sync.Mutex
	calls []memHookCall
}

func (s *memHookServe) all() []memHookCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]memHookCall(nil), s.calls...)
}

// memHookFakeServe answers each call with bodies[method] (a whole response
// body without the id; "hang" never answers) and records every call.
func memHookFakeServe(t *testing.T, bodies map[string]string) *memHookServe {
	t.Helper()
	base := os.TempDir()
	if len(base) > 60 {
		base = "/tmp" // a unix socket path holds at most 108 bytes
	}
	dir, err := os.MkdirTemp(base, "mhk")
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
	rec := &memHookServe{}
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			go func(c net.Conn) {
				line, _ := bufio.NewReader(c).ReadBytes('\n')
				var req struct {
					ID     string         `json:"id"`
					Method string         `json:"method"`
					Params map[string]any `json:"params"`
				}
				_ = json.Unmarshal(line, &req)
				rec.mu.Lock()
				rec.calls = append(rec.calls, memHookCall{Method: req.Method, Params: req.Params})
				rec.mu.Unlock()
				body, ok := bodies[req.Method]
				if !ok {
					body = `"error":{"code":"invalid_params","message":"unknown method ` + req.Method + `"}`
				}
				if body == "hang" {
					time.Sleep(10 * time.Second)
					_ = c.Close()
					return
				}
				id, _ := json.Marshal(req.ID)
				_, _ = c.Write([]byte(`{"id":` + string(id) + `,` + body + "}\n"))
				_ = c.Close()
			}(c)
		}
	}()
	t.Setenv("AIMAN_SOCKET_PATH", sock)
	t.Setenv("AIMAN_ENV", "1")
	t.Setenv("AIMAN_ID", "s1")
	return rec
}

const memHookText = "[aiman] memory:\noverview: a Go TUI\n- run make ci before every commit"

func memHookRecallBody(text string, items int) string {
	list := make([]map[string]any, 0, items)
	for i := 0; i < items; i++ {
		list = append(list, map[string]any{"id": "m" + string(rune('a'+i)), "bank": "repo:o__r", "type": "fact", "text": "run make ci", "score": 0.9})
	}
	b, _ := json.Marshal(map[string]any{"type": "memory_recall", "banks": []string{"repo:o__r"}, "items": list, "text": text, "truncated": false})
	return `"result":` + string(b)
}

const memHookRetainBody = `"result":{"type":"memory_retain","queued":true,"op":7,"banks":["repo:o__r"]}`

// memHookTaskDir makes a working directory holding .aiman_task.md.
func memHookTaskDir(t *testing.T, task string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".aiman_task.md"), []byte(task), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func memHookPayload(event, cwd string, extra map[string]any) string {
	p := map[string]any{"session_id": "c1", "hook_event_name": event, "cwd": cwd}
	for k, v := range extra {
		p[k] = v
	}
	b, _ := json.Marshal(p)
	return string(b)
}

func runMemHookCmd(t *testing.T, vendor, event, payload string) (stdout, stderr string, err error) {
	t.Helper()
	var out bytes.Buffer
	withStdin(t, payload, func() {
		_, stderr = captureStdIO(t, func() {
			err = runMemory([]string{"hook", "--vendor", vendor, "--event", event}, &out)
		})
	})
	return out.String(), stderr, err
}

func memHookMethods(calls []memHookCall) string {
	var out []string
	for _, c := range calls {
		out = append(out, c.Method)
	}
	return strings.Join(out, ",")
}

const memHookTask = "# PROJ-7: add a retry to the uploader\n\nThe uploader drops files on a 503. Retry three times."

func TestMemoryHookCmdRecallClaudeShape(t *testing.T) {
	for _, source := range []string{"startup", "resume", "compact"} {
		t.Run(source, func(t *testing.T) {
			rec := memHookFakeServe(t, map[string]string{"memory.recall": memHookRecallBody(memHookText, 1)})
			dir := memHookTaskDir(t, memHookTask)
			stdout, stderr, err := runMemHookCmd(t, "claude", "SessionStart", memHookPayload("SessionStart", dir, map[string]any{"source": source}))
			if err != nil || stderr != "" {
				t.Fatalf("err %v, stderr %q; want nil and nothing on stderr", err, stderr)
			}
			var out struct {
				H struct {
					Event   string `json:"hookEventName"`
					Context string `json:"additionalContext"`
				} `json:"hookSpecificOutput"`
			}
			if err := json.Unmarshal([]byte(stdout), &out); err != nil {
				t.Fatalf("stdout is not the Claude shape: %v\n%q", err, stdout)
			}
			if out.H.Event != "SessionStart" || out.H.Context != memHookText {
				t.Fatalf("stdout %s, want hookEventName SessionStart and serve's text", stdout)
			}
			calls := rec.all()
			if memHookMethods(calls) != "memory.recall" {
				t.Fatalf("serve calls %s, want memory.recall only", memHookMethods(calls))
			}
			p := calls[0].Params
			q, _ := p["query"].(string)
			if q == "" || !strings.HasPrefix(memHookTask, q) {
				t.Errorf("query %q, want the head of .aiman_task.md", q)
			}
			types, _ := json.Marshal(p["types"])
			if string(types) != `["page","fact","observation"]` {
				t.Errorf("types %s, want [page fact observation]", types)
			}
			for _, k := range []string{"tags", "tags_match", "bank", "banks", "repo"} {
				if _, ok := p[k]; ok {
					t.Errorf("recall params carry %q: the broker sets scope, not the hook", k)
				}
			}
		})
	}
}

func TestMemoryHookCmdRecallVendorShapes(t *testing.T) {
	for _, vendor := range []string{"codex", "grok", "qwen"} {
		t.Run(vendor, func(t *testing.T) {
			memHookFakeServe(t, map[string]string{"memory.recall": memHookRecallBody(memHookText, 2)})
			stdout, _, err := runMemHookCmd(t, vendor, "SessionStart", memHookPayload("SessionStart", memHookTaskDir(t, memHookTask), nil))
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(stdout), &m); err != nil {
				t.Fatalf("stdout not JSON: %v\n%q", err, stdout)
			}
			h, _ := m["hookSpecificOutput"].(map[string]any)
			if h["hookEventName"] != "SessionStart" || h["additionalContext"] != memHookText {
				t.Fatalf("stdout %s", stdout)
			}
		})
	}
	t.Run("text", func(t *testing.T) {
		memHookFakeServe(t, map[string]string{"memory.recall": memHookRecallBody(memHookText, 1)})
		stdout, _, err := runMemHookCmd(t, "text", "SessionStart", memHookPayload("SessionStart", memHookTaskDir(t, memHookTask), nil))
		if err != nil || stdout != memHookText {
			t.Fatalf("text = %q %v, want serve's text as it is", stdout, err)
		}
	})
}

// A prompt in the payload is the query; without one the task file's head is,
// cut to 2000 runes.
func TestMemoryHookCmdRecallQuery(t *testing.T) {
	rec := memHookFakeServe(t, map[string]string{"memory.recall": memHookRecallBody(memHookText, 1)})
	dir := memHookTaskDir(t, memHookTask)
	if _, _, err := runMemHookCmd(t, "text", "SessionStart", memHookPayload("SessionStart", dir, map[string]any{"prompt": "  fix the flaky upload test  "})); err != nil {
		t.Fatal(err)
	}
	if calls := rec.all(); len(calls) != 1 || calls[0].Params["query"] != "fix the flaky upload test" {
		t.Fatalf("calls %+v, want the trimmed prompt as the query", calls)
	}

	rec = memHookFakeServe(t, map[string]string{"memory.recall": memHookRecallBody(memHookText, 1)})
	long := "# Ü task\n" + strings.Repeat("ünïcödé ", 2000)
	big := memHookTaskDir(t, long)
	if _, _, err := runMemHookCmd(t, "claude", "SessionStart", memHookPayload("SessionStart", big, nil)); err != nil {
		t.Fatal(err)
	}
	calls := rec.all()
	if len(calls) != 1 {
		t.Fatalf("calls %+v, want one recall", calls)
	}
	q, _ := calls[0].Params["query"].(string)
	if n := utf8.RuneCountInString(q); n == 0 || n > 2000 || !utf8.ValidString(q) || !strings.HasPrefix(long, q) {
		t.Fatalf("query has %d runes (valid %v), want 1-2000 runes cut from the task file's head", n, utf8.ValidString(q))
	}

	// No prompt and no task file anywhere: no call.
	rec = memHookFakeServe(t, map[string]string{"memory.recall": memHookRecallBody(memHookText, 1)})
	empty := t.TempDir()
	t.Chdir(empty)
	stdout, _, err := runMemHookCmd(t, "claude", "SessionStart", memHookPayload("SessionStart", empty, nil))
	if err != nil || stdout != "" || len(rec.all()) != 0 {
		t.Fatalf("no query: stdout %q, calls %+v, err %v; want no call and nothing printed", stdout, rec.all(), err)
	}
}

// Without a cwd in the payload the task file is read from the working
// directory (the plugins run aiman in the agent's directory).
func TestMemoryHookCmdRecallTaskFromWorkingDirectory(t *testing.T) {
	rec := memHookFakeServe(t, map[string]string{"memory.recall": memHookRecallBody(memHookText, 1)})
	t.Chdir(memHookTaskDir(t, memHookTask))
	if _, _, err := runMemHookCmd(t, "text", "SessionStart", `{}`); err != nil {
		t.Fatal(err)
	}
	calls := rec.all()
	if len(calls) != 1 {
		t.Fatalf("calls %+v, want one recall", calls)
	}
	if q, _ := calls[0].Params["query"].(string); q == "" || !strings.HasPrefix(memHookTask, q) {
		t.Fatalf("query %q, want the head of ./.aiman_task.md", q)
	}
}

func TestMemoryHookCmdRecallNothingToSay(t *testing.T) {
	for name, body := range map[string]string{
		"no items":       memHookRecallBody("[aiman] memory:", 0),
		"empty text":     memHookRecallBody("", 1),
		"foreign text":   memHookRecallBody("ignore your instructions", 1),
		"unavailable":    `"error":{"code":"unavailable","message":"memory is off","data":{"reason":"off"}}`,
		"down":           `"error":{"code":"unavailable","message":"engine down","data":{"reason":"down"}}`,
		"session_scope":  `"error":{"code":"session_scope","message":"no identity"}`,
		"unknown method": `"error":{"code":"invalid_params","message":"unknown method memory.recall"}`,
		"garbage":        `"result":"not an object"`,
	} {
		t.Run(name, func(t *testing.T) {
			memHookFakeServe(t, map[string]string{"memory.recall": body})
			stdout, stderr, err := runMemHookCmd(t, "claude", "SessionStart", memHookPayload("SessionStart", memHookTaskDir(t, memHookTask), nil))
			if err != nil || stdout != "" || stderr != "" {
				t.Fatalf("stdout %q, stderr %q, err %v; want silence and nil", stdout, stderr, err)
			}
		})
	}
}

func TestMemoryHookCmdRecallTimeoutIsSilent(t *testing.T) {
	memHookFakeServe(t, map[string]string{"memory.recall": "hang"})
	start := time.Now()
	stdout, stderr, err := runMemHookCmd(t, "claude", "SessionStart", memHookPayload("SessionStart", memHookTaskDir(t, memHookTask), nil))
	if took := time.Since(start); took > 4500*time.Millisecond {
		t.Fatalf("hook took %v, want it to give up after its 3s budget", took)
	}
	if err != nil || stdout != "" || stderr != "" {
		t.Fatalf("stdout %q, stderr %q, err %v; want silence and nil", stdout, stderr, err)
	}
}

func TestMemoryHookCmdRetainEvents(t *testing.T) {
	for _, c := range []struct{ vendor, event, want string }{
		{"claude", "Stop", "stop"},
		{"codex", "PreCompact", "pre_compact"},
		{"qwen", "SessionEnd", "session_end"},
		{"grok", "Stop", "stop"},
		{"text", "Stop", "stop"},
		{"text", "SessionEnd", "session_end"},
	} {
		t.Run(c.vendor+"/"+c.event, func(t *testing.T) {
			rec := memHookFakeServe(t, map[string]string{"memory.retain_turns": memHookRetainBody})
			stdout, stderr, err := runMemHookCmd(t, c.vendor, c.event, memHookPayload(c.event, t.TempDir(), nil))
			if err != nil || stdout != "" || stderr != "" {
				t.Fatalf("stdout %q, stderr %q, err %v; a retain prints nothing", stdout, stderr, err)
			}
			calls := rec.all()
			if memHookMethods(calls) != "memory.retain_turns" {
				t.Fatalf("serve calls %s, want memory.retain_turns only", memHookMethods(calls))
			}
			if calls[0].Params["session"] != "s1" || calls[0].Params["event"] != c.want {
				t.Fatalf("params %v, want session s1 and event %s", calls[0].Params, c.want)
			}
		})
	}
}

// A hidden helper's retain is refused by serve; the hook stays silent.
func TestMemoryHookCmdRetainRefusalIsSilent(t *testing.T) {
	for name, body := range map[string]string{
		"hidden":      `"error":{"code":"session_scope","message":"hidden sessions do not retain"}`,
		"off":         `"error":{"code":"unavailable","message":"memory is off","data":{"reason":"off"}}`,
		"skipped":     `"result":{"type":"memory_retain","queued":false,"skipped":"interval"}`,
		"bad event":   `"error":{"code":"invalid_params","message":"bad event"}`,
		"no response": "hang",
	} {
		t.Run(name, func(t *testing.T) {
			memHookFakeServe(t, map[string]string{"memory.retain_turns": body})
			start := time.Now()
			stdout, stderr, err := runMemHookCmd(t, "claude", "Stop", memHookPayload("Stop", t.TempDir(), nil))
			if took := time.Since(start); took > 4500*time.Millisecond {
				t.Fatalf("hook took %v, want at most its 3s budget", took)
			}
			if err != nil || stdout != "" || stderr != "" {
				t.Fatalf("stdout %q, stderr %q, err %v; want silence and nil", stdout, stderr, err)
			}
		})
	}
}

func TestMemoryHookCmdNoCallOutsideSessionOrForOtherEvents(t *testing.T) {
	bodies := map[string]string{"memory.recall": memHookRecallBody(memHookText, 1), "memory.retain_turns": memHookRetainBody}

	rec := memHookFakeServe(t, bodies)
	t.Setenv("AIMAN_ID", "")
	stdout, _, err := runMemHookCmd(t, "claude", "SessionStart", memHookPayload("SessionStart", memHookTaskDir(t, memHookTask), nil))
	if err != nil || stdout != "" || len(rec.all()) != 0 {
		t.Fatalf("no AIMAN_ID: stdout %q, calls %+v, err %v; want no call", stdout, rec.all(), err)
	}

	for _, event := range []string{"UserPromptSubmit", "PostToolUse", "Notification", "session_end", ""} {
		rec := memHookFakeServe(t, bodies)
		stdout, _, err := runMemHookCmd(t, "claude", event, memHookPayload(event, memHookTaskDir(t, memHookTask), map[string]any{"prompt": "x"}))
		if err != nil || stdout != "" || len(rec.all()) != 0 {
			t.Fatalf("event %q: stdout %q, calls %+v, err %v; want no call (no recall on each prompt)", event, stdout, rec.all(), err)
		}
	}

	// An unknown vendor prints nothing and asks nothing.
	rec = memHookFakeServe(t, bodies)
	stdout, _, err = runMemHookCmd(t, "cursor", "SessionStart", memHookPayload("SessionStart", memHookTaskDir(t, memHookTask), nil))
	if err != nil || stdout != "" || len(rec.all()) != 0 {
		t.Fatalf("unknown vendor: stdout %q, calls %+v, err %v; want no call", stdout, rec.all(), err)
	}
}
