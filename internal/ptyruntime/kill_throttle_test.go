package ptyruntime

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/bouwerp/aiman/internal/cgroup"
	"github.com/bouwerp/aiman/internal/procwalk"
)

// frozenScope stands in for a scope over its memory.high: the holder is
// stopped (SIGSTOP), so it cannot act on the kill marker until the throttle
// is lifted, which here continues it.
type frozenScope struct {
	mu     sync.Mutex
	holder int
	lifted []string
}

func (f *frozenScope) Launch(string, cgroup.Limits) ([]string, string) { return nil, "" }

func (f *frozenScope) LiftThrottle(dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lifted = append(f.lifted, dir)
	return syscall.Kill(f.holder, syscall.SIGCONT)
}

func TestKillLiftsTheThrottleOfAFrozenHolder(t *testing.T) {
	m := newTestManager(t)
	scope := &frozenScope{}
	m.Scopes = scope
	m.CgroupOf = func(pid int) string { return "/cg/scope-of-" + strconv.Itoa(pid) }
	info, err := m.Create(Spec{ID: "fz", Command: "sleep 300"})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	holder, ok := procwalk.ParentPID(info.PID)
	if !ok {
		t.Fatalf("no parent for agent pid %d", info.PID)
	}
	scope.holder = holder
	if err := syscall.Kill(holder, syscall.SIGSTOP); err != nil {
		t.Fatalf("stop holder: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Kill(holder, syscall.SIGCONT) })

	start := time.Now()
	if err := m.Kill("fz"); err != nil {
		t.Fatalf("kill: %v", err)
	}
	if elapsed := time.Since(start); elapsed > killTimeout {
		t.Fatalf("kill took %s", elapsed)
	}
	want := "/cg/scope-of-" + strconv.Itoa(info.PID)
	if len(scope.lifted) != 1 || scope.lifted[0] != want {
		t.Fatalf("lifted %v, want [%s]", scope.lifted, want)
	}
}

func TestKillTakesTheAgentsLeftoverProcesses(t *testing.T) {
	m := newTestManager(t)
	pidFile := filepath.Join(t.TempDir(), "bg.pid")
	// A background job that ignores SIGHUP and SIGTERM outlives its shell
	// unless the holder kills the tree.
	cmd := "trap '' TERM; nohup sh -c 'trap \"\" TERM HUP; exec sleep 300' >/dev/null 2>&1 & echo $! > " + pidFile + "; exec sleep 300"
	if _, err := m.Create(Spec{ID: "lo", Command: cmd}); err != nil {
		t.Fatalf("create: %v", err)
	}
	var bg int
	waitFor(t, func() bool {
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		bg, err = strconv.Atoi(strings.TrimSpace(string(raw)))
		return err == nil && bg > 0
	})
	if err := m.Kill("lo"); err != nil {
		t.Fatalf("kill: %v", err)
	}
	waitFor(t, func() bool {
		if _, ok := procwalk.ParentPID(bg); !ok {
			return true
		}
		raw, _ := os.ReadFile("/proc/" + strconv.Itoa(bg) + "/stat")
		return strings.Contains(string(raw), ") Z ")
	})
}
