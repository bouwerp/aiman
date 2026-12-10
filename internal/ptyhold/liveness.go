package ptyhold

import (
	"os"
	"slices"
	"strings"

	"github.com/bouwerp/aiman/internal/procwalk"
)

// CurrentBootID is the boot id a holder records in meta.json. The default
// reads the kernel's; it is empty where that file does not exist.
var CurrentBootID = func() string {
	raw, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

// Probe is what InspectSessionWith reads from the host.
type Probe struct {
	BootID  func() string
	Parent  func(pid int) (int, bool)
	Cmdline func(pid int) ([]byte, bool)
}

// DefaultProbe reads the live host.
func DefaultProbe() Probe {
	return Probe{
		BootID:  func() string { return CurrentBootID() },
		Parent:  procwalk.ParentPID,
		Cmdline: procwalk.Cmdline,
	}
}

// holderFor reports whether raw is `<bin> pty hold ... --id <id>`.
func holderFor(raw []byte, id string) bool {
	if !procwalk.IsHolderCmdline(raw) {
		return false
	}
	args := strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
	i := slices.Index(args[3:], "--id")
	return i >= 0 && i+4 < len(args) && args[i+4] == id
}

// pidHeld reports whether pid's parent is the holder of session id. A signal
// to pid proves nothing: after a reboot the number may belong to anything.
func pidHeld(p Probe, pid int, id string) bool {
	if pid <= 0 || p.Parent == nil || p.Cmdline == nil {
		return false
	}
	pp, ok := p.Parent(pid)
	if !ok {
		return false
	}
	raw, ok := p.Cmdline(pp)
	return ok && holderFor(raw, id)
}
