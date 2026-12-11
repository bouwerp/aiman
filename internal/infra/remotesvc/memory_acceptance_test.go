package remotesvc

// Acceptance tests for the shared-memory design (piece M1). Do not edit.
//
// Contract: docs/specs/shared-memory.md section 3.6.

import (
	"regexp"
	"strings"
	"testing"
)

func TestMemoryKindIdentity(t *testing.T) {
	k := KindMemory
	if k != "memory" {
		t.Fatalf("kind %q", k)
	}
	for what, c := range map[string][2]string{
		"unit":   {k.Unit(), "aiman-memory"},
		"binary": {k.Binary(), "aiman"},
		"exec":   {k.ExecLine(), "%h/.local/bin/aiman memory engine run"},
		"log":    {k.LogFile(), "$HOME/.aiman/memory.log"},
		"pid":    {k.PidFile(), "$HOME/.aiman/memory.pid"},
	} {
		if c[0] != c[1] {
			t.Errorf("%s = %q, want %q", what, c[0], c[1])
		}
	}
}

func TestMemoryUnitFile(t *testing.T) {
	u := UnitFile(KindMemory)
	for _, want := range []string{
		"Description=Aiman memory",
		"ExecStart=%h/.local/bin/aiman memory engine run",
		"Restart=on-failure",
		"MemoryMax=3G\n",
		"CPUQuota=",
		"TimeoutStopSec=",
		"WantedBy=default.target",
	} {
		if !strings.Contains(u, want) {
			t.Errorf("unit lacks %q:\n%s", want, u)
		}
	}
	if strings.Contains(u, "KillMode") {
		t.Errorf("memory unit must keep default cgroup cleanup:\n%s", u)
	}
	// No other unit gets the engine's limits.
	for _, k := range []Kind{KindServe, KindGateway, KindTrigger, KindFeed} {
		if strings.Contains(UnitFile(k), "MemoryMax=3G") || strings.Contains(UnitFile(k), "CPUQuota=") {
			t.Errorf("%s unit carries the memory engine's limits", k)
		}
	}
}

func TestMemoryProcPattern(t *testing.T) {
	re := regexp.MustCompile(KindMemory.procPattern())
	if !re.MatchString("/home/u/.local/bin/aiman memory engine run") {
		t.Error("memory pattern misses the engine runner")
	}
	for _, cmd := range []string{
		"/home/u/.local/bin/aiman serve",
		"/home/u/.local/bin/aiman feed collect",
		"/home/u/.local/bin/aiman memory status",
		"/home/u/.local/bin/aiman memory engine health",
		"tail -f /home/u/.aiman/memory.log",
	} {
		if re.MatchString(cmd) {
			t.Errorf("memory pattern matches %q", cmd)
		}
	}
	for _, k := range []Kind{KindServe, KindGateway, KindTrigger, KindFeed} {
		if regexp.MustCompile(k.procPattern()).MatchString("/home/u/.local/bin/aiman memory engine run") {
			t.Errorf("%s pattern matches the memory engine runner", k)
		}
	}
}

func TestMemoryScriptsTouchOnlyTheEngine(t *testing.T) {
	start := nohupStart(KindMemory)
	if !strings.Contains(start, "$HOME/.local/bin/aiman memory engine run") || strings.Contains(start, "aiman serve") {
		t.Fatalf("nohup start:\n%s", start)
	}
	if !strings.Contains(start, "$HOME/.aiman/memory.log") || !strings.Contains(start, "$HOME/.aiman/memory.pid") {
		t.Fatalf("nohup start does not use the memory log and pid:\n%s", start)
	}
	stop := StopScript(KindMemory)
	if strings.Contains(stop, KindServe.procPattern()) || !strings.Contains(stop, KindMemory.procPattern()) {
		t.Fatalf("memory stop:\n%s", stop)
	}
	if probe := ProbeScript(KindMemory); strings.Contains(probe, "aiman.sock") {
		t.Fatalf("memory probe must not claim serve's socket:\n%s", probe)
	}
	for name, s := range map[string]string{
		"restart": RestartScript(KindMemory),
		"logs":    LogsScript(KindMemory, 50),
		"state":   StateScript(KindMemory),
		"start":   StartScript(KindMemory),
	} {
		if !strings.Contains(s, "aiman-memory") {
			t.Errorf("%s script does not name aiman-memory:\n%s", name, s)
		}
	}
	// A serve update or reload never restarts the engine (spec 3.6).
	for name, s := range map[string]string{
		"update": UpdateScript(KindServe, testTag),
		"reload": ReloadScript(KindServe),
	} {
		if strings.Contains(s, "aiman-memory") {
			t.Errorf("serve %s touches the memory engine", name)
		}
	}
}
