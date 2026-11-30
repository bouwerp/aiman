package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/agentupdate"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/localmodels"
)

func TestLocalModelsRetriesWhileUnavailableAndKicksOnUpdate(t *testing.T) {
	var mu sync.Mutex
	runs := 0
	unavailable := true
	changed := make(chan struct{}, 10)
	applied := make(chan int, 10)
	h := newLocalModels([]config.LocalModel{{Name: "p4"}}, t.TempDir(), func() { changed <- struct{}{} })
	h.retry = []time.Duration{10 * time.Millisecond}
	h.apply = func(context.Context, []config.LocalModel, localmodels.Options) (localmodels.Result, error) {
		mu.Lock()
		defer mu.Unlock()
		runs++
		res := localmodels.Result{}
		if unavailable && runs < 3 {
			res.Unavailable = []string{"p4"}
		} else {
			res.Qwen = []localmodels.QwenEntry{{ID: "m"}}
		}
		applied <- runs
		return res, nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.Run(ctx)
	for want := 1; want <= 3; want++ {
		select {
		case n := <-applied:
			if n != want {
				t.Fatalf("run %d, want %d", n, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("run %d never came", want)
		}
	}
	// Available now: no more retries until a kick.
	select {
	case <-applied:
		t.Fatal("retried with nothing unavailable")
	case <-time.After(50 * time.Millisecond):
	}
	h.OnApplied(agentupdate.Applied{Agent: "claude", OK: true})
	h.OnApplied(agentupdate.Applied{Agent: "qwen", OK: false})
	select {
	case <-applied:
		t.Fatal("only a successful pi, qwen or opencode update reapplies")
	case <-time.After(50 * time.Millisecond):
	}
	h.OnApplied(agentupdate.Applied{Agent: "opencode", OK: true})
	select {
	case <-applied:
	case <-time.After(2 * time.Second):
		t.Fatal("an opencode update did not reapply")
	}
	if res, ok := h.Last(); !ok || len(res.Qwen) != 1 {
		t.Fatalf("Last = %+v %v", res, ok)
	}
	// First result and the switch to available entries were changes.
	if len(changed) < 2 {
		t.Fatalf("changed called %d times", len(changed))
	}
}
