package server

import (
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/cgroup"
	"github.com/bouwerp/aiman/internal/infra/config"
)

func TestSettingsSetRefusesSliceAboveUserSlice(t *testing.T) {
	srv, calls, _ := settingsRig(t)
	// The rig's user slice memory.high is 24G.
	resp := rulesCall(t, srv, "", "resources.settings_set", map[string]any{
		"sessions_slice": map[string]any{"memory_high": "30G"},
	})
	if resp.Error == nil || resp.Error.Code != CodeInvalidParams || !strings.Contains(resp.Error.Message, "user slice") {
		t.Fatalf("slice above user slice: %+v", resp)
	}
	if len(*calls) != 0 {
		t.Fatalf("a refused call reached systemd: %v", *calls)
	}
}

func TestSettingsSetLowersSliceAfterScopesAndResetsToDerived(t *testing.T) {
	srv, calls, home := settingsRig(t)
	settingsResult(t, rulesCall(t, srv, "", "resources.settings_set", map[string]any{
		"sessions_slice": map[string]any{"memory_high": "8G"},
	}))
	var order []string
	for _, c := range *calls {
		line := strings.Join(c, " ")
		switch {
		case strings.Contains(line, cgroup.SessionsSlice):
			order = append(order, "slice")
		case strings.Contains(line, "aiman-session-a.scope"):
			order = append(order, "scope")
		}
	}
	if strings.Join(order, ",") != "scope,slice" {
		t.Fatalf("lowering order %v", order)
	}
	got := settingsResult(t, rulesCall(t, srv, "", "resources.settings_set", map[string]any{
		"sessions_slice": map[string]any{"memory_high": ""},
	}))
	if sl := got["sessions_slice"].(map[string]any); sl["derived"] != true || sl["memory_high"].(float64) != float64(cgroup.DefaultSliceMemoryHigh(24<<30)) {
		t.Fatalf("derived slice: %+v", sl)
	}
	cfg, _, _ := config.HostResourcesStore{Home: home}.Load()
	if cfg.SessionsSlice.MemoryHigh != "" {
		t.Fatalf("stored slice %q", cfg.SessionsSlice.MemoryHigh)
	}
}

func TestSettingsSetWithoutStoreIsUnavailable(t *testing.T) {
	srv, _ := resourcesRig(t)
	resp := rulesCall(t, srv, "", "resources.settings_set", map[string]any{"session": map[string]any{"memory_high": "8G"}})
	if resp.Error == nil || resp.Error.Code != CodeUnavailable {
		t.Fatalf("no store: %+v", resp)
	}
}

func TestScopeLauncherReadsLiveLimits(t *testing.T) {
	srv, calls, _ := settingsRig(t)
	settingsResult(t, rulesCall(t, srv, "", "resources.settings_set", map[string]any{
		"session": map[string]any{"memory_high": "12G", "memory_max": "20G"},
	}))
	*calls = nil
	// Session a's scope exists: Launch applies limits to it, ignoring the
	// stale limits the caller passes.
	_, join := srv.ScopeLauncher(srv.resourceOptions().Systemd).Launch("a", cgroup.Limits{MemoryHigh: 1 << 30})
	if join == "" || len(*calls) == 0 || !strings.Contains(strings.Join((*calls)[len(*calls)-1], " "), "MemoryHigh=12884901888") {
		t.Fatalf("launch used stale limits: join=%q calls=%v", join, *calls)
	}
}
