// Acceptance tests for memory-notes piece P0. Do not edit.
//
// Contract: docs/specs/memory-notes.md section 21.5.
//
// Run: go test ./cmd/aiman -run TestMemoryEvalFlags

package main

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestMemoryEvalFlags(t *testing.T) {
	now := time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)
	o, err := parseMemoryEvalFlags([]string{"--split", "2026-11-20T00:00:00Z"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !o.Split.Equal(time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("Split = %v", o.Split)
	}
	if !o.Since.Equal(now.Add(-30 * 24 * time.Hour)) {
		t.Errorf("Since = %v, want now-30d", o.Since)
	}
	if o.K != 8 || o.JudgeBudget != 200 || o.JudgeModel != "sonnet" || o.DryRun || o.Out != "" || len(o.Repos) != 0 {
		t.Errorf("defaults = %+v", o)
	}

	o, err = parseMemoryEvalFlags([]string{
		"--split", "2026-11-20T00:00:00Z", "--since", "2026-10-01T00:00:00Z", "--repos", "owner/app,owner/lib",
		"--k", "5", "--judge-budget", "50", "--judge-model", "haiku", "--out", "/tmp/r.json", "--dry-run", "--max-queries", "40",
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if !o.Since.Equal(time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)) || !reflect.DeepEqual(o.Repos, []string{"owner/app", "owner/lib"}) ||
		o.K != 5 || o.JudgeBudget != 50 || o.JudgeModel != "haiku" || o.Out != "/tmp/r.json" || !o.DryRun || o.MaxQueries != 40 {
		t.Errorf("parsed = %+v", o)
	}

	for _, gone := range [][]string{
		{"--engines", "fts"}, {"--eval-port", "19999"}, {"--eval-project", "x"}, {"--max-retain-tokens", "100"},
	} {
		args := append([]string{"--split", "2026-11-20T00:00:00Z"}, gone...)
		if _, err := parseMemoryEvalFlags(args, now); err == nil {
			t.Errorf("%s accepted", gone[0])
		}
	}
	if _, err := parseMemoryEvalFlags(nil, now); err == nil || !strings.Contains(err.Error(), "--split") {
		t.Errorf("missing --split: %v", err)
	}
}
