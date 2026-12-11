package eval_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/bouwerp/aiman/internal/memory"
	"github.com/bouwerp/aiman/internal/memory/eval"
)

// failEngine refuses every retain with an error naming the call.
type failEngine struct {
	*evEngine
	n int
}

func (e *failEngine) Retain(_ context.Context, bank, op string, _ memory.RetainItem) error {
	e.note("Retain", bank, op)
	e.n++
	return fmt.Errorf("hindsight POST memories: HTTP 422\ncall %d key %s", e.n, evSecret)
}

func TestEvalKeepsFirstRetainErrorsRedacted(t *testing.T) {
	r := newEvRig()
	for i := range 6 {
		r.src.sessions = append(r.src.sessions, eval.Session{ID: fmt.Sprintf("more%d", i), Repo: "owner/app",
			Start: evSince.Add(time.Duration(72+i) * time.Hour), Turns: evTurns("more work", evProse("more"))})
	}
	fe := &failEngine{evEngine: r.alpha}
	rep, err := eval.Run(context.Background(), r.cfg, r.src, map[string]memory.Engine{"alpha": fe}, r.judge)
	if err != nil {
		t.Fatal(err)
	}
	a := rep.Engines[0]
	if a.RetainFailed <= eval.MaxRetainErrors {
		t.Fatalf("only %d failures; the test needs more than %d", a.RetainFailed, eval.MaxRetainErrors)
	}
	if len(a.RetainErrors) != eval.MaxRetainErrors {
		t.Fatalf("kept %d errors, want %d: %q", len(a.RetainErrors), eval.MaxRetainErrors, a.RetainErrors)
	}
	for i, line := range a.RetainErrors {
		if strings.Contains(line, evSecret) {
			t.Fatalf("error %d holds the secret: %q", i, line)
		}
		if strings.ContainsAny(line, "\n\r") {
			t.Fatalf("error %d spans lines: %q", i, line)
		}
		if want := fmt.Sprintf("retain: hindsight POST memories: HTTP 422 call %d key ", i+1); !strings.HasPrefix(line, want) {
			t.Fatalf("error %d = %q, want prefix %q", i, line, want)
		}
	}
}

func TestEvalRetainErrorNamesOperationState(t *testing.T) {
	r := newEvRig()
	r.alpha.opState = "failed"
	rep := r.run(t)
	a := rep.Engines[0]
	if a.Name != "alpha" || len(a.RetainErrors) == 0 || a.RetainErrors[0] != "operation failed" {
		t.Fatalf("alpha errors %q", a.RetainErrors)
	}
}

func TestEvalRetainErrorOnTimeoutNamesState(t *testing.T) {
	r := newEvRig()
	r.alpha.opState = "pending"
	r.cfg.RetainTimeout = 5 * r.cfg.Poll
	rep := r.run(t)
	a := rep.Engines[0]
	if len(a.RetainErrors) == 0 || !strings.HasPrefix(a.RetainErrors[0], "operation still pending after ") {
		t.Fatalf("alpha errors %q", a.RetainErrors)
	}
}

func TestEvalSucceedingRetainsKeepNoErrors(t *testing.T) {
	rep := newEvRig().run(t)
	for _, e := range rep.Engines {
		if e.RetainErrors != nil {
			t.Fatalf("%s errors %q", e.Name, e.RetainErrors)
		}
	}
}

// Hindsight 1.3.2 answers 422 to an operation_id that is not a UUID.
func TestEvalOperationIDsAreUUIDs(t *testing.T) {
	r := newEvRig()
	r.run(t)
	calls := r.alpha.of("Retain")
	if len(calls) == 0 {
		t.Fatal("no retains")
	}
	for _, c := range calls {
		if _, err := uuid.Parse(c.Arg); err != nil || len(c.Arg) != 36 {
			t.Fatalf("operation id %q is not a UUID: %v", c.Arg, errors.Join(err))
		}
	}
}

func TestEvalMaxTrainKeepsNewest(t *testing.T) {
	r := newEvRig()
	r.cfg.MaxTrain = 1
	rep := r.run(t)
	if rep.Train != 1 {
		t.Fatalf("train %d, want 1", rep.Train)
	}
	rc := r.alpha.of("Retain")
	if len(rc) != 1 || rc[0].Bank != evLib {
		t.Fatalf("retains %+v, want only pre2 into lib", rc)
	}
}

func TestEvalMaxQueriesStops(t *testing.T) {
	r := newEvRig()
	r.cfg.MaxQueries = 1
	rep := r.run(t)
	if rep.Queries != 1 {
		t.Fatalf("queries %d, want 1", rep.Queries)
	}
	for _, c := range r.judge.calls {
		if c.Session != "post1" {
			t.Fatalf("judged %s, want only post1", c.Session)
		}
	}
}
