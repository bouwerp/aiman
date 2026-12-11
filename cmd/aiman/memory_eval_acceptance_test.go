// Acceptance tests for B3. Do not edit.
//
// Spec: docs/specs/shared-memory.md 13.3, CLI `aiman memory eval`. These
// tests parse and validate flags only: no Docker, network or LLM.
//
// Contract assumed (cmd/aiman/memory_eval.go; runMemory routes "eval"):
//
//	type memoryEvalOpts struct {
//		Since, Split time.Time
//		Repos        []string
//		K            int
//		JudgeBudget  int
//		JudgeModel   string
//		Out          string
//		Engines      []string
//		EvalPort     int
//		EvalProject  string
//	}
//	const memoryEvalUsage = "..." // names every flag
//	func parseMemoryEvalFlags(args []string, now time.Time, servePort int) (memoryEvalOpts, error)
//	func runMemoryEval(args []string, stdout io.Writer) error
//
// Run: go test ./cmd/aiman -run TestMemoryEval

package main

import (
	"bytes"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/memory/engine"
)

var memEvalNow = time.Date(2026, 12, 11, 15, 0, 0, 0, time.Local)

func memEvalParse(t *testing.T, args ...string) (memoryEvalOpts, error) {
	t.Helper()
	return parseMemoryEvalFlags(args, memEvalNow, 0)
}

func TestMemoryEvalDefaults(t *testing.T) {
	o, err := memEvalParse(t, "--split", "2026-12-01")
	if err != nil {
		t.Fatal(err)
	}
	if !o.Split.Equal(time.Date(2026, 12, 1, 0, 0, 0, 0, time.Local)) {
		t.Fatalf("Split = %v, want local midnight 2026-12-01", o.Split)
	}
	if !o.Since.Equal(memEvalNow.Add(-30 * 24 * time.Hour)) {
		t.Fatalf("Since = %v, want 30d back", o.Since)
	}
	if o.K != 8 || o.JudgeBudget != 200 || o.JudgeModel != "sonnet" {
		t.Fatalf("K %d JudgeBudget %d JudgeModel %q", o.K, o.JudgeBudget, o.JudgeModel)
	}
	if !slices.Equal(o.Engines, []string{"hindsight", "fts"}) {
		t.Fatalf("Engines = %v", o.Engines)
	}
	if o.EvalPort != 18898 || o.EvalProject != "aiman-memory-eval" {
		t.Fatalf("eval engine %d %q", o.EvalPort, o.EvalProject)
	}
	if len(o.Repos) != 0 || o.Out != "" {
		t.Fatalf("Repos %v Out %q", o.Repos, o.Out)
	}
}

func TestMemoryEvalParsesFlags(t *testing.T) {
	o, err := memEvalParse(t, "--since", "7d", "--split", "2026-12-05T10:00:00Z", "--repos", "owner/app,Owner/Lib",
		"--k", "12", "--judge-budget", "0", "--judge-model", "opus", "--out", "/tmp/r.json", "--engines", "fts",
		"--eval-port", "19001", "--eval-project", "memeval-x")
	if err != nil {
		t.Fatal(err)
	}
	if !o.Since.Equal(memEvalNow.Add(-7 * 24 * time.Hour)) {
		t.Fatalf("Since = %v", o.Since)
	}
	if !o.Split.Equal(time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("Split = %v", o.Split)
	}
	if !slices.Equal(o.Repos, []string{"owner/app", "Owner/Lib"}) || o.K != 12 || o.JudgeBudget != 0 ||
		o.JudgeModel != "opus" || o.Out != "/tmp/r.json" || !slices.Equal(o.Engines, []string{"fts"}) ||
		o.EvalPort != 19001 || o.EvalProject != "memeval-x" {
		t.Fatalf("opts = %+v", o)
	}
	o, err = memEvalParse(t, "--since", "2026-11-01", "--split", "2026-12-01")
	if err != nil {
		t.Fatal(err)
	}
	if !o.Since.Equal(time.Date(2026, 11, 1, 0, 0, 0, 0, time.Local)) {
		t.Fatalf("Since date = %v", o.Since)
	}
	o, err = memEvalParse(t, "--since", "36h", "--split", "2026-12-11")
	if err != nil {
		t.Fatal(err)
	}
	if !o.Since.Equal(memEvalNow.Add(-36 * time.Hour)) {
		t.Fatalf("Since duration = %v", o.Since)
	}
}

func TestMemoryEvalRejects(t *testing.T) {
	cases := []struct {
		name string
		args []string
		in   string // a word the error must hold
	}{
		{"no split", nil, "--split"},
		{"bad split", []string{"--split", "nope"}, "--split"},
		{"split before since", []string{"--since", "2026-12-05", "--split", "2026-12-01"}, "--split"},
		{"split in the future", []string{"--split", "2027-01-01"}, "--split"},
		{"bad since", []string{"--since", "yesterday", "--split", "2026-12-01"}, "--since"},
		{"k zero", []string{"--split", "2026-12-01", "--k", "0"}, "--k"},
		{"k too big", []string{"--split", "2026-12-01", "--k", "51"}, "--k"},
		{"negative budget", []string{"--split", "2026-12-01", "--judge-budget", "-1"}, "--judge-budget"},
		{"unknown engine", []string{"--split", "2026-12-01", "--engines", "hindsight,bogus"}, "bogus"},
		{"repeated engine", []string{"--split", "2026-12-01", "--engines", "fts,fts"}, "fts"},
		{"bad repo", []string{"--split", "2026-12-01", "--repos", "owner/app,notarepo"}, "notarepo"},
		{"positional", []string{"--split", "2026-12-01", "extra"}, "extra"},
		{"unknown flag", []string{"--split", "2026-12-01", "--bogus-flag"}, "bogus-flag"},
	}
	for _, c := range cases {
		_, err := memEvalParse(t, c.args...)
		if err == nil {
			t.Errorf("%s: want an error", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.in) {
			t.Errorf("%s: error %q does not name %q", c.name, err, c.in)
		}
	}
	if _, err := memEvalParse(t, "--split", "2026-12-01", "--k", "50"); err != nil {
		t.Errorf("--k 50: %v", err)
	}
	if _, err := memEvalParse(t, "--split", "2026-12-01", "--k", "1"); err != nil {
		t.Errorf("--k 1: %v", err)
	}
}

func TestMemoryEvalRefusesServesEngine(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		servePort int
	}{
		{"default port", []string{"--eval-port", strconv.Itoa(engine.DefaultPort)}, 0},
		{"default port named by serve", []string{"--eval-port", strconv.Itoa(engine.DefaultPort)}, engine.DefaultPort},
		{"serve's configured port", []string{"--eval-port", "19500"}, 19500},
		{"serve's project", []string{"--eval-project", engine.Project}, 0},
	}
	for _, c := range cases {
		args := append([]string{"--split", "2026-12-01"}, c.args...)
		_, err := parseMemoryEvalFlags(args, memEvalNow, c.servePort)
		if err == nil {
			t.Errorf("%s: want a refusal", c.name)
			continue
		}
		if !strings.Contains(err.Error(), "serve") {
			t.Errorf("%s: error %q does not name serve", c.name, err)
		}
	}
	// serve on another port: the default eval port is fine.
	if _, err := parseMemoryEvalFlags([]string{"--split", "2026-12-01"}, memEvalNow, 19500); err != nil {
		t.Fatalf("defaults with serve on 19500: %v", err)
	}
	if _, err := parseMemoryEvalFlags([]string{"--split", "2026-12-01", "--eval-port", "18898"}, memEvalNow, 18898); err == nil {
		t.Fatal("eval port equal to serve's port: want a refusal")
	}
}

func TestMemoryEvalHelp(t *testing.T) {
	flags := []string{"--split", "--since", "--repos", "--k", "--judge-budget", "--judge-model", "--out",
		"--engines", "--eval-port", "--eval-project"}
	for _, f := range flags {
		if !strings.Contains(memoryEvalUsage, f) {
			t.Errorf("memoryEvalUsage does not name %s", f)
		}
	}
	for _, args := range [][]string{{"eval", "--help"}, {"eval", "-h"}} {
		var out bytes.Buffer
		if err := runMemory(args, &out); err != nil {
			t.Fatalf("runMemory(%v) = %v", args, err)
		}
		if !strings.Contains(out.String(), "--split") || !strings.Contains(out.String(), "--engines") {
			t.Fatalf("help output = %q", out.String())
		}
	}
	var out bytes.Buffer
	if err := runMemoryEval([]string{"--help"}, &out); err != nil {
		t.Fatalf("runMemoryEval --help = %v", err)
	}
	if !strings.Contains(out.String(), "memory eval") {
		t.Fatalf("help output = %q", out.String())
	}
}

func TestMemoryEvalBadFlagsRunNothing(t *testing.T) {
	var out bytes.Buffer
	err := runMemoryEval([]string{"--split", "nope"}, &out)
	if err == nil {
		t.Fatal("runMemoryEval with a bad --split: want an error")
	}
}
