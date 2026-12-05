package main

// Acceptance tests for docs/specs/CHILD-CARE.md piece B (CLI). Do not edit.

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestChildrenCLIFormat(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	raw := []byte(`{"type":"children","children":[
		{"id":"c1","name":"idx-a","verdict":"finished_guess","reason":"merged_pr"},
		{"id":"c2","name":"feeds-f3","verdict":"stalled","reason":"idle_no_report","since":"2026-12-05T10:55:00Z"},
		{"id":"c3","name":"fh-p3","verdict":"working"}]}`)
	var buf bytes.Buffer
	if err := formatSessionChildren(&buf, raw, now); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(buf.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("want one line per child, got:\n%s", buf.String())
	}
	if f := strings.Fields(lines[0]); len(f) != 3 || f[0] != "idx-a" || f[1] != "finished_guess" || f[2] != "merged_pr" {
		t.Errorf("line 1 %q", lines[0])
	}
	if f := strings.Fields(lines[1]); len(f) != 4 || f[0] != "feeds-f3" || f[1] != "stalled" || f[2] != "idle_no_report" || f[3] != "1h5m" {
		t.Errorf("line 2 %q", lines[1])
	}
	if f := strings.Fields(lines[2]); len(f) != 2 || f[0] != "fh-p3" || f[1] != "working" {
		t.Errorf("line 3 %q", lines[2])
	}
}

func TestChildrenOnRPCAllowlist(t *testing.T) {
	if !rpcMethods["session.children"] {
		t.Fatal("session.children is not on aiman rpc's allowlist")
	}
}
