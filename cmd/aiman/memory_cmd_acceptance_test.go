package main

// Acceptance tests for the shared-memory design (piece M3). Do not edit.
//
// Spec: docs/specs/shared-memory.md section 6 (M3). The operator CLI calls
// serve's memory.* RPCs over the socket; only `engine` runs locally.
//
// Contract assumed (M3 extends cmd/aiman/memory_engine.go's dispatcher,
// the code itself in cmd/aiman/memory_cmd.go):
//
//	func runMemory(args []string, stdout io.Writer) error // main routes "memory"
//	    status [--json]                                   -> memory.status {}
//	    reflect <question> [--repo R] [--json]             -> memory.reflect {question, repo?}
//	    pages [--repo R] [<page>] [--json]                 -> memory.pages {repo?, page?}
//	    forget <bank> <id> [--json]                        -> memory.forget {bank, id}
//	    retain <text> (--repo R | --host) [--type T] [--json]
//	                                                       -> memory.retain {text, repo? | host: true, type?}
//
// A parameter that was not given is absent from params (never "" or false).
// A usage error returns errUsage and calls nothing. A serve refusal returns a
// non-nil error and writes the refusal JSON on stderr. `--json` prints serve's
// result; without it the text form prints only fields it knows.
//
// The tests read output from the stdout writer and from os.Stdout together, so
// either place is accepted.

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// memCLIKey is what a leaked engine key would look like. The fake serve puts
// it in fields the text form must not print, and it sits in the key file.
const memCLIKey = "hsk_M3acceptanceENGINEkeyVALUE0123456789abcdef"

type memCLICall struct {
	Method string
	Params map[string]any
}

type memCLIServe struct {
	mu    sync.Mutex
	calls []memCLICall
}

func (s *memCLIServe) all() []memCLICall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]memCLICall(nil), s.calls...)
}

// memCLIAnswers is serve's answer body (without the id) per method.
var memCLIAnswers = map[string]string{
	"memory.status": `"result":{"type":"memory_status","enabled":true,` +
		`"engine":{"healthy":true,"version":"1.3.2","image_digest":"sha256:abc","digest_ok":true,"api_key":"` + memCLIKey + `"},` +
		`"llm":"ok","queue":{"queued":3,"held":1,"sent":40,"failed":2},"today":{"tokens":1234,"cap":2000000},` +
		`"banks":[{"id":"repo:acme__shop","documents":12,"facts":340},{"id":"host","documents":2,"facts":9}],` +
		`"recall_failed_24h":4,"key":"` + memCLIKey + `"}`,
	"memory.reflect": `"result":{"type":"memory_reflect","answer":"Use the API host for cookies.",` +
		`"cited":["mem-1","mem-2"],"key":"` + memCLIKey + `"}`,
	"memory.retain": `"result":{"type":"memory_retain","queued":true,"op":41,"ops":[41],"banks":["repo:acme__shop"],` +
		`"key":"` + memCLIKey + `"}`,
	"memory.forget": `"result":{"type":"memory_forgotten","bank":"repo:acme__shop","id":"mem-1","key":"` + memCLIKey + `"}`,
}

const (
	memCLIPagesList = `"result":{"type":"memory_pages","pages":[` +
		`{"id":"p1","bank":"repo:acme__shop","name":"overview","updated_at":"2026-12-10T09:00:00Z"},` +
		`{"id":"p2","bank":"repo:acme__shop","name":"pitfalls","updated_at":"2026-12-09T09:00:00Z"}],"key":"` + memCLIKey + `"}`
	memCLIPageRead = `"result":{"type":"memory_page","page":{"id":"p1","bank":"repo:acme__shop","name":"overview",` +
		`"text":"Shop runs on Go 1.26. Cookies are set on the API host.","updated_at":"2026-12-10T09:00:00Z"},"key":"` + memCLIKey + `"}`
)

// memCLIFakeServe records every call and answers from memCLIAnswers, or with
// refusal (a whole body without the id) when it is not empty. It also gives
// the test a HOME whose engine key file holds memCLIKey.
func memCLIFakeServe(t *testing.T, refusal string) *memCLIServe {
	t.Helper()
	dir, err := os.MkdirTemp("", "mcli")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	home := filepath.Join(dir, "home")
	keyDir := filepath.Join(home, ".aiman", "memory")
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keyDir, "api-key"), []byte(memCLIKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	rec := &memCLIServe{}
	go func() {
		for {
			c, aerr := ln.Accept()
			if aerr != nil {
				return
			}
			line, _ := bufio.NewReader(c).ReadBytes('\n')
			var req struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Params map[string]any  `json:"params"`
			}
			_ = json.Unmarshal(line, &req)
			rec.mu.Lock()
			rec.calls = append(rec.calls, memCLICall{Method: req.Method, Params: req.Params})
			rec.mu.Unlock()
			body := memCLIAnswers[req.Method]
			if req.Method == "memory.pages" {
				body = memCLIPagesList
				if p, _ := req.Params["page"].(string); p != "" {
					body = memCLIPageRead
				}
			}
			if refusal != "" {
				body = refusal
			}
			if body == "" {
				body = `"error":{"code":"invalid_params","message":"unknown method ` + req.Method + `"}`
			}
			id := req.ID
			if len(id) == 0 {
				id = json.RawMessage(`"1"`)
			}
			_, _ = c.Write([]byte(`{"id":` + string(id) + `,` + body + "}\n"))
			_ = c.Close()
		}
	}()
	t.Setenv("AIMAN_SOCKET_PATH", sock)
	t.Setenv("AIMAN_ID", "")
	t.Setenv("AIMAN_ENV", "")
	t.Setenv("HOME", home)
	return rec
}

// runMemoryCLI runs `aiman memory <args>` and returns its error and the
// output from both the writer and os.Stdout, and stderr.
func runMemoryCLI(t *testing.T, args ...string) (error, string, string) {
	t.Helper()
	var buf bytes.Buffer
	var runErr error
	stdout, stderr := captureStdIO(t, func() { runErr = runMemory(args, &buf) })
	return runErr, buf.String() + stdout, stderr
}

// onlyCall asserts serve got exactly one call, to method, and returns its params.
func onlyCall(t *testing.T, rec *memCLIServe, method string) map[string]any {
	t.Helper()
	calls := rec.all()
	if len(calls) != 1 || calls[0].Method != method {
		t.Fatalf("calls = %+v, want one %s", calls, method)
	}
	if calls[0].Params == nil {
		return map[string]any{}
	}
	return calls[0].Params
}

// paramsEqual compares params with want exactly: no extra keys.
func paramsEqual(t *testing.T, args []string, got, want map[string]any) {
	t.Helper()
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Fatalf("aiman memory %v: params %s, want %s", args, g, w)
	}
}

func TestMemoryCLICallsTheRightRPC(t *testing.T) {
	cases := []struct {
		args   []string
		method string
		params map[string]any
	}{
		{[]string{"status"}, "memory.status", map[string]any{}},
		{[]string{"status", "--json"}, "memory.status", map[string]any{}},
		{[]string{"reflect", "why do cookies fail?"}, "memory.reflect", map[string]any{"question": "why do cookies fail?"}},
		{[]string{"reflect", "why do cookies fail?", "--repo", "acme/shop"}, "memory.reflect",
			map[string]any{"question": "why do cookies fail?", "repo": "acme/shop"}},
		{[]string{"pages"}, "memory.pages", map[string]any{}},
		{[]string{"pages", "--repo", "acme/shop"}, "memory.pages", map[string]any{"repo": "acme/shop"}},
		{[]string{"pages", "--repo", "acme/shop", "overview"}, "memory.pages", map[string]any{"repo": "acme/shop", "page": "overview"}},
		{[]string{"pages", "overview"}, "memory.pages", map[string]any{"page": "overview"}},
		{[]string{"forget", "repo:acme__shop", "mem-1"}, "memory.forget", map[string]any{"bank": "repo:acme__shop", "id": "mem-1"}},
		{[]string{"forget", "host", "mem-9", "--json"}, "memory.forget", map[string]any{"bank": "host", "id": "mem-9"}},
		{[]string{"retain", "Cookies go on the API host.", "--repo", "acme/shop"}, "memory.retain",
			map[string]any{"text": "Cookies go on the API host.", "repo": "acme/shop"}},
		{[]string{"retain", "Docker needs 8G here.", "--host"}, "memory.retain",
			map[string]any{"text": "Docker needs 8G here.", "host": true}},
		{[]string{"retain", "Cookies go on the API host.", "--repo", "acme/shop", "--type", "fact"}, "memory.retain",
			map[string]any{"text": "Cookies go on the API host.", "repo": "acme/shop", "type": "fact"}},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			rec := memCLIFakeServe(t, "")
			err, _, stderr := runMemoryCLI(t, tc.args...)
			if err != nil {
				t.Fatalf("aiman memory %v: %v (stderr %q)", tc.args, err, stderr)
			}
			paramsEqual(t, tc.args, onlyCall(t, rec, tc.method), tc.params)
		})
	}
}

func TestMemoryCLIUsageErrorsCallNothing(t *testing.T) {
	for _, args := range [][]string{
		{"reflect"},
		{"forget"},
		{"forget", "repo:acme__shop"},
		{"forget", "repo:acme__shop", "mem-1", "extra"},
		{"retain"},
		{"retain", "text with no bank"},
		{"retain", "both banks", "--repo", "acme/shop", "--host"},
		{"pages", "a", "b"},
		{"status", "extra"},
		{"no-such-subcommand"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			rec := memCLIFakeServe(t, "")
			err, _, _ := runMemoryCLI(t, args...)
			if !errors.Is(err, errUsage) {
				t.Fatalf("aiman memory %v: err %v, want errUsage", args, err)
			}
			if calls := rec.all(); len(calls) != 0 {
				t.Fatalf("aiman memory %v called serve: %+v", args, calls)
			}
		})
	}
}

func TestMemoryCLIHelpListsSubcommands(t *testing.T) {
	memCLIFakeServe(t, "")
	err, out, stderr := runMemoryCLI(t, "--help")
	if err != nil {
		t.Fatalf("aiman memory --help: %v", err)
	}
	all := out + stderr
	for _, sub := range []string{"status", "reflect", "pages", "forget", "retain", "engine"} {
		if !strings.Contains(all, sub) {
			t.Errorf("usage lacks %q:\n%s", sub, all)
		}
	}
}

func TestMemoryCLIJSONPrintsServeResult(t *testing.T) {
	for _, tc := range []struct {
		args []string
		typ  string
	}{
		{[]string{"status", "--json"}, "memory_status"},
		{[]string{"reflect", "q?", "--json"}, "memory_reflect"},
		{[]string{"pages", "--json"}, "memory_pages"},
		{[]string{"pages", "overview", "--json"}, "memory_page"},
		{[]string{"forget", "host", "mem-1", "--json"}, "memory_forgotten"},
		{[]string{"retain", "x", "--host", "--json"}, "memory_retain"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			memCLIFakeServe(t, "")
			err, out, stderr := runMemoryCLI(t, tc.args...)
			if err != nil {
				t.Fatalf("%v: %v (stderr %q)", tc.args, err, stderr)
			}
			var res struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &res); err != nil || res.Type != tc.typ {
				t.Fatalf("%v: stdout is not one %s JSON object: %v\n%s", tc.args, tc.typ, err, out)
			}
		})
	}
}

func TestMemoryCLITextForms(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{[]string{"status"}, []string{"1.3.2", "repo:acme__shop", "host", "2000000", "1234", "ok"}},
		{[]string{"reflect", "why?"}, []string{"Use the API host for cookies.", "mem-1", "mem-2"}},
		{[]string{"pages"}, []string{"overview", "pitfalls", "repo:acme__shop"}},
		{[]string{"pages", "overview"}, []string{"Shop runs on Go 1.26. Cookies are set on the API host."}},
		{[]string{"forget", "repo:acme__shop", "mem-1"}, []string{"mem-1"}},
		{[]string{"retain", "x", "--repo", "acme/shop"}, []string{"41", "repo:acme__shop"}},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			memCLIFakeServe(t, "")
			err, out, stderr := runMemoryCLI(t, tc.args...)
			if err != nil {
				t.Fatalf("%v: %v (stderr %q)", tc.args, err, stderr)
			}
			if json.Valid([]byte(strings.TrimSpace(out))) {
				t.Fatalf("%v without --json printed JSON:\n%s", tc.args, out)
			}
			for _, w := range tc.want {
				if !strings.Contains(out, w) {
					t.Errorf("%v text lacks %q:\n%s", tc.args, w, out)
				}
			}
		})
	}
}

// TestMemoryCLITextNeverPrintsKey: the text form prints only the fields it
// knows, so a key in serve's answer or in the key file never reaches the
// screen. The CLI never reads the key directory.
func TestMemoryCLITextNeverPrintsKey(t *testing.T) {
	for _, args := range [][]string{
		{"status"},
		{"reflect", "why?"},
		{"pages"},
		{"pages", "overview"},
		{"forget", "repo:acme__shop", "mem-1"},
		{"retain", "x", "--host"},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			memCLIFakeServe(t, "")
			err, out, stderr := runMemoryCLI(t, args...)
			if err != nil {
				t.Fatalf("%v: %v (stderr %q)", args, err, stderr)
			}
			if strings.Contains(out, memCLIKey) || strings.Contains(stderr, memCLIKey) {
				t.Fatalf("%v printed the engine key:\nstdout %s\nstderr %s", args, out, stderr)
			}
		})
	}
}

func TestMemoryCLIRefusalIsAnError(t *testing.T) {
	rec := memCLIFakeServe(t, `"error":{"code":"unavailable","message":"memory is off","data":{"reason":"off"}}`)
	err, out, stderr := runMemoryCLI(t, "reflect", "why?")
	if err == nil {
		t.Fatalf("a refusal returned no error (stdout %q)", out)
	}
	if errors.Is(err, errUsage) {
		t.Fatalf("a refusal is not a usage error: %v", err)
	}
	if !strings.Contains(stderr, "unavailable") {
		t.Fatalf("stderr does not carry the refusal code: %q", stderr)
	}
	if n := len(rec.all()); n != 1 {
		t.Fatalf("calls = %d, want 1", n)
	}
}

func TestMemoryCLIEngineStaysLocal(t *testing.T) {
	rec := memCLIFakeServe(t, "")
	err, _, _ := runMemoryCLI(t, "engine", "--help")
	if err != nil {
		t.Fatalf("aiman memory engine --help: %v", err)
	}
	if calls := rec.all(); len(calls) != 0 {
		t.Fatalf("engine called serve: %+v", calls)
	}
}
