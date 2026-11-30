//go:build acceptance_p3

package sharedkeys

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Acceptance tests for docs/specs/local-agents.md §4 (piece P3). Do not edit.

const p3Key = "sk-ant-api03-TESTKEY-0123456789abcdefghijklmnopqrstuvwxyz"

type call struct {
	argv  []string
	stdin string
}

type fakeRunner struct{ calls []call }

func (f *fakeRunner) Run(_ context.Context, stdin string, argv ...string) (string, error) {
	f.calls = append(f.calls, call{argv: argv, stdin: stdin})
	return "ok", nil
}

func p3Pi(t *testing.T, home, auth string) {
	t.Helper()
	dir := filepath.Join(home, ".pi", "agent")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth.json"), []byte(auth), 0o600); err != nil {
		t.Fatal(err)
	}
}

func noKeyIn(t *testing.T, key string, things ...string) {
	t.Helper()
	for _, s := range things {
		if strings.Contains(s, key) {
			t.Fatalf("the key leaked into %q", s)
		}
	}
}

func TestP3SyncImportsOnceThenNoop(t *testing.T) {
	home := t.TempDir()
	p3Pi(t, home, `{"anthropic":{"type":"api_key","key":"`+p3Key+`"},"openrouter":{"type":"api_key","key":"sk-or-x"}}`)
	r := &fakeRunner{}
	sum, err := Sync(context.Background(), home, r)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Imported != 1 {
		t.Fatalf("summary = %+v", sum)
	}
	if len(r.calls) != 1 {
		t.Fatalf("calls = %+v", r.calls)
	}
	c := r.calls[0]
	if strings.Join(c.argv, " ") != "opencode auth import --standalone" {
		t.Fatalf("argv = %v", c.argv)
	}
	noKeyIn(t, p3Key, strings.Join(c.argv, " "), fmt.Sprintf("%+v", sum))
	var creds []map[string]any
	if err := json.Unmarshal([]byte(c.stdin), &creds); err != nil {
		t.Fatalf("stdin is not the credential JSON: %v", err)
	}
	if len(creds) != 1 || creds[0]["id"] != "aiman-pi-anthropic" || creds[0]["integrationID"] != "anthropic" || creds[0]["active"] != true {
		t.Fatalf("credential = %v", creds)
	}
	v := creds[0]["value"].(map[string]any)
	if v["type"] != "key" || v["key"] != p3Key {
		t.Fatal("credential value is wrong")
	}
	ledger, err := os.ReadFile(filepath.Join(home, ".aiman", "shared-keys.json"))
	if err != nil {
		t.Fatal(err)
	}
	noKeyIn(t, p3Key, string(ledger))
	st, _ := os.Stat(filepath.Join(home, ".aiman", "shared-keys.json"))
	if st.Mode().Perm() != 0o600 {
		t.Errorf("ledger mode = %v", st.Mode().Perm())
	}

	r2 := &fakeRunner{}
	sum, err = Sync(context.Background(), home, r2)
	if err != nil {
		t.Fatal(err)
	}
	if len(r2.calls) != 0 || sum.Unchanged != 1 {
		t.Fatalf("equal hash must do nothing: %+v %+v", sum, r2.calls)
	}
}

func TestP3SyncRotation(t *testing.T) {
	home := t.TempDir()
	p3Pi(t, home, `{"anthropic":{"type":"api_key","key":"`+p3Key+`"}}`)
	if _, err := Sync(context.Background(), home, &fakeRunner{}); err != nil {
		t.Fatal(err)
	}
	newKey := p3Key + "-rotated"
	p3Pi(t, home, `{"anthropic":{"type":"api_key","key":"`+newKey+`"}}`)
	r := &fakeRunner{}
	sum, err := Sync(context.Background(), home, r)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Imported != 1 || len(r.calls) != 2 {
		t.Fatalf("rotation: %+v %+v", sum, r.calls)
	}
	if strings.Join(r.calls[0].argv, " ") != "opencode auth logout anthropic aiman-pi-anthropic --standalone" {
		t.Fatalf("first call = %v", r.calls[0].argv)
	}
	if strings.Join(r.calls[1].argv, " ") != "opencode auth import --standalone" || !strings.Contains(r.calls[1].stdin, newKey) {
		t.Fatalf("second call = %v", r.calls[1].argv)
	}
	noKeyIn(t, newKey, strings.Join(r.calls[0].argv, " "), r.calls[0].stdin)
}

func TestP3SyncSkipsNonAPIKey(t *testing.T) {
	home := t.TempDir()
	p3Pi(t, home, `{"anthropic":{"type":"oauth","access":"a","refresh":"b"}}`)
	r := &fakeRunner{}
	sum, err := Sync(context.Background(), home, r)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.calls) != 0 || sum.Skipped != 1 {
		t.Fatalf("oauth must be skipped: %+v %+v", sum, r.calls)
	}
	r = &fakeRunner{}
	if _, err := Sync(context.Background(), t.TempDir(), r); err != nil {
		t.Fatalf("no Pi auth file is not an error: %v", err)
	}
	if len(r.calls) != 0 {
		t.Fatalf("calls = %+v", r.calls)
	}
}

type failRunner struct{}

func (failRunner) Run(_ context.Context, stdin string, argv ...string) (string, error) {
	return "error: bad credential " + stdin, fmt.Errorf("exit 1")
}

func TestP3SyncErrorNeverHoldsKey(t *testing.T) {
	home := t.TempDir()
	p3Pi(t, home, `{"anthropic":{"type":"api_key","key":"`+p3Key+`"}}`)
	_, err := Sync(context.Background(), home, failRunner{})
	if err == nil {
		t.Fatal("a failed import must be an error")
	}
	noKeyIn(t, p3Key, err.Error())
	if _, statErr := os.Stat(filepath.Join(home, ".aiman", "shared-keys.json")); statErr == nil {
		raw, _ := os.ReadFile(filepath.Join(home, ".aiman", "shared-keys.json"))
		if strings.Contains(string(raw), "aiman-pi-anthropic") {
			t.Fatal("a failed import must not be recorded")
		}
	}
}
