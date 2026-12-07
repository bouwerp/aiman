package ui

// Acceptance tests for docs/specs/SHARE.md piece T. Do not edit.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSecretSetParams(t *testing.T) {
	p, err := secretSetParams("s-1", "GH_TOKEN", []byte("ghp_value_123"), "8h")
	if err != nil {
		t.Fatal(err)
	}
	if p["session"] != "s-1" || p["name"] != "GH_TOKEN" || p["value"] != "ghp_value_123" || p["ttl"] != "8h" || p["source"] != "tui" {
		t.Fatalf("params %v", p)
	}
	p, err = secretSetParams("s-1", "GH_TOKEN", []byte("v"), "session end")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p["ttl"]; ok {
		t.Fatalf("session end must send no ttl: %v", p)
	}
	for name, f := range map[string]func() error{
		"bad name":   func() error { _, err := secretSetParams("s-1", "PATH", []byte("v"), "1h"); return err },
		"lower name": func() error { _, err := secretSetParams("s-1", "gh", []byte("v"), "1h"); return err },
		"empty":      func() error { _, err := secretSetParams("s-1", "GH_TOKEN", nil, "1h"); return err },
		"expiry":     func() error { _, err := secretSetParams("s-1", "GH_TOKEN", []byte("v"), "2d"); return err },
	} {
		if f() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if !slices.Equal(secretExpiries, []string{"session end", "1h", "8h", "24h"}) {
		t.Fatalf("expiries %v", secretExpiries)
	}
}

func TestMaskedValue(t *testing.T) {
	if maskedValue(0) != "" || maskedValue(5) != "*****" || maskedValue(100) != strings.Repeat("*", 40) {
		t.Fatalf("%q %q %q", maskedValue(0), maskedValue(5), maskedValue(100))
	}
}

func TestCompleteLocalPath(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"error-trace.png", "error-log.txt", "notes.md"} {
		os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o644)
	}
	got, matches := completeLocalPath(filepath.Join(dir, "err"))
	if got != filepath.Join(dir, "error-") || len(matches) != 2 {
		t.Fatalf("completed %q matches %v", got, matches)
	}
	got, matches = completeLocalPath(filepath.Join(dir, "no"))
	if got != filepath.Join(dir, "notes.md") || len(matches) != 1 {
		t.Fatalf("single match %q %v", got, matches)
	}
	if got, matches := completeLocalPath(filepath.Join(dir, "zzz")); got != filepath.Join(dir, "zzz") || len(matches) != 0 {
		t.Fatalf("no match %q %v", got, matches)
	}
}
