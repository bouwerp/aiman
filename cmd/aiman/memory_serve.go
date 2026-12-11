package main

import (
	"context"
	"database/sql"
	"log"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/bouwerp/aiman/internal/infra/config"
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

// wireMemory builds the shared-memory broker when memory.enabled is true and
// hands it to serve, then drains its retain queue every memoryDrainEvery on
// ctx. Any failure leaves memory off with one log line.
func wireMemory(ctx context.Context, srv *server.Server, mc config.MemoryConfig, home string, db *sql.DB, turns memory.TurnReader) {
	if !mc.EnabledOrDefault() {
		return
	}
	dir := engine.DefaultDir(home)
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
