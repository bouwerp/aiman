package agenthook

import "strings"

// NativeIdentityFitsCommand reports whether a vendor transcript path belongs
// to the agent binary in command. An empty path is treated as unknown and
// allowed; a known foreign path (e.g. ~/.claude/… into grok) is rejected so a
// stale sidecar cannot force --resume across agents.
func NativeIdentityFitsCommand(command, path string) bool {
	path = strings.ToLower(strings.TrimSpace(path))
	if path == "" {
		return true
	}
	_, argv := splitCommand(command)
	if len(argv) == 0 {
		return true
	}
	base := strings.ToLower(strings.Trim(argv[0], `"'`))
	vendor := nativePathVendor(path)
	if vendor == "" {
		return true
	}
	return nativeCommandVendor(base) == vendor
}

// NativeVendorFitsCommand reports whether a hook-reported vendor name matches
// the agent in command. An empty vendor is unknown and fits.
func NativeVendorFitsCommand(command, vendor string) bool {
	vendor = strings.ToLower(strings.TrimSpace(vendor))
	if vendor == "" {
		return true
	}
	_, argv := splitCommand(command)
	if len(argv) == 0 {
		return true
	}
	return nativeCommandVendor(strings.ToLower(strings.Trim(argv[0], `"'`))) == vendor
}

func nativePathVendor(path string) string {
	switch {
	case strings.Contains(path, "/.freehand/"):
		return "freehand"
	case strings.Contains(path, "/.claude/") || strings.HasSuffix(path, "/.claude"):
		return "claude"
	case strings.Contains(path, "/.codex/") || strings.HasSuffix(path, "/.codex"):
		return "codex"
	case strings.Contains(path, "/.grok/") || strings.HasSuffix(path, "/.grok"):
		return "grok"
	case strings.Contains(path, "/.cursor/") || strings.HasSuffix(path, "/.cursor"):
		return "cursor"
	case strings.Contains(path, "/.copilot/") || strings.Contains(path, "/copilot/"):
		return "copilot"
	case strings.Contains(path, "/.kilo/") || strings.Contains(path, "/kilo/"):
		return "kilo"
	case strings.Contains(path, "/.pi/") || strings.Contains(path, "/pi/"):
		return "pi"
	case strings.Contains(path, "/.gemini/") || strings.Contains(path, "/antigravity/") || strings.Contains(path, "/agy/"):
		return "agy"
	case strings.Contains(path, "/muse/sessions/"):
		return "muse"
	case strings.Contains(path, "/.deepcode/"):
		return "deepcode"
	case strings.Contains(path, "/.qwen/"):
		return "qwen"
	default:
		return ""
	}
}

func nativeCommandVendor(base string) string {
	switch {
	case base == "qwen":
		return "qwen"
	case isFreehandBase(base):
		return "freehand"
	case isOpenCodeBase(base):
		return "opencode"
	case strings.Contains(base, "claude"):
		return "claude"
	case strings.Contains(base, "codex"):
		return "codex"
	case strings.Contains(base, "grok"):
		return "grok"
	case strings.Contains(base, "cursor"):
		return "cursor"
	case strings.Contains(base, "copilot"):
		return "copilot"
	case strings.Contains(base, "kilo"):
		return "kilo"
	case base == "pi" || strings.HasPrefix(base, "pi-"):
		return "pi"
	case strings.Contains(base, "agy") || strings.Contains(base, "antigravity") || strings.Contains(base, "gemini"):
		return "agy"
	case base == "muse":
		return "muse"
	case strings.Contains(base, "deepcode"):
		return "deepcode"
	default:
		return ""
	}
}
