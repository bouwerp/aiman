// Package procwalk reads /proc to tell whether a process runs inside an aiman
// pty holder's tree. Serve uses it to classify socket peers, and the gateway
// uses it to refuse to start inside a session's terminal.
package procwalk

import (
	"os"
	"slices"
	"strconv"
	"strings"
)

// MaxDepth bounds every ancestor walk, so a PID loop cannot hang the caller.
const MaxDepth = 64

// ParentPID reads pid's parent from /proc/<pid>/stat.
func ParentPID(pid int) (int, bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	// The command name sits in parentheses and may hold spaces; the state and
	// parent PID follow the last ')'.
	s := string(raw)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, false
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 2 {
		return 0, false
	}
	pp, err := strconv.Atoi(f[1])
	return pp, err == nil
}

// StartTime reads pid's start time in clock ticks since boot from
// /proc/<pid>/stat. With the pid it names one process across pid reuse.
func StartTime(pid int) (uint64, bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, false
	}
	s := string(raw)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, false
	}
	// Fields after the name start at field 3 (state); starttime is field 22.
	f := strings.Fields(s[i+1:])
	if len(f) < 20 {
		return 0, false
	}
	t, err := strconv.ParseUint(f[19], 10, 64)
	return t, err == nil
}

// Cmdline reads pid's NUL-separated command line from /proc/<pid>/cmdline.
func Cmdline(pid int) ([]byte, bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/cmdline")
	if err != nil {
		return nil, false
	}
	return raw, true
}

// IsHolderCmdline reports whether a NUL-separated command line is a holder's:
// `<binary> pty hold ... --id <id>`, as ptyhold.Spawn starts it. The binary's
// name is not checked, so a renamed aiman still counts.
func IsHolderCmdline(raw []byte) bool {
	args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
	return len(args) >= 3 && args[1] == "pty" && args[2] == "hold" && slices.Contains(args[3:], "--id")
}

// InHolderTree reports whether pid or one of its ancestors is a holder
// process. The walk stops at pid 1, at an unreadable parent, or after
// MaxDepth levels, and each of those ends false.
func InHolderTree(pid int, parent func(int) (int, bool), cmdline func(int) ([]byte, bool)) bool {
	for range MaxDepth {
		if pid <= 1 {
			return false
		}
		if raw, ok := cmdline(pid); ok && IsHolderCmdline(raw) {
			return true
		}
		pp, ok := parent(pid)
		if !ok {
			return false
		}
		pid = pp
	}
	return false
}

// Self reports whether this process runs inside a holder's tree.
func Self() bool {
	return InHolderTree(os.Getpid(), ParentPID, Cmdline)
}

// Parents maps every live process to its parent, from /proc.
func Parents() map[int]int {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	out := make(map[int]int, len(entries))
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if pp, ok := ParentPID(pid); ok {
			out[pid] = pp
		}
	}
	return out
}

// Descendants returns the roots that parents lists and every process below
// them, sorted.
func Descendants(roots []int, parents map[int]int) []int {
	children := make(map[int][]int, len(parents))
	for pid, pp := range parents {
		children[pp] = append(children[pp], pid)
	}
	seen := map[int]bool{}
	queue := []int{}
	for _, r := range roots {
		if _, live := parents[r]; live && !seen[r] {
			seen[r] = true
			queue = append(queue, r)
		}
	}
	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		for _, c := range children[pid] {
			if !seen[c] {
				seen[c] = true
				queue = append(queue, c)
			}
		}
	}
	out := make([]int, 0, len(seen))
	for pid := range seen {
		out = append(out, pid)
	}
	slices.Sort(out)
	return out
}

// EnvValue reads one variable from /proc/<pid>/environ: the environment the
// process started with. Only that variable's value leaves the function.
func EnvValue(pid int, name string) (string, bool) {
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/environ")
	if err != nil {
		return "", false
	}
	for _, kv := range strings.Split(string(raw), "\x00") {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v, true
		}
	}
	return "", false
}
