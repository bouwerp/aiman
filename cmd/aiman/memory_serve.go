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
)

// memoryDrainEvery is how often serve sends the retain queue to the engine.
const memoryDrainEvery = 10 * time.Second

// memoryMirrorEvery is how often serve refreshes the host login copies.
const memoryMirrorEvery = 5 * time.Minute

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
	llm := newMemoryLLM(home, mc)
	srv.SetMemoryLLMInfo(llm.info)
	r := newMemoryReconciler(srv, mc, home, llm)
	srv.OnPressureOpen(r.Kick)
	srv.SetMemoryEngineState(func() (string, string) {
		st := r.Status()
		return string(st.State), st.Error
	})
	go r.Run(ctx)

	if !mc.EnabledOrDefault() {
		return
	}
	go llm.mirrorLoop(ctx)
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
		LLM:         llm.state,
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
func newMemoryReconciler(srv *server.Server, mc config.MemoryConfig, home string, llm *memoryLLM) *engine.Reconciler {
	dir := engine.DefaultDir(home)
	port := mc.PortOrDefault()
	return engine.NewReconciler(engine.ReconcileOptions{
		Enabled: mc.EnabledOrDefault(),
		Engine: func() (engine.Options, string) {
			key, opts := llm.resolve()
			return opts, key
		},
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
		WarmUp: func(ctx context.Context) {
			key, err := engine.EnsureKey(dir)
			if err != nil {
				return
			}
			c := memory.NewClient(engine.BaseURL(port), key, nil)
			_, _ = c.Recall(ctx, memory.HostBank, memory.RecallQuery{Query: "warm-up", Types: []string{"world"}, MaxTokens: 64})
		},
	})
}

// memoryLLM keeps serve's latest provider resolution (spec 15.4): the
// reconciler resolves on every step, the mirror loop every
// memoryMirrorEvery, and the broker and memory.status read the result.
type memoryLLM struct {
	home    string
	setting string
	base    engine.Options

	mu      sync.Mutex
	res     memoryResolution
	done    bool
	lastWhy string
}

func newMemoryLLM(home string, mc config.MemoryConfig) *memoryLLM {
	return &memoryLLM{
		home:    home,
		setting: mc.LLMProviderSetting(),
		base: engine.Options{
			Dir:      engine.DefaultDir(home),
			Port:     mc.PortOrDefault(),
			LLMModel: mc.LLM.Model,
		},
	}
}

// resolve runs one resolution and mirror pass, logs a new warning once, and
// returns the LLM key and engine options. Calls are serialised.
func (m *memoryLLM) resolve() (string, engine.Options) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key, opts, res := memoryEngineKey(m.home, m.setting, m.base, time.Now())
	if res.why != m.lastWhy && res.why != "" {
		log.Printf("memory: %s", res.why)
	}
	m.lastWhy = res.why
	m.res, m.done = res, true
	return key, opts
}

// current is the latest resolution, resolving first when there is none.
func (m *memoryLLM) current() memoryResolution {
	m.mu.Lock()
	res, done := m.res, m.done
	m.mu.Unlock()
	if !done {
		m.resolve()
		m.mu.Lock()
		res = m.res
		m.mu.Unlock()
	}
	return res
}

// state is the broker's LLM state: ok, expired, missing_key or none.
func (m *memoryLLM) state() string { return m.current().llmState() }

// info is memory.status's llm_provider, llm_source and llm_logins.
func (m *memoryLLM) info() server.MemoryLLMInfo { return m.current().llmInfo() }

// mirrorLoop refreshes the login copies every memoryMirrorEvery until ctx
// ends. It never writes compose.yaml or restarts the engine.
func (m *memoryLLM) mirrorLoop(ctx context.Context) {
	t := time.NewTicker(memoryMirrorEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.resolve()
		}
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
