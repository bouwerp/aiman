package main

import (
	"context"
	"database/sql"
	"log"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/infra/config"
	"github.com/bouwerp/aiman/internal/infra/remotesvc"
	"github.com/bouwerp/aiman/internal/memory"
	"github.com/bouwerp/aiman/internal/memory/engine"
	"github.com/bouwerp/aiman/internal/server"
	"github.com/bouwerp/aiman/internal/sharedkeys"
)

// memoryDrainEvery is how often serve sends the retain queue to the engine.
const memoryDrainEvery = 10 * time.Second

// memoryAPIContainer is the engine's API container: compose project
// engine.Project, service api.
const memoryAPIContainer = engine.Project + "-api-1"

// wireMemory starts the engine reconciler on every path (it stops the unit
// when memory is off) and builds the shared-memory broker when memory is on
// and Docker compose answers at serve start, then drains its retain queue
// every memoryDrainEvery on ctx. A broker failure leaves memory off with one
// log line.
func wireMemory(ctx context.Context, srv *server.Server, mc config.MemoryConfig, home string, db *sql.DB, turns memory.TurnReader) {
	dir := engine.DefaultDir(home)
	r := newMemoryReconciler(srv, mc, home)
	srv.OnPressureOpen(r.Kick)
	srv.SetMemoryEngineState(func() (string, string) {
		st := r.Status()
		return string(st.State), st.Error
	})
	go r.Run(ctx)

	if !mc.EnabledOrDefault() {
		return
	}
	if err := engine.DockerCLI().Compose(ctx); err != nil {
		log.Printf("memory: off until serve restarts with Docker compose: %v", err)
		return
	}
	key, err := engine.EnsureKey(dir)
	if err != nil {
		log.Printf("memory: off: engine key: %v", err)
		return
	}
	b, err := memory.NewBroker(memory.Options{
		Client: memory.NewClient(engine.BaseURL(mc.PortOrDefault()), key, nil),
		DB:     db,
		Dir:    dir,
		Config: memory.Config{
			RetainEvery:       mc.RetainEveryOrDefault(),
			DailyRetainTokens: mc.DailyRetainTokensOrDefault(),
			RecallBudget:      mc.RecallBudgetOrDefault(),
		},
		LLM:         memoryLLMState(home, mc.LLMProviderOrDefault()),
		Turns:       turns,
		ImageDigest: memoryImageDigest,
		WantDigest:  imageDigest(engine.HindsightImage),
	})
	if err != nil {
		log.Printf("memory: off: %v", err)
		return
	}
	srv.SetMemory(b)
	srv.SetMemoryHome(home)
	go func() {
		t := time.NewTicker(memoryDrainEvery)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := b.Drain(ctx); err != nil && ctx.Err() == nil {
					log.Printf("memory: drain: %v", err)
				}
			}
		}
	}()
}

// newMemoryReconciler builds the engine reconciler with serve's real seams
// (docs/specs/shared-memory.md 14.5).
func newMemoryReconciler(srv *server.Server, mc config.MemoryConfig, home string) *engine.Reconciler {
	dir := engine.DefaultDir(home)
	port := mc.PortOrDefault()
	base := engine.Options{
		Dir:         dir,
		Port:        port,
		LLMProvider: mc.LLMProviderEffective(),
		LLMModel:    mc.LLMModelOrDefault(),
	}
	var warnOnce sync.Once
	var lastWhy string
	var whyMu sync.Mutex
	engineOpts := func() (engine.Options, string) {
		warnOnce.Do(func() {
			for _, w := range mc.MemoryWarnings() {
				log.Printf("memory: %s", w)
			}
		})
		key, opts, why := memoryEngineKey(home, base)
		whyMu.Lock()
		if why != lastWhy && why != "" {
			log.Printf("memory: %s", why)
		}
		lastWhy = why
		whyMu.Unlock()
		return opts, key
	}
	return engine.NewReconciler(engine.ReconcileOptions{
		Enabled:  mc.EnabledOrDefault(),
		Engine:   engineOpts,
		UnitPath: filepath.Join(home, ".config", "systemd", "user", engine.DefaultUnit),
		UnitFile: []byte(remotesvc.UnitFile(remotesvc.KindMemory)),
		Units:    engine.SystemctlUser,
		Docker:   engine.DockerCLI(),
		Health: func(ctx context.Context) error {
			key, err := engine.EnsureKey(dir)
			if err != nil {
				return err
			}
			return engine.Health(ctx, engine.BaseURL(port), key)
		},
		Host: engine.LinuxHost(),
		Gate: srv.PressureOpen,
	})
}

// memoryLLMState answers the broker's LLM state: "none" unless the provider
// is anthropic, else "ok" while Pi's auth holds an Anthropic key and
// "missing_key" when it does not. The key file is read at most once a minute.
func memoryLLMState(home, provider string) func() string {
	if provider != config.MemoryLLMAnthropic {
		return func() string { return "none" }
	}
	var (
		mu     sync.Mutex
		state  string
		readAt time.Time
	)
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		if state != "" && time.Since(readAt) < time.Minute {
			return state
		}
		readAt = time.Now()
		_, ok, err := sharedkeys.PiAnthropicKey(home)
		if err != nil {
			log.Printf("memory: reading Pi's auth: %v", err)
		}
		state = "missing_key"
		if ok {
			state = "ok"
		}
		return state
	}
}

// memoryImageDigest is the digest of the image the engine's API container
// runs, "" when docker cannot say.
func memoryImageDigest(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "inspect", "--format", "{{.Config.Image}}", memoryAPIContainer).Output() //nolint:gosec // G204: fixed binary and arguments
	if err != nil {
		return ""
	}
	return imageDigest(strings.TrimSpace(string(out)))
}

// imageDigest is the part of an image reference after '@', "" when it has none.
func imageDigest(ref string) string {
	_, digest, ok := strings.Cut(ref, "@")
	if !ok {
		return ""
	}
	return digest
}
