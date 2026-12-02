package cgroup

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"
)

func TestLeftovers(t *testing.T) {
	holder := func(pid int) bool { return pid == 10 }
	if got := Leftovers([]int{3, 4}, holder); !reflect.DeepEqual(got, []int{3, 4}) {
		t.Fatalf("no holder: got %v, want every process", got)
	}
	if got := Leftovers([]int{3, 10, 11}, holder); got != nil {
		t.Fatalf("holder present: got %v, want nothing", got)
	}
	if got := Leftovers(nil, holder); len(got) != 0 {
		t.Fatalf("empty scope: got %v", got)
	}
}

// fakeScope is a session scope whose processes the test controls. Killing
// the last one removes the scope, as systemd does with an empty transient
// scope.
type fakeScope struct {
	t      *testing.T
	s      *Systemd
	calls  [][]string
	procs  []int
	killed []int
}

func newFakeScope(t *testing.T, id string, procs []int, holders ...int) *fakeScope {
	t.Helper()
	f := &fakeScope{t: t, procs: procs}
	f.s = NewSystemd(t.TempDir(), func(_ context.Context, name string, args ...string) ([]byte, error) {
		f.calls = append(f.calls, append([]string{name}, args...))
		return nil, nil
	})
	dir := f.s.ScopeDir(id)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.procs"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(0, 0)
	f.s.procsFn = func(string) []int { return slices.Clone(f.procs) }
	f.s.holderFn = func(pid int) bool { return slices.Contains(holders, pid) }
	f.s.killFn = func(pid int) error {
		f.killed = append(f.killed, pid)
		f.procs = slices.DeleteFunc(f.procs, func(p int) bool { return p == pid })
		if len(f.procs) == 0 {
			_ = os.RemoveAll(dir)
		}
		return nil
	}
	f.s.now = func() time.Time { return clock }
	f.s.sleepFn = func(d time.Duration) { clock = clock.Add(d) }
	return f
}

func TestLaunchKillsLeftoversAndStartsFreshScope(t *testing.T) {
	f := newFakeScope(t, "s1", []int{927337, 928102})
	l := Limits{MemoryHigh: 6 << 30}
	prefix, join := f.s.Launch("s1", l)
	if join != "" || !reflect.DeepEqual(prefix, RunArgv("s1", l)) {
		t.Fatalf("Launch = %v, %q; want a fresh scope", prefix, join)
	}
	if !reflect.DeepEqual(f.killed, []int{927337, 928102}) {
		t.Fatalf("killed %v, want both leftovers", f.killed)
	}
	lift := []string{"systemctl", "--user", "set-property", "--runtime", "aiman-session-s1.scope", "MemoryHigh=infinity"}
	if len(f.calls) == 0 || !reflect.DeepEqual(f.calls[0], lift) {
		t.Fatalf("calls %v, want the throttle lifted first", f.calls)
	}
}

func TestLaunchKeepsScopeWithLiveHolder(t *testing.T) {
	f := newFakeScope(t, "s1", []int{50, 51, 60}, 50)
	prefix, join := f.s.Launch("s1", Limits{MemoryHigh: 6 << 30})
	if prefix != nil || join != f.s.ScopeDir("s1") {
		t.Fatalf("Launch = %v, %q; want to join the running scope", prefix, join)
	}
	if len(f.killed) != 0 {
		t.Fatalf("killed %v in a scope with a live holder", f.killed)
	}
}

func TestLaunchJoinsWhenLeftoversWillNotExit(t *testing.T) {
	f := newFakeScope(t, "s1", []int{70})
	f.s.killFn = func(pid int) error { f.killed = append(f.killed, pid); return nil }
	prefix, join := f.s.Launch("s1", Limits{MemoryHigh: 6 << 30})
	if prefix != nil || join != f.s.ScopeDir("s1") {
		t.Fatalf("Launch = %v, %q; want to join after the wait", prefix, join)
	}
	if !reflect.DeepEqual(f.killed, []int{70}) {
		t.Fatalf("killed %v", f.killed)
	}
}
