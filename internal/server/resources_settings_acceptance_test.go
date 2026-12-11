package server

// Acceptance tests for the host-resources design (piece P1). Do not edit.
//
// Contract assumed:
//
//	type ResourcesStore interface {
//		Load() (config.ResourcesConfig, bool, error) // bool: the host file exists
//		Update(fn func(*config.ResourcesConfig) error) (config.ResourcesConfig, error)
//	}
//	func (s *Server) SetResourcesStore(st ResourcesStore)
//
// config.HostResourcesStore{Home} implements it. resources.settings answers
// {"type":"resources_settings", "source": "pushed"|"operator"|"default", ...}.
// resources.settings_set applies to running scopes under resourcesMu and
// answers applied/overridden/over_high/failed; it refuses invalid_params with
// data.over_max when a running session holds at least the new memory_max,
// unless force. session.limits {clear:true} removes the override.

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/config"
)

func settingsRig(t *testing.T) (*Server, *[][]string, string) {
	t.Helper()
	srv, calls := resourcesRig(t)
	home := t.TempDir()
	srv.SetResourcesStore(config.HostResourcesStore{Home: home})
	return srv, calls, home
}

func settingsResult(t *testing.T, resp Response) map[string]any {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("error: %+v", resp.Error)
	}
	raw, _ := json.Marshal(resp.Result)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func idsOf(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, e := range list {
		switch x := e.(type) {
		case string:
			out = append(out, x)
		case map[string]any:
			if id, ok := x["id"].(string); ok {
				out = append(out, id)
			}
		}
	}
	return out
}

func TestResourcesSettingsSetAppliesToRunningScopesAndSaves(t *testing.T) {
	srv, calls, home := settingsRig(t)

	before := settingsResult(t, rulesCall(t, srv, "b", "resources.settings", nil))
	if before["type"] != "resources_settings" || before["source"] == "operator" {
		t.Fatalf("before a save: %+v", before)
	}

	if resp := rulesCall(t, srv, "b", "resources.settings_set", map[string]any{
		"session": map[string]any{"memory_high": "12G"},
	}); resp.Error == nil || resp.Error.Code != CodeNeedsOperator {
		t.Fatalf("session caller: %+v", resp)
	}
	if resp := rulesCall(t, srv, "", "resources.settings_set", map[string]any{
		"session": map[string]any{"memory_high": "20G", "memory_max": "12G"},
	}); resp.Error == nil || resp.Error.Code != CodeInvalidParams {
		t.Fatalf("max below high: %+v", resp)
	}
	if len(*calls) != 0 {
		t.Fatalf("a refused call reached systemd: %v", *calls)
	}

	got := settingsResult(t, rulesCall(t, srv, "", "resources.settings_set", map[string]any{
		"session": map[string]any{"memory_high": "12G", "memory_max": "20G"},
	}))
	if !slices.Contains(idsOf(got["applied"]), "a") {
		t.Fatalf("applied: %+v", got)
	}
	var scopeCall string
	for _, c := range *calls {
		if line := strings.Join(c, " "); strings.Contains(line, "aiman-session-a.scope") {
			scopeCall = line
		}
	}
	if !strings.Contains(scopeCall, "MemoryHigh=12884901888") || !strings.Contains(scopeCall, "MemoryMax=21474836480") {
		t.Fatalf("scope a not set to the new defaults: %v", *calls)
	}
	if l := srv.resourceOptions().sessionLimits("b"); l.MemoryHigh != 12<<30 || l.MemoryMax != 20<<30 {
		t.Fatalf("new sessions do not get the new defaults: %+v", l)
	}

	cfg, exists, err := config.HostResourcesStore{Home: home}.Load()
	if err != nil || !exists || cfg.Session.MemoryHigh != "12G" || cfg.Session.MemoryMax != "20G" {
		t.Fatalf("host file: %+v exists=%v err=%v", cfg, exists, err)
	}
	after := settingsResult(t, rulesCall(t, srv, "", "resources.settings", nil))
	if after["source"] != "operator" {
		t.Fatalf("after a save: %+v", after)
	}

	// The same values again apply again (a timed-out save can be retried).
	*calls = nil
	rulesCall(t, srv, "", "resources.settings_set", map[string]any{
		"session": map[string]any{"memory_high": "12G", "memory_max": "20G"},
	})
	if len(*calls) == 0 {
		t.Fatal("a repeated save did not apply")
	}
}

func TestResourcesSettingsSetRefusesMaxBelowHeldWithoutForce(t *testing.T) {
	srv, calls, _ := settingsRig(t)
	// Session a holds 5G (memory.current in the rig).
	params := map[string]any{"session": map[string]any{"memory_high": "3G", "memory_max": "4G"}}
	resp := rulesCall(t, srv, "", "resources.settings_set", params)
	if resp.Error == nil || resp.Error.Code != CodeInvalidParams {
		t.Fatalf("lowering max under held memory: %+v", resp)
	}
	raw, _ := json.Marshal(resp.Error.Data)
	if !strings.Contains(string(raw), "over_max") || !strings.Contains(string(raw), `"a"`) {
		t.Fatalf("refusal does not name over_max session a: %s", raw)
	}
	if len(*calls) != 0 {
		t.Fatalf("a refused save reached systemd: %v", *calls)
	}
	params["force"] = true
	got := settingsResult(t, rulesCall(t, srv, "", "resources.settings_set", params))
	if !slices.Contains(idsOf(got["applied"]), "a") || !slices.Contains(idsOf(got["over_high"]), "a") {
		t.Fatalf("forced save: %+v", got)
	}
}

func TestResourcesSettingsSetKeepsOverridesOnTop(t *testing.T) {
	srv, calls, _ := settingsRig(t)
	if resp := rulesCall(t, srv, "", "session.limits", map[string]any{"session": "a", "memory_high": "16G", "memory_max": "24G"}); resp.Error != nil {
		t.Fatalf("override: %+v", resp.Error)
	}
	*calls = nil
	got := settingsResult(t, rulesCall(t, srv, "", "resources.settings_set", map[string]any{
		"session": map[string]any{"memory_high": "12G", "memory_max": "20G"},
	}))
	if !slices.Contains(idsOf(got["overridden"]), "a") {
		t.Fatalf("overridden: %+v", got)
	}
	for _, c := range *calls {
		if line := strings.Join(c, " "); strings.Contains(line, "aiman-session-a.scope") && strings.Contains(line, "MemoryHigh=12884901888") {
			t.Fatalf("the default replaced the override: %s", line)
		}
	}
}

func TestSessionLimitsClearRemovesTheOverride(t *testing.T) {
	srv, calls, _ := settingsRig(t)
	if resp := rulesCall(t, srv, "", "session.limits", map[string]any{"session": "a", "memory_high": "16G"}); resp.Error != nil {
		t.Fatalf("override: %+v", resp.Error)
	}
	if resp := rulesCall(t, srv, "b", "session.limits", map[string]any{"session": "a", "clear": true}); resp.Error == nil || resp.Error.Code != CodeNeedsOperator {
		t.Fatalf("session caller clear: %+v", resp)
	}
	*calls = nil
	got := settingsResult(t, rulesCall(t, srv, "", "session.limits", map[string]any{"session": "a", "clear": true}))
	if got["override"] != false {
		t.Fatalf("after clear: %+v", got)
	}
	if srv.resourceOptions().Overrides.Get("a").MemoryHigh != 0 {
		t.Fatal("override file still there")
	}
	if len(*calls) != 1 || !strings.Contains(strings.Join((*calls)[0], " "), "MemoryHigh=6442450944") {
		t.Fatalf("defaults not applied after clear: %v", *calls)
	}
}
