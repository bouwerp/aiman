package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/memory/eval"
)

func TestMemoryEvalLimitFlags(t *testing.T) {
	o, err := memEvalParse(t, "--split", "2026-12-07", "--max-train", "2", "--max-queries", "3")
	if err != nil {
		t.Fatal(err)
	}
	if o.MaxTrain != 2 || o.MaxQueries != 3 {
		t.Fatalf("max-train %d max-queries %d, want 2 3", o.MaxTrain, o.MaxQueries)
	}
	o, err = memEvalParse(t, "--split", "2026-12-07")
	if err != nil || o.MaxTrain != 0 || o.MaxQueries != 0 {
		t.Fatalf("defaults %d %d %v, want 0 0", o.MaxTrain, o.MaxQueries, err)
	}
	for _, f := range []string{"--max-train", "--max-queries"} {
		if _, err := memEvalParse(t, "--split", "2026-12-07", f, "-1"); err == nil || !strings.Contains(err.Error(), f) {
			t.Fatalf("%s -1: err %v", f, err)
		}
	}
	if !strings.Contains(memoryEvalUsage, "--max-train") || !strings.Contains(memoryEvalUsage, "--max-queries") {
		t.Fatal("usage does not name the limit flags")
	}
}

func TestMemoryEvalReportPrintsRetainErrors(t *testing.T) {
	var b bytes.Buffer
	writeEvalReport(&b, eval.Report{Split: time.Now(), Engines: []eval.EngineReport{
		{Name: "fts", Retains: 2},
		{Name: "hindsight", RetainFailed: 2, RetainErrors: []string{"retain: HTTP 422", "operation failed"}},
	}})
	out := b.String()
	want := "hindsight retain errors (first 2):\n  retain: HTTP 422\n  operation failed\n"
	if !strings.HasSuffix(out, want) {
		t.Fatalf("report:\n%s\nwant suffix:\n%s", out, want)
	}
	if strings.Contains(out, "fts retain errors") {
		t.Fatalf("report lists errors for fts:\n%s", out)
	}
}
