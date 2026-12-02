package cgroup

import (
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bouwerp/aiman/internal/procwalk"
)

// reapWait bounds how long Launch waits for a scope's leftover processes to
// exit after SIGKILL. A process in memory reclaim leaves only once it gets
// past it, which the lifted throttle allows.
const reapWait = 5 * time.Second

// reapPoll is how often Launch looks again while it waits.
const reapPoll = 100 * time.Millisecond

// procsOf lists the pids in the cgroup directory dir.
func procsOf(dir string) []int {
	raw, err := os.ReadFile(filepath.Join(dir, "cgroup.procs"))
	if err != nil {
		return nil
	}
	var out []int
	for _, f := range strings.Fields(string(raw)) {
		if pid, err := strconv.Atoi(f); err == nil {
			out = append(out, pid)
		}
	}
	return out
}

func isHolder(pid int) bool {
	raw, ok := procwalk.Cmdline(pid)
	return ok && procwalk.IsHolderCmdline(raw)
}

// Leftovers returns procs when none of them is a pty holder, else nil. A
// scope with no holder is what a stopped session leaves: its agent's jobs
// that outlived it (a background test run, a detached server). A scope that
// still has a holder belongs to a live terminal of the session, whose
// detached jobs are its own, so nothing in it is a leftover.
func Leftovers(procs []int, holder func(int) bool) []int {
	if slices.ContainsFunc(procs, holder) {
		return nil
	}
	return procs
}

// reapLeftovers stops the processes a session's previous terminals left in
// its scope, so a new holder does not join a scope already over its memory
// limit and get throttled before its agent starts. It lifts the throttle
// first so the processes can exit, then SIGKILLs them and waits up to
// reapWait. It reports whether it killed anything.
func (s *Systemd) reapLeftovers(id string) bool {
	dir := s.ScopeDir(id)
	procs := s.procs(dir)
	stray := Leftovers(procs, s.holder)
	if len(stray) == 0 {
		return false
	}
	if err := s.LiftThrottle(dir); err != nil {
		log.Printf("cgroup: %s: lift memory throttle before reaping: %v", ScopeName(id), err)
	}
	for _, pid := range stray {
		_ = s.kill(pid)
	}
	deadline := s.clock().Add(reapWait)
	left := stray
	for {
		now := s.procs(dir)
		left = slices.DeleteFunc(left, func(pid int) bool { return !slices.Contains(now, pid) })
		if len(left) == 0 || !s.clock().Before(deadline) {
			break
		}
		s.sleep(reapPoll)
	}
	// An emptied transient scope is stopped by systemd shortly after. Wait
	// for that, so the new holder starts a fresh scope rather than joining
	// one about to go.
	for len(left) == 0 && s.Active(id) && s.clock().Before(deadline) {
		s.sleep(reapPoll)
	}
	log.Printf("cgroup: %s: killed %d leftover processes, %d still exiting", ScopeName(id), len(stray), len(left))
	return true
}

func (s *Systemd) procs(dir string) []int {
	if s.procsFn != nil {
		return s.procsFn(dir)
	}
	return procsOf(dir)
}

func (s *Systemd) holder(pid int) bool {
	if s.holderFn != nil {
		return s.holderFn(pid)
	}
	return isHolder(pid)
}

func (s *Systemd) kill(pid int) error {
	if s.killFn != nil {
		return s.killFn(pid)
	}
	proc, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return proc.Kill()
}

func (s *Systemd) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *Systemd) sleep(d time.Duration) {
	if s.sleepFn != nil {
		s.sleepFn(d)
		return
	}
	time.Sleep(d)
}
