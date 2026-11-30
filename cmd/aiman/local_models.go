package main

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/agentupdate"
	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/localmodels"
)

// localModelsRetry is the wait before each retry while a block is
// unavailable; the last one repeats.
var localModelsRetry = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute}

// localModelsAgents are the agents whose update reapplies local_models.
var localModelsAgents = map[string]bool{"pi": true, "qwen": true, "opencode": true}

// localModelsHolder keeps serve's last local_models Result and runs Apply on
// one goroutine.
type localModelsHolder struct {
	blocks  []config.LocalModel
	home    string
	apply   func(ctx context.Context, blocks []config.LocalModel, opts localmodels.Options) (localmodels.Result, error)
	changed func()
	retry   []time.Duration

	kick chan struct{}

	mu   sync.Mutex
	last localmodels.Result
	ok   bool
}

func newLocalModels(blocks []config.LocalModel, home string, changed func()) *localModelsHolder {
	return &localModelsHolder{
		blocks:  blocks,
		home:    home,
		apply:   localmodels.Apply,
		changed: changed,
		retry:   localModelsRetry,
		kick:    make(chan struct{}, 1),
	}
}

// Last is the last Apply's Result; ok is false before the first one ends.
func (h *localModelsHolder) Last() (localmodels.Result, bool) {
	if h == nil {
		return localmodels.Result{}, false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.last, h.ok
}

// Kick asks the loop to apply again soon.
func (h *localModelsHolder) Kick() {
	if h == nil {
		return
	}
	select {
	case h.kick <- struct{}{}:
	default:
	}
}

// OnApplied kicks the loop after a successful Pi, Qwen or OpenCode update.
func (h *localModelsHolder) OnApplied(a agentupdate.Applied) {
	if a.OK && localModelsAgents[a.Agent] {
		h.Kick()
	}
}

// Run applies at once, again on each Kick, and while a block is unavailable
// after each retry wait, until ctx ends.
func (h *localModelsHolder) Run(ctx context.Context) {
	tries := 0
	for {
		res, err := h.apply(ctx, h.blocks, localmodels.Options{Home: h.home})
		if err != nil {
			log.Printf("local models: %v", err)
		}
		h.mu.Lock()
		prev, had := h.last, h.ok
		h.last, h.ok = res, true
		h.mu.Unlock()
		if h.changed != nil && (res.Changed || !had || !sameQwen(prev.Qwen, res.Qwen)) {
			h.changed()
		}
		var timer *time.Timer
		var wait <-chan time.Time
		if len(res.Unavailable) > 0 {
			timer = time.NewTimer(h.retry[min(tries, len(h.retry)-1)])
			wait = timer.C
			tries++
		} else {
			tries = 0
		}
		select {
		case <-ctx.Done():
			stopTimer(timer)
			return
		case <-h.kick:
		case <-wait:
		}
		stopTimer(timer)
	}
}

func sameQwen(a, b []localmodels.QwenEntry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func stopTimer(t *time.Timer) {
	if t != nil {
		t.Stop()
	}
}
