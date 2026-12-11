package engine

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestReconcileWarmsUpOncePerStart(t *testing.T) {
	g := newRCRig(t, true)
	var n atomic.Int32
	done := make(chan struct{}, 4)
	g.r.o.WarmUp = func(context.Context) { n.Add(1); done <- struct{}{} }
	wait := func() {
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("no warm-up")
		}
	}
	g.running(t)
	wait()
	g.check(t)
	g.check(t)
	time.Sleep(50 * time.Millisecond)
	if n.Load() != 1 {
		t.Fatalf("%d warm-ups in one start, want 1", n.Load())
	}
	// A restart (starting again) warms once more.
	g.r.starting()
	g.check(t)
	wait()
	if n.Load() != 2 {
		t.Fatalf("%d warm-ups after restart, want 2", n.Load())
	}
}
