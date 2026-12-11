// Acceptance tests for A3. Do not edit.
package ui

// TUI Memory page engine state, docs/specs/shared-memory.md section 14.6.
//
// Contract assumed: memStatus reads engine.state and engine.error from
// memory.status. When state is not empty the page renders the line
// "engine state <state>", and when error is not empty the error text on the
// line after it. An older serve sends neither key: no "engine state" line.
// The answer renders also when enabled is false (no broker: memory off, or
// the engine never came up), so the operator sees why.
//
// Helpers reused from memory_page_acceptance_test.go: openMemoryFromMenu,
// memDrain; from other tests: oneRemoteCfg, mockSessionRepo.
//
// Run: go test ./internal/ui -run MemoryPageEngineState

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/config"
)

func memoryPageAnswering(t *testing.T, status string) *Model {
	t.Helper()
	prev := memoryRPC
	memoryRPC = func(_ context.Context, _ config.Remote, method string, _ any) (json.RawMessage, error) {
		if method != "memory.status" {
			t.Errorf("unexpected call %s", method)
		}
		return json.RawMessage(status), nil
	}
	t.Cleanup(func() { memoryRPC = prev })
	m := NewModel(oneRemoteCfg(), nil, nil, &mockSessionRepo{}, nil, nil, nil)
	memDrain(m, openMemoryFromMenu(t, m))
	return m
}

func TestMemoryPageEngineStateFailing(t *testing.T) {
	m := memoryPageAnswering(t, `{"type":"memory_status","enabled":true,
 "engine":{"healthy":false,"version":"","image_digest":"","digest_ok":false,
  "state":"failing","error":"docker compose pull: exit status 1: manifest unknown"},
 "llm":"ok","queue":{"queued":4,"held":0,"sent":0,"failed":0},
 "today":{"tokens":0,"cap":2000000},"banks":[],"recall_failed_24h":0}`)
	out := m.renderMemoryPageView()
	if !strings.Contains(out, "engine state failing") {
		t.Errorf("page lacks the engine state line:\n%s", out)
	}
	if !strings.Contains(out, "manifest unknown") {
		t.Errorf("page lacks the engine error:\n%s", out)
	}
	if !strings.Contains(out, "queued 4") {
		t.Errorf("state line replaced the rest of the status:\n%s", out)
	}
}

func TestMemoryPageEngineStateRunning(t *testing.T) {
	m := memoryPageAnswering(t, `{"type":"memory_status","enabled":true,
 "engine":{"healthy":true,"version":"1.3.2","image_digest":"sha256:abc","digest_ok":true,"state":"running","error":""},
 "llm":"ok","queue":{"queued":0,"held":0,"sent":1,"failed":0},
 "today":{"tokens":10,"cap":2000000},"banks":[],"recall_failed_24h":0}`)
	out := m.renderMemoryPageView()
	if !strings.Contains(out, "engine state running") {
		t.Errorf("page lacks the engine state line:\n%s", out)
	}
	if !strings.Contains(out, "1.3.2") {
		t.Errorf("page lacks the engine version:\n%s", out)
	}
}

func TestMemoryPageEngineStateWithoutBroker(t *testing.T) {
	m := memoryPageAnswering(t, `{"type":"memory_status","enabled":false,
 "engine":{"healthy":false,"version":"","image_digest":"","digest_ok":false,
  "state":"no_docker","error":"docker: 'compose' is not a docker command"},
 "llm":"","queue":{"queued":0,"held":0,"sent":0,"failed":0},
 "today":{"tokens":0,"cap":0},"banks":[],"recall_failed_24h":0}`)
	out := m.renderMemoryPageView()
	if !strings.Contains(out, "engine state no_docker") || !strings.Contains(out, "not a docker command") {
		t.Errorf("page hides why memory is off:\n%s", out)
	}
}

func TestMemoryPageEngineStateOlderServe(t *testing.T) {
	m := memoryPageAnswering(t, `{"type":"memory_status","enabled":true,
 "engine":{"healthy":true,"version":"1.3.2","image_digest":"sha256:abc","digest_ok":true},
 "llm":"ok","queue":{"queued":0,"held":0,"sent":0,"failed":0},
 "today":{"tokens":0,"cap":2000000},"banks":[],"recall_failed_24h":0}`)
	out := m.renderMemoryPageView()
	if strings.Contains(out, "engine state") {
		t.Errorf("older serve answer drew an engine state line:\n%s", out)
	}
	if !strings.Contains(out, "1.3.2") {
		t.Errorf("page lacks the engine version:\n%s", out)
	}
}
