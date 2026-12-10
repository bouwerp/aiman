package ptyhold

// Acceptance tests for the serve-revive design (piece P1). Do not edit.
//
// Contract assumed:
//
//	Meta.BootID string `json:"boot_id,omitempty"`   written by the holder at spawn
//	var CurrentBootID func() string                  the boot id the holder records;
//	                                                 default reads /proc/sys/kernel/random/boot_id
//	type Probe struct {
//		BootID  func() string                    // this boot's id
//		Parent  func(pid int) (int, bool)        // parent of pid (procwalk.ParentPID)
//		Cmdline func(pid int) ([]byte, bool)     // NUL-separated argv (procwalk.Cmdline)
//	}
//	func DefaultProbe() Probe                        // CurrentBootID, procwalk.ParentPID, procwalk.Cmdline
//	func InspectSessionWith(root, id string, p Probe) Inspect
//	InspectSession(root, id) == InspectSessionWith(root, id, DefaultProbe())
//
// Liveness: an exit file is exited. A meta boot_id that differs from
// Probe.BootID() is exited. Otherwise (same or missing boot_id) the session is
// running only when the parent of Meta.PID is `aiman pty hold … --id <id>`;
// never signal 0, and never the child's own argv.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	livenessID     = "live-1"
	livenessChild  = 5000
	livenessHolder = 4000
)

func holderCmdline(id string) []byte {
	return []byte("/home/u/.local/bin/aiman\x00pty\x00hold\x00--root\x00/home/u/.aiman\x00--id\x00" + id + "\x00")
}

// writeLivenessMeta lays out a session directory with a meta.json and a socket
// file, as a live holder leaves it.
func writeLivenessMeta(t *testing.T, meta map[string]any) string {
	t.Helper()
	root := t.TempDir()
	dir := Dir(root, livenessID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, MetaFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, SocketFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	return root
}

// fakeProbe answers for a process table given as parent and cmdline maps.
func fakeProbe(boot string, parents map[int]int, cmdlines map[int][]byte) Probe {
	return Probe{
		BootID: func() string { return boot },
		Parent: func(pid int) (int, bool) {
			pp, ok := parents[pid]
			return pp, ok
		},
		Cmdline: func(pid int) ([]byte, bool) {
			c, ok := cmdlines[pid]
			return c, ok
		},
	}
}

func baseMeta(pid int, boot string) map[string]any {
	m := map[string]any{"id": livenessID, "dir": "/w", "pid": pid, "started_at": time.Now().UTC().Format(time.RFC3339)}
	if boot != "" {
		m["boot_id"] = boot
	}
	return m
}

func TestLivenessMetaCarriesBootID(t *testing.T) {
	raw, err := json.Marshal(Meta{ID: "a", Dir: "/", PID: 1, BootID: "b-1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"boot_id":"b-1"`) {
		t.Fatalf("meta.json must carry boot_id: %s", raw)
	}
	raw, err = json.Marshal(Meta{ID: "a", Dir: "/", PID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "boot_id") {
		t.Fatalf("an empty boot_id must be omitted: %s", raw)
	}
}

func TestLivenessDefaultBootIDIsTheKernels(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("boot id is read from /proc")
	}
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Skipf("no boot id: %v", err)
	}
	want := strings.TrimSpace(string(raw))
	if got := CurrentBootID(); got != want {
		t.Fatalf("CurrentBootID() = %q, want %q", got, want)
	}
	if got := DefaultProbe().BootID(); got != want {
		t.Fatalf("DefaultProbe().BootID() = %q, want %q", got, want)
	}
}

// The holder records the boot it started in when it writes meta.json.
func TestLivenessSpawnWritesBootID(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the holder needs a pty")
	}
	old := CurrentBootID
	CurrentBootID = func() string { return "boot-under-test" }
	t.Cleanup(func() { CurrentBootID = old })

	root, err := os.MkdirTemp("", "pl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	const id = "b"
	dir := Dir(root, id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(Spec{ID: id, Dir: root, Command: "sleep 30"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, RequestFile), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- Run(root, id) }()
	t.Cleanup(func() {
		_ = os.WriteFile(filepath.Join(dir, KillFile), nil, 0o600)
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Error("holder did not exit after kill")
		}
	})

	var meta Meta
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, err := os.ReadFile(filepath.Join(dir, MetaFile))
		if err == nil && json.Unmarshal(b, &meta) == nil && meta.PID > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("holder wrote no meta.json")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if meta.BootID != "boot-under-test" {
		t.Fatalf("meta boot_id = %q, want boot-under-test", meta.BootID)
	}
}

// A holder recorded in another boot is gone, whatever runs at its PID now.
func TestLivenessOtherBootIsExited(t *testing.T) {
	root := writeLivenessMeta(t, baseMeta(livenessChild, "boot-old"))
	p := fakeProbe("boot-new",
		map[int]int{livenessChild: livenessHolder},
		map[int][]byte{livenessHolder: holderCmdline(livenessID), livenessChild: []byte("claude\x00")})
	if got := InspectSessionWith(root, livenessID, p); got.Status != StatusExited {
		t.Fatalf("status = %s, want exited (boot id changed)", got.Status)
	}
}

// Same boot and a holder parent: running. The child's own argv (the agent's
// shell, or the agent) does not matter.
func TestLivenessHolderParentIsRunning(t *testing.T) {
	for _, child := range []string{"bash\x00-lc\x00claude\x00", "claude\x00--resume\x00x\x00", "node\x00/usr/bin/codex\x00"} {
		root := writeLivenessMeta(t, baseMeta(livenessChild, "boot-1"))
		p := fakeProbe("boot-1",
			map[int]int{livenessChild: livenessHolder, livenessHolder: 1},
			map[int][]byte{livenessHolder: holderCmdline(livenessID), livenessChild: []byte(child)})
		got := InspectSessionWith(root, livenessID, p)
		if got.Status != StatusRunning {
			t.Fatalf("child %q under a holder: status = %s, want running", child, got.Status)
		}
		if got.Meta.PID != livenessChild || got.Meta.BootID != "boot-1" {
			t.Fatalf("meta = %+v", got.Meta)
		}
	}
}

// A PID reused by an unrelated process reads exited even though the process is
// alive: this test process stands in for it, and it answers signal 0.
func TestLivenessReusedPIDIsExited(t *testing.T) {
	pid := os.Getpid()
	for name, parentCmd := range map[string][]byte{
		"init":           []byte("/sbin/init\x00"),
		"shell":          []byte("bash\x00-l\x00"),
		"other holder":   holderCmdline("someone-else"),
		"pty list":       []byte("aiman\x00pty\x00list\x00--id\x00" + livenessID + "\x00"),
		"holder no --id": []byte("aiman\x00pty\x00hold\x00"),
	} {
		t.Run(name, func(t *testing.T) {
			root := writeLivenessMeta(t, baseMeta(pid, "boot-1"))
			p := fakeProbe("boot-1",
				map[int]int{pid: 777},
				map[int][]byte{777: parentCmd, pid: holderCmdline(livenessID)})
			if got := InspectSessionWith(root, livenessID, p); got.Status != StatusExited {
				t.Fatalf("status = %s, want exited (parent is not this session's holder)", got.Status)
			}
		})
	}
}

// An unreadable parent (the PID is gone) is exited.
func TestLivenessUnreadableParentIsExited(t *testing.T) {
	root := writeLivenessMeta(t, baseMeta(livenessChild, "boot-1"))
	p := fakeProbe("boot-1", map[int]int{}, map[int][]byte{})
	if got := InspectSessionWith(root, livenessID, p); got.Status != StatusExited {
		t.Fatalf("status = %s, want exited", got.Status)
	}
}

// A holder from before boot_id existed has none: the parent check decides.
func TestLivenessMissingBootIDFallsBackToParentCheck(t *testing.T) {
	root := writeLivenessMeta(t, baseMeta(livenessChild, ""))
	held := fakeProbe("boot-1",
		map[int]int{livenessChild: livenessHolder},
		map[int][]byte{livenessHolder: holderCmdline(livenessID)})
	if got := InspectSessionWith(root, livenessID, held); got.Status != StatusRunning {
		t.Fatalf("old holder with a holder parent: status = %s, want running", got.Status)
	}
	stray := fakeProbe("boot-1",
		map[int]int{livenessChild: livenessHolder},
		map[int][]byte{livenessHolder: []byte("bash\x00")})
	if got := InspectSessionWith(root, livenessID, stray); got.Status != StatusExited {
		t.Fatalf("old holder with a non-holder parent: status = %s, want exited", got.Status)
	}
}

// The exit file still wins.
func TestLivenessExitFileIsExited(t *testing.T) {
	root := writeLivenessMeta(t, baseMeta(livenessChild, "boot-1"))
	if err := os.WriteFile(filepath.Join(Dir(root, livenessID), ExitFile), []byte("exit 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := fakeProbe("boot-1",
		map[int]int{livenessChild: livenessHolder},
		map[int][]byte{livenessHolder: holderCmdline(livenessID)})
	if got := InspectSessionWith(root, livenessID, p); got.Status != StatusExited {
		t.Fatalf("status = %s, want exited", got.Status)
	}
}

// No meta and no exit file is gone, as before.
func TestLivenessNoMetaIsGone(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(Dir(root, livenessID), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := InspectSessionWith(root, livenessID, fakeProbe("b", nil, nil)); got.Status != StatusGone {
		t.Fatalf("status = %s, want gone", got.Status)
	}
}
