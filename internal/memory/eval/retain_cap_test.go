package eval_test

import "testing"

func TestEvalStopsRetainingAtTokenLimit(t *testing.T) {
	r := newEvRig()
	r.cfg.MaxRetainTokens = 100 // alpha reports 500 per bank
	rep := r.run(t)
	a, b := rep.Engines[0], rep.Engines[1]
	if a.Retains != 0 || a.RetainFailed != 0 || a.RetainSkipped != 2 {
		t.Fatalf("alpha retains %d failed %d skipped %d, want 0/0/2", a.Retains, a.RetainFailed, a.RetainSkipped)
	}
	if len(r.alpha.of("Retain")) != 0 {
		t.Fatal("alpha retained past the limit")
	}
	if b.Retains != 2 || b.RetainSkipped != 0 {
		t.Fatalf("beta (no spend counts) retains %d skipped %d, want 2/0", b.Retains, b.RetainSkipped)
	}
}

func TestEvalNoLimitRetainsAll(t *testing.T) {
	r := newEvRig()
	rep := r.run(t)
	if a := rep.Engines[0]; a.Retains != 2 || a.RetainSkipped != 0 {
		t.Fatalf("alpha %+v", a)
	}
}
